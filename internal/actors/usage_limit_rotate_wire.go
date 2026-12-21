// SPDX-License-Identifier: Apache-2.0

package actors

// usage_limit_rotate_wire.go — LIMIT-ROTATE's moving parts (design 135): the
// pane's settle timer and nudge, the workspace's switch, and `##limit rotate`
// and `##limit back`. The decisions are the pure functions in
// usage_limit_rotate.go.
//
// The nudge is a hint (S-7). ws.inbox is open to any bus client, so the
// workspace takes nothing from the message but the pane id and the limit it
// names, and re-derives every condition from the pane's own snapshot.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
	"github.com/rysh-ai/rysh-cli-code/internal/usagelimit"
)

// rotateStageSubdir is where the hand-over and hand-back prompts are written,
// under the session's rysh dir.
const rotateStageSubdir = "limit-rotate"

// rotateRecordKeys are the keys rotateRecord writes, cleared together.
var rotateRecordKeys = []string{
	domain.PaneMetaUsageLimitRotatedFrom, domain.PaneMetaUsageLimitRotatedSID,
	domain.PaneMetaUsageLimitRotatedModel, domain.PaneMetaUsageLimitRotatedAt,
	domain.PaneMetaUsageLimitRotatedReset, domain.PaneMetaUsageLimitRotatedHead,
}

// ---------------------------------------------------------------------------
// the pane
// ---------------------------------------------------------------------------

// paneLimitRotateMsg is the rotate settle timer firing for the limit seen at since.
type paneLimitRotateMsg struct{ since time.Time }

// scheduleLimitRotate arms (or disarms) the one nudge for the current limit.
func (p *PaneActor) scheduleLimitRotate() {
	if p.limitRotateTimer != nil {
		p.limitRotateTimer.Stop()
		p.limitRotateTimer = nil
	}
	if !p.limit.active || strings.TrimSpace(p.meta[domain.PaneMetaUsageLimitRotate]) == "" || p.limitRotateSend == nil {
		return
	}
	since, send := p.limit.since, p.limitRotateSend
	p.limitRotateTimer = time.AfterFunc(time.Until(since.Add(rotateSettle+time.Second)), func() { send(since) })
}

// nudgeLimitRotate asks the workspace to rotate, if the limit it was armed for
// is still showing and nobody has typed since.
func (p *PaneActor) nudgeLimitRotate(since time.Time) {
	if !p.limit.active || !p.limit.since.Equal(since) || strings.TrimSpace(p.meta[domain.PaneMetaUsageLimitRotate]) == "" {
		return
	}
	if n := p.lastInputNano.Load(); n != 0 && time.Unix(0, n).After(since) {
		return
	}
	if prog := p.Program(); prog == "" || prog != p.limit.hit.Vendor {
		return
	}
	_ = p.pub.Send(msg.T("ws", "inbox"), &msg.MsgPaneLimitRotate{PaneID: p.id, Since: since.UnixMilli()})
}

// ---------------------------------------------------------------------------
// the switch
// ---------------------------------------------------------------------------

// limitStateFromMeta reads a pane's live usage-limit keys back into a state.
func limitStateFromMeta(meta map[string]string) (limitState, bool) {
	vendor := strings.TrimSpace(meta[domain.PaneMetaUsageLimit])
	ms, err := strconv.ParseInt(meta[domain.PaneMetaUsageLimitSince], 10, 64)
	if vendor == "" || err != nil {
		return limitState{}, false
	}
	st := limitState{active: true, hit: usagelimit.Hit{Vendor: vendor}, since: time.UnixMilli(ms)}
	if r, err := strconv.ParseInt(meta[domain.PaneMetaUsageLimitReset], 10, 64); err == nil {
		st.hit.ResetAt = time.UnixMilli(r)
	}
	return st, true
}

// rotateLimitedFromMeta is the providers of this pane's rotation chain whose
// limit has not reset: the agent a rotation left, until its recorded reset
// (unknown counts as not reset).
func rotateLimitedFromMeta(meta map[string]string) map[string]time.Time {
	from := meta[domain.PaneMetaUsageLimitRotatedFrom]
	p := agentProvider(from)
	if p == "" {
		return nil
	}
	var at time.Time
	if ms, err := strconv.ParseInt(meta[domain.PaneMetaUsageLimitRotatedReset], 10, 64); err == nil {
		at = time.UnixMilli(ms)
	}
	return map[string]time.Time{p: at}
}

// handleLimitRotateNudge is a pane saying its limit may be due for rotation.
//
// It runs on the actor's goroutine, like a typed `##ansa kill`: the verified
// stop polls for a few seconds, and the launch reads the workspace's own
// state, so the switch is one uninterrupted step.
func (w *WorkspaceActor) handleLimitRotateNudge(m *msg.MsgPaneLimitRotate) {
	id := strings.TrimSpace(m.PaneID)
	snap := w.paneSnapshotByID(id)
	if snap == nil {
		return
	}
	meta := map[string]string{}
	for k, v := range snap.Meta {
		meta[k] = v
	}
	metaFn := func(k string) string { return strings.TrimSpace(meta[k]) }
	kind := metaFn(metaAgentKind)
	list, err := parseRotateList(kind, meta[domain.PaneMetaUsageLimitRotate])
	if err != nil {
		slog.Warn("limit rotate: not rotating: the pane's list does not hold", "pane", id, "err", err)
		return
	}
	st, ok := limitStateFromMeta(meta)
	if !ok || st.since.UnixMilli() != m.Since {
		return // no limit, or not the one the nudge was armed for
	}
	now := time.Now()
	t, due := rotateDue(rotateDueIn{
		St: st, Now: now, Program: strings.TrimSpace(snap.Program), List: list,
		Limited: rotateLimitedFromMeta(meta), RotatedSince: w.limitRotated[id],
	})
	if !due {
		return
	}
	if w.limitRotated == nil {
		w.limitRotated = map[string]time.Time{}
	}
	w.limitRotated[id] = st.since // once per limit, whatever happens next

	cwd, _ := nativeAgentCwd(snap)
	branch, head := rotateGitHead(cwd)
	sid := nativeAgentSessionID(kind, id, metaFn)
	srcModel := metaFn(metaAgentModel)
	srcArgs := strings.Fields(metaFn(metaAgentArgs))
	rec, err := rotateRecord(kind, sid, srcModel, st, head, now)
	if err != nil {
		slog.Warn("limit rotate: not rotating: no resumable session to come back to", "pane", id, "err", err)
		return
	}
	var rows []string
	if metaFn(domain.PaneMetaUsageLimitRotateContext) != rotateContextNone {
		rows, _ = w.ansaRouterFor().tr.Screen(id)
	}
	handover := rotateHandover(rotateHandoverIn{
		From: kind, Since: st.since, ResetAt: st.hit.ResetAt, Cwd: cwd, Branch: branch, Head: head,
		Rows: rows, Context: metaFn(domain.PaneMetaUsageLimitRotateContext), Known: w.mcpRedactKnown(),
	})

	var staged string
	var launchOut strings.Builder
	res := rotateSwitch(rotateSwitchDeps{
		Block: func(k string) string { return w.rotateLaunchBlock(k, metaFn, cwd) },
		Stage: func(data []byte) (string, error) {
			f, err := stageRotateFile(w.cfg.RyshDir, id, ".md", data)
			if err != nil {
				return "", err
			}
			staged = f
			// The record goes first: a daemon that dies mid-switch still knows
			// which conversation ##limit back resumes.
			for k, v := range rec {
				_ = sendPaneMetaAsDaemon(w.pub, id, k, v)
			}
			return f, nil
		},
		Stop: func() (bool, error) {
			ko := w.ansaRouterFor().killPane(ansaPaneFromSnapshot(snap))
			return ko.Dead, ko.Err
		},
		Launch: func(t rotateTarget, f string) error {
			if err := w.setPaneMetaConfirmed(id, metaAgentModel, t.Model); err != nil {
				return err
			}
			return w.handleNativeAgentCommand(&launchOut, id, t.Kind, []string{nativeAgentPromptFileFlag, f})
		},
		Restore: func() error {
			if err := w.setPaneMetaConfirmed(id, metaAgentModel, srcModel); err != nil {
				return err
			}
			var o strings.Builder
			return w.handleNativeAgentCommand(&o, id, kind, srcArgs)
		},
	}, t, []byte(handover))
	if staged != "" {
		_ = os.Remove(staged) // the launch staged its own copy
	}
	if !res.Launched {
		if staged != "" {
			w.clearRotateRecord(id)
		}
		slog.Warn("limit rotate: not rotated", "pane", id, "from", kind, "to", t.String(), "why", res.Refused, "restored", res.Restored)
		return
	}
	slog.Info("limit rotate: rotated", "pane", id, "from", kind, "to", t.String(), "reset_at", st.hit.ResetAt)
}

// rotateLaunchBlock is the launch gates a switch checks BEFORE it stops the
// limited agent: the ones ##<kind> would refuse on after the stop.
func (w *WorkspaceActor) rotateLaunchBlock(kind string, meta func(string) string, cwd string) string {
	if why := claudeHooksRefusal(kind); why != "" {
		return why
	}
	set, setErr := w.agentSandboxSettings()
	prof, err := resolveNativeAgentSandbox("", false, meta(metaAgentSandbox), set, setErr)
	if err != nil {
		return err.Error()
	}
	if prof != "" {
		if err := w.checkNativeAgentSandbox(kind, prof, cwd, false, true); err != nil {
			return err.Error()
		}
	}
	return ""
}

// limitCallerRefusal is why a ##limit rotate or back may not change target's
// agent for this caller (security-lead 15638 MED-1), or "".
//
// typed is a line a person typed (keyboard or web UI; see ##board attach for
// every route that is not). caller is the rysh exec pane, self-asserted like
// every bus caller: the bus is the trust boundary, and this check keeps one
// pane's agent from moving another pane's agent by accident or by a prompt.
func limitCallerRefusal(typed bool, caller, target string) string {
	if typed || (caller != "" && caller == target) {
		return ""
	}
	who := "a program with no pane"
	if caller != "" {
		who = "pane " + shortID(caller)
	}
	return fmt.Sprintf("only the pane itself or a person typing ## may change which agent pane %s runs (asked by %s)", shortID(target), who)
}

// limitTyped is whether the ## line being run was typed by a person, not
// fired by a schedule.
func (w *WorkspaceActor) limitTyped() bool {
	return w.inputTyped && w.scheduledFire == ""
}

// clearRotateRecord removes the rotation record from a pane.
func (w *WorkspaceActor) clearRotateRecord(id string) {
	for _, k := range rotateRecordKeys {
		_ = sendPaneMetaAsDaemon(w.pub, id, k, "")
	}
}

// setPaneMetaConfirmed writes one key and waits until the pane's snapshot
// shows it: the launch that follows reads the snapshot, and the write and the
// read travel different paths.
func (w *WorkspaceActor) setPaneMetaConfirmed(id, key, value string) error {
	has := func() bool {
		snap := w.paneSnapshotByID(id)
		return snap != nil && strings.TrimSpace(snap.Meta[key]) == value
	}
	if has() {
		return nil
	}
	if err := sendPaneMetaAsDaemon(w.pub, id, key, value); err != nil {
		return err
	}
	for i := 0; i < 40; i++ {
		time.Sleep(50 * time.Millisecond)
		if has() {
			return nil
		}
	}
	return fmt.Errorf("the pane did not take %s", key)
}

// ansaPaneFromSnapshot is the ansa view of one pane, its meta copied.
func ansaPaneFromSnapshot(snap *domain.PaneSnapshot) ansaPane {
	p := ansaPane{ID: snap.ID, GivenName: snap.GivenName, Title: snap.Title, Meta: map[string]string{}}
	for k, v := range snap.Meta {
		p.Meta[k] = v
	}
	return p
}

// stageRotateFile writes a prompt for --prompt-file under the session's rysh
// dir: the dir 0700, the file 0600, written to a temp name and renamed so a
// planted link at the final name is replaced, never followed.
func stageRotateFile(ryshDir, paneID, suffix string, data []byte) (string, error) {
	if strings.TrimSpace(ryshDir) == "" {
		return "", errors.New("this session has no rysh dir")
	}
	if paneID == "" || filepath.Base(paneID) != paneID || strings.HasPrefix(paneID, ".") {
		return "", errors.New("this pane has no usable id")
	}
	dir := filepath.Join(ryshDir, rotateStageSubdir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, ".stage-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(tmp)
		return "", errors.Join(werr, cerr)
	}
	final := filepath.Join(dir, paneID+suffix)
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return final, nil
}

// rotateGitHead is the branch and HEAD commit of dir, or empty when dir is not
// a git work tree.
func rotateGitHead(dir string) (branch, head string) {
	if strings.TrimSpace(dir) == "" || !safegit.InWorkTree(dir) {
		return "", ""
	}
	run := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
		defer cancel()
		cmd := safegit.Command(ctx, args...)
		cmd.Dir = dir
		b, err := cmd.Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	if head = run("rev-parse", "HEAD"); !rotateHeadRe.MatchString(head) {
		head = ""
	}
	return run("symbolic-ref", "--short", "-q", "HEAD"), head
}

// ---------------------------------------------------------------------------
// ##limit rotate | back
// ---------------------------------------------------------------------------

// limitRotate is `##limit rotate <pane> <kind[:model]>[,...] [--context screen|none]`
// and `##limit rotate <pane> off`.
func (w *WorkspaceActor) limitRotate(out *strings.Builder, args []string) error {
	fail := func(err error) error {
		fmt.Fprintf(out, "\n[rysh] %v\n", err)
		return err
	}
	usage := errors.New("usage: ##limit rotate <pane> <kind[:model]>[,...] [--context screen|none] | ##limit rotate <pane> off")
	ctxMode := ""
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--context" {
			if i+1 >= len(args) {
				return fail(usage)
			}
			ctxMode = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	if len(rest) != 2 || (ctxMode != "" && ctxMode != rotateContextScreen && ctxMode != rotateContextNone) {
		return fail(usage)
	}
	id := w.resolvePaneID(rest[0])
	if rest[1] != "off" {
		// MED-1 (15638): before anything else, including "not found".
		if why := limitCallerRefusal(w.limitTyped(), w.cliFrom, id); why != "" {
			return fail(fmt.Errorf("##limit rotate: %s", why))
		}
	}
	if id == "" {
		return fail(fmt.Errorf("##limit rotate: pane not found: %s", rest[0]))
	}
	if rest[1] == "off" {
		_ = sendPaneMetaAsDaemon(w.pub, id, domain.PaneMetaUsageLimitRotate, "")
		_ = sendPaneMetaAsDaemon(w.pub, id, domain.PaneMetaUsageLimitRotateContext, "")
		fmt.Fprintf(out, "\n[rysh] ##limit: rotate off for pane %s\n", shortID(id))
		return nil
	}
	snap := w.paneSnapshotByID(id)
	kind := ""
	if snap != nil {
		kind = strings.TrimSpace(snap.Meta[metaAgentKind])
	}
	list, err := parseRotateList(kind, rest[1])
	if err != nil {
		return fail(fmt.Errorf("##limit rotate: %v", err))
	}
	if ctxMode == rotateContextScreen {
		ctxMode = "" // the default
	}
	// Reserved keys: only this command writes them, granted.
	_ = sendPaneMetaAsDaemon(w.pub, id, domain.PaneMetaUsageLimitRotate, formatRotateList(list))
	_ = sendPaneMetaAsDaemon(w.pub, id, domain.PaneMetaUsageLimitRotateContext, ctxMode)
	fmt.Fprintf(out, "\n[rysh] ##limit: pane %s continues on %s at a usage limit (after %s with no input, when the reset is more than %s away)\n",
		shortID(id), formatRotateList(list), rotateSettle, rotateMinWait)
	fmt.Fprintf(out, "  the same subscriptions and accounts, nothing else changed; ##limit back %s returns to %s\n", shortID(id), kind)
	if snap != nil && strings.TrimSpace(snap.Meta[metaAgentArgs]) != "" {
		// v1 carries the model, not the launch args: agent.args goes onto a
		// shell line, and a record of it would be one more key to trust.
		fmt.Fprintf(out, "  note: its launch args (%s) are not carried; ##limit back starts %s with the default flags\n", strings.TrimSpace(snap.Meta[metaAgentArgs]), kind)
	}
	return nil
}

// limitBack is `##limit back <pane> [--now]`: the agent a rotation left, back
// in its own conversation, through the ##<kind> launch path.
func (w *WorkspaceActor) limitBack(out *strings.Builder, args []string) error {
	fail := func(err error) error {
		fmt.Fprintf(out, "\n[rysh] %v\n", err)
		return err
	}
	force := false
	var rest []string
	for _, a := range args {
		if a == "--now" {
			force = true
			continue
		}
		rest = append(rest, a)
	}
	if len(rest) != 1 {
		return fail(errors.New("usage: ##limit back <pane> [--now]"))
	}
	id := w.resolvePaneID(rest[0])
	if why := limitCallerRefusal(w.limitTyped(), w.cliFrom, id); why != "" {
		return fail(fmt.Errorf("##limit back: %s", why))
	}
	snap := w.paneSnapshotByID(id)
	if id == "" || snap == nil {
		return fail(fmt.Errorf("##limit back: pane not found: %s", rest[0]))
	}
	metaFn := func(k string) string { return strings.TrimSpace(snap.Meta[k]) }
	rec := map[string]string{}
	for _, k := range rotateRecordKeys {
		if v := snap.Meta[k]; v != "" {
			rec[k] = v
		}
	}
	from := rec[domain.PaneMetaUsageLimitRotatedFrom]
	cur := ""
	if rotateV1Kinds[from] {
		cur = nativeAgentSessionID(from, id, metaFn)
	}
	plan, why := limitBackPlan(rec, cur, metaFn(metaAgentKind), time.Now(), force)
	if why != "" {
		return fail(fmt.Errorf("##limit back: %s", why))
	}
	if why := claudeHooksRefusal(plan.Kind); why != "" {
		return fail(fmt.Errorf("##limit back: %s", why))
	}
	f, err := stageRotateFile(w.cfg.RyshDir, id, "-back.md", []byte(plan.Handback))
	if err != nil {
		return fail(fmt.Errorf("##limit back: could not write the hand-back: %v", err))
	}
	defer os.Remove(f) // the launch staged its own copy
	if prog := w.nativeAgentForeground(id); prog != "" {
		ko := w.ansaRouterFor().killPane(ansaPaneFromSnapshot(snap))
		if ko.Err != nil || !ko.Dead {
			return fail(fmt.Errorf("##limit back: %s was not verified stopped; nothing was started", prog))
		}
	}
	if err := w.setPaneMetaConfirmed(id, metaAgentModel, plan.Model); err != nil {
		return fail(fmt.Errorf("##limit back: %v", err))
	}
	if err := w.handleNativeAgentCommand(out, id, plan.Kind, []string{nativeAgentPromptFileFlag, f}); err != nil {
		return err // it said why
	}
	w.clearRotateRecord(id)
	delete(w.limitRotated, id)
	fmt.Fprintf(out, "\n[rysh] ##limit: pane %s is back on %s\n", shortID(id), plan.Kind)
	return nil
}

// limitRotateNote is the rotate part of a ##limit list line.
func limitRotateNote(meta map[string]string) string {
	note := ""
	if l := meta[domain.PaneMetaUsageLimitRotate]; l != "" {
		note = ", rotate " + l
	}
	if from := meta[domain.PaneMetaUsageLimitRotatedFrom]; from != "" {
		note += ", rotated from " + from + " (##limit back)"
	}
	return note
}
