// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// ---------------------------------------------------------------------------
// In-daemon cron service
//
// A minute-aligned ticker delivers cronTickMsg into the WorkspaceActor
// mailbox; the handler fires every due job by routing the job's saved input
// through the normal dispatch (routeInput) with an explicit target pane — so a
// job can run ANYTHING a user could type (##auto web run, @agent …, a prompt,
// a shell line). Jobs persist to the workspace KV under cronKVKey and are
// restored (next-run recomputed, no backfill) on daemon start. Cron fires
// while the daemon is alive, including when the session is detached.
// ---------------------------------------------------------------------------

// cronKVKey is the workspace-KV key under which the job list is persisted.
const cronKVKey = "cron.jobs"

// cronTickMsg is delivered to the WorkspaceActor mailbox once per minute.
type cronTickMsg struct{}

// cronScheduler owns the session's cron jobs and their persistence.
type cronScheduler struct {
	jobs []*cron.Job
	// loaded is true once the persisted job list has been read successfully,
	// or confirmed absent. Until then the in-memory list is NOT the source of
	// truth: a guest daemon whose broker is still recovering gets a transient
	// Get error at boot, and persisting the resulting empty list would erase
	// every saved job. cronPersist refuses to write while loaded is false, and
	// the minute tick retries the load.
	loaded bool
}

// startCron restores persisted jobs, recomputes their next-run times (no
// backfill), and launches the minute-aligned ticker goroutine.
func (w *WorkspaceActor) startCron() {
	w.cron = &cronScheduler{}
	if err := w.cronLoadJobs(); err != nil {
		slog.Warn("cron: persisted jobs unavailable at start — retrying every minute; stored jobs will not be overwritten", "err", err)
	} else {
		w.cronRestore()
	}
	w.startCronTicker()
	if n := len(w.cron.jobs); n > 0 {
		slog.Info("cron: started", "jobs", n)
	}
}

// cronRestore runs once the persisted list has been loaded: sync recipe
// schedules, recompute next-run times (no backfill), and write the result back.
func (w *WorkspaceActor) cronRestore() {
	// The first load of the daemon's life may heal an EMPTY list from the
	// session manifest (session-persist): the 11-12 reload lost every job.
	if !w.cronHealDone {
		w.cronHealDone = true
		w.healCronFromManifest()
	}
	// Recipe-schedule sync: recipes carrying a `schedule:` key get their
	// auto-<kind>-<name> cron job upserted; jobs whose recipe was deleted are
	// removed. Recipes without the key are untouched (purely on-demand).
	w.syncRecipeSchedules()
	// Role tasks (G15b): role.tasks in humanoid skill files.
	w.syncRoleTasks()
	now := w.cronClock()
	for _, j := range w.cron.jobs {
		if j.Enabled {
			if err := j.ComputeNext(now); err != nil {
				slog.Warn("cron: disabling job with bad schedule on restore", "job", j.Name, "err", err)
				j.Enabled = false
			}
		}
	}
	w.cronPersist()
}

// startCronTicker launches the minute-aligned ticker goroutine.
func (w *WorkspaceActor) startCronTicker() {
	w.cronTickStop = make(chan struct{})
	self := w.selfPID
	system := w.actorSystem
	stop := w.cronTickStop
	go func() {
		// Align to the next minute boundary, then tick every minute.
		now := time.Now()
		firstDelay := now.Truncate(time.Minute).Add(time.Minute).Sub(now)
		timer := time.NewTimer(firstDelay)
		defer timer.Stop()
		for {
			select {
			case <-stop:
				return
			case <-timer.C:
				if self != nil && system != nil {
					system.Root.Send(self, &cronTickMsg{})
				}
				timer.Reset(time.Minute)
			}
		}
	}()
}

// stopCron halts the ticker goroutine (idempotent).
func (w *WorkspaceActor) stopCron() {
	if w.cronTickStop != nil {
		close(w.cronTickStop)
		w.cronTickStop = nil
	}
}

// handleCronTick fires every due job. All cron state is mutated here (mailbox
// goroutine), so no locking is needed.
func (w *WorkspaceActor) handleCronTick(ctx actor.Context) {
	// Safety-net flush for debounced KV state. The primary trailing flush runs
	// on snapshot ticks, which only happen while a client (TUI/web) is polling.
	// A detached daemon has no such heartbeat, so pending dirty state would sit
	// unwritten until shutdown and be lost on SIGKILL. The cron ticker runs for
	// the daemon's whole lifetime including when detached, so piggy-backing here
	// bounds the exposure to ~1 minute.
	w.maybeFlushKV()

	if w.cron == nil {
		return
	}
	if !w.cron.loaded {
		if err := w.cronLoadJobs(); err != nil {
			slog.Warn("cron: persisted jobs still unavailable — not firing, not overwriting", "err", err)
			return
		}
		slog.Info("cron: persisted jobs loaded after retry", "jobs", len(w.cron.jobs))
		w.cronRestore()
	}
	// WT-3: the job list can come with the repository (a shipped .rysh/nats
	// store or session manifest); no job fires until the workspace is trusted.
	if w.cfg.WorkspaceUntrusted {
		return
	}
	now := w.cronClock()
	changed := false
	for _, j := range w.cron.jobs {
		if !j.Due(now) {
			continue
		}
		w.fireCronJob(ctx, j)
		if err := j.ComputeNext(now); err != nil {
			j.Enabled = false
		}
		if j.FailStreak >= cron.AutoDisableAfter {
			j.Enabled = false
			_ = w.pub.SendPaneRyshOutput(w.activePaneID,
				fmt.Sprintf("[cron] job %q auto-disabled after %d consecutive failures\n", j.Name, j.FailStreak))
		}
		changed = true
	}
	if changed {
		w.cronPersist()
	}
	// The session manifest follows the session at minute granularity.
	w.maybeWriteManifest()
}

// fireCronJob resolves the job's target pane, routes its input through the
// normal dispatch, and records a run entry.
func (w *WorkspaceActor) fireCronJob(ctx actor.Context, j *cron.Job) {
	if j.Mode == cronModeRole {
		w.fireRoleTask(j)
		return
	}
	paneID := w.cronResolveTarget(j.Target)
	if paneID == "" {
		j.RecordRun(cron.Run{At: w.cronClock(), Status: cron.StatusError, Note: "target pane not found: " + j.Target})
		return
	}
	status, note := w.fireScheduledInput(ctx, paneID, "cron", j.Name, j.InferMode(), j.Input)
	j.RecordRun(cron.Run{At: w.cronClock(), Status: status, Note: note})
}

// fireScheduledInput is the one fire path for unattended input — cron jobs and
// webhook triggers (gap06). It routes through routeInput exactly as typed
// input, so tool approvals, the governance proxy, SecretNAT and the sandbox
// apply unchanged. The one thing it adds is honesty: governed input that
// fail-closed policy would refuse (design 013) is not routed at all, and the
// caller records StatusBlocked instead of a run that never happened.
// label names the source in the pane echo ("cron", "trigger").
func (w *WorkspaceActor) fireScheduledInput(ctx actor.Context, paneID, label, name, mode, input string) (status, note string) {
	if w.policyBlocked() && w.inputGoverned(mode, input) {
		w.notifyPolicyBlocked(paneID)
		return cron.StatusBlocked, "refused: policy failed to load (fail-closed)"
	}
	tab := w.resolveOriginTab(paneID)

	// Echo the fire to the target pane's rysh output so it's visible in-session.
	_ = w.pub.SendPaneRyshOutput(paneID, fmt.Sprintf("\n[%s] fired %q → %s\n", label, name, input))

	// Marked for the length of the synchronous routing: commands that must
	// come from a person (`##board attach`) refuse a scheduled fire.
	var out string
	w.withScheduledFire(label, func() { out = w.routeInput(ctx, paneID, tab, mode, input) })

	note = "dispatched"
	if trimmed := strings.TrimSpace(out); trimmed != "" {
		note = truncateCron(firstLineCron(trimmed), 200) // synchronous ## result tail
	}
	return cron.StatusOK, note
}

// inputGoverned reports whether routeInput would refuse this input while the
// policy file is unparseable (design 013). It mirrors routeInput's order
// exactly: @@ control is allowed; an @agent prompt is governed; a ## system
// command, or a #user-command that RESOLVES to a script, runs before the
// prompt gate and is not governed (an unresolved #word is ordinary prompt
// text); rysh and pipeline modes are not governed; a prompt-mode line is.
// Anything this reports as governed is not routed and is recorded blocked, so
// it must never claim more than routeInput refuses.
func (w *WorkspaceActor) inputGoverned(mode, text string) bool {
	switch {
	case strings.HasPrefix(text, "@@"):
		return false
	case strings.HasPrefix(text, "@"):
		return true
	case strings.HasPrefix(text, "##") && !strings.HasPrefix(text, "##>"):
		return false
	}
	if word := userCommandLineWord(text); word != "" {
		if _, ok := w.findUserCommand(word); ok {
			return false
		}
	}
	return mode == "prompt"
}

// cronClock is the scheduler's notion of now; tests inject a fake clock.
func (w *WorkspaceActor) cronClock() time.Time {
	if w.cronNow != nil {
		return w.cronNow()
	}
	return time.Now()
}

// cronResolveTarget maps a job's Target to a live pane id: "active"/"" → the
// current active pane; otherwise a pane id / title / given-name.
func (w *WorkspaceActor) cronResolveTarget(target string) string {
	target = strings.TrimSpace(target)
	if target == "" || target == "active" {
		return w.activePaneID
	}
	return w.resolvePaneID(target)
}

// ---------------------------------------------------------------------------
// Persistence
// ---------------------------------------------------------------------------

// cronLoadJobs reads the persisted job list into w.cron and marks it loaded.
// A missing key means "no jobs yet" and counts as loaded. Any other read or
// decode error leaves loaded=false and the stored value untouched — the caller
// must not persist until a later load succeeds.
func (w *WorkspaceActor) cronLoadJobs() error {
	if w.wKV == nil {
		w.cron.loaded = true // no store: nothing to protect
		return nil
	}
	entry, err := w.wKV.Get(cronKVKey)
	if errors.Is(err, nats.ErrKeyNotFound) {
		w.cron.jobs = nil
		w.cron.loaded = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", cronKVKey, err)
	}
	var jobs []*cron.Job
	if err := json.Unmarshal(entry.Value(), &jobs); err != nil {
		return fmt.Errorf("decode %s: %w", cronKVKey, err)
	}
	w.cron.jobs = jobs
	w.cron.loaded = true
	return nil
}

// cronReady reports whether cron state may be changed: it retries a pending
// load and, if the stored list is still unreadable, explains why nothing was
// changed. Every path that mutates jobs calls it first.
func (w *WorkspaceActor) cronReady(out *strings.Builder) bool {
	if w.cron.loaded {
		return true
	}
	if err := w.cronLoadJobs(); err != nil {
		fmt.Fprintf(out, "\n[cron] the saved job list could not be read (%v) — nothing changed; retrying every minute\n", err)
		w.failRysh("saved cron jobs unreadable: %v", err)
		return false
	}
	if w.wKV != nil { // a store-less scheduler has nothing to restore
		w.cronRestore()
	}
	return true
}

func (w *WorkspaceActor) cronPersist() {
	if w.wKV == nil || w.cron == nil {
		return
	}
	if !w.cron.loaded {
		slog.Warn("cron: refusing to persist — the stored job list has not been loaded")
		return
	}
	if data, err := json.Marshal(w.cron.jobs); err == nil {
		_, _ = w.wKV.Put(cronKVKey, data)
	}
}

// findCronJob returns the job with the given name, or nil.
func (w *WorkspaceActor) findCronJob(name string) *cron.Job {
	if w.cron == nil {
		return nil
	}
	for _, j := range w.cron.jobs {
		if j.Name == name {
			return j
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// ##cron command
// ---------------------------------------------------------------------------

// handleCronCommand processes ##cron subcommands. rawCmd is the full command
// text WITHOUT the leading "##" (e.g. `cron add ig "0 9 * * *" ...`), so the
// add subcommand can parse its quoted multi-field schedule.
func (w *WorkspaceActor) handleCronCommand(ctx actor.Context, out *strings.Builder, paneID, rawCmd string) {
	if w.cron == nil {
		fmt.Fprintf(out, "\n[cron] cron service is not available in this workspace\n")
		w.failRysh("cron service is not available in this workspace")
		return
	}
	// Strip the leading "cron" token; keep the remainder verbatim for add.
	rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rawCmd), "cron"))
	fields := strings.Fields(rest)
	sub := ""
	if len(fields) > 0 {
		sub = fields[0]
	}

	if !w.cronReady(out) {
		return
	}

	switch sub {
	case "", "list":
		w.cronList(out)
	case "add":
		w.cronAdd(out, strings.TrimSpace(strings.TrimPrefix(rest, "add")))
	case "show":
		if len(fields) < 2 {
			ryshWriter(out).UsageLineIn("cron", "##cron show <name>")
			w.failRyshUsage("usage: %s", "##cron show <name>")
			return
		}
		w.cronShow(out, fields[1])
	case "rm", "remove", "delete":
		if len(fields) < 2 {
			ryshWriter(out).UsageLineIn("cron", "##cron rm <name>")
			w.failRyshUsage("usage: %s", "##cron rm <name>")
			return
		}
		w.cronRemove(out, fields[1])
	case "edit":
		if len(fields) < 2 {
			ryshWriter(out).UsageLineIn("cron", "##cron edit <name>")
			w.failRyshUsage("usage: %s", "##cron edit <name>")
			return
		}
		w.cronEdit(ctx, out, paneID, fields[1])
	case "enable", "disable":
		if len(fields) < 2 {
			ryshWriter(out).UsageLineIn("cron", fmt.Sprintf("##cron %s <name>", sub))
			w.failRyshUsage("usage: %s", fmt.Sprintf("##cron %s <name>", sub))
			return
		}
		w.cronSetEnabled(out, fields[1], sub == "enable")
	case "run":
		if len(fields) < 2 {
			ryshWriter(out).UsageLineIn("cron", "##cron run <name>")
			w.failRyshUsage("usage: %s", "##cron run <name>")
			return
		}
		w.cronRunNow(ctx, out, fields[1])
	case "next":
		w.cronNext(out)
	case "logs":
		if len(fields) < 2 {
			ryshWriter(out).UsageLineIn("cron", "##cron logs <name> [N]")
			w.failRyshUsage("usage: %s", "##cron logs <name> [N]")
			return
		}
		n := 10
		if len(fields) > 2 {
			if v, err := parseIntCron(fields[2]); err == nil && v > 0 {
				n = v
			}
		}
		w.cronLogs(out, fields[1], n)
	case "help":
		w.cronUsage(out)
	default:
		ryshWriter(out).UnknownIn("cron", sub)
		w.failRyshUsage("unknown %s subcommand: %q", "cron", sub)
		w.cronUsage(out)
	}
}

func (w *WorkspaceActor) cronUsage(out *strings.Builder) {
	ryshWriter(out).Usage(
		"##cron add <name> \"<schedule>\" [--pane <id|name|active>] [--mode M] <input...>",
		"##cron list | show <name> | next",
		"##cron enable <name> | disable <name> | rm <name>",
		"##cron edit <name>           open $EDITOR on the job's input; saving applies it",
		"##cron run <name>            fire now (test without waiting)",
		"##cron logs <name> [N]       last N run records (default 10)",
		"schedule: 5-field cron (\"0 9 * * *\"), or @every 15m / @daily / @hourly",
		"jobs fire while the session daemon is alive (running or detached)",
	)
}

// cronAdd parses `<name> "<schedule>" [--pane P] [--mode M] <input...>`.
func (w *WorkspaceActor) cronAdd(out *strings.Builder, argstr string) {
	name, rest := nextToken(argstr)
	if name == "" {
		ryshWriter(out).UsageLineIn("cron", "##cron add <name> \"<schedule>\" [--pane P] [--mode M] <input...>")
		w.failRyshUsage("usage: %s", "##cron add <name> \"<schedule>\" [--pane P] [--mode M] <input...>")
		return
	}
	schedule, rest := extractSchedule(rest)
	if schedule == "" {
		fmt.Fprintf(out, "\n[cron] a schedule is required — quote it, e.g. \"0 9 * * *\" or \"@every 15m\"\n")
		return
	}
	target := "active"
	mode := ""
	tz := ""
	// Pull leading --pane/--mode/--tz flags off the front of rest.
	for {
		rest = strings.TrimSpace(rest)
		flag, after := nextToken(rest)
		switch flag {
		case "--pane", "-p":
			val, r := nextToken(after)
			target, rest = val, r
		case "--mode", "-m":
			val, r := nextToken(after)
			mode, rest = val, r
		case "--tz", "--timezone":
			val, r := nextToken(after)
			tz, rest = val, r
		default:
			goto flagsDone
		}
	}
flagsDone:
	input := strings.TrimSpace(rest)
	if input == "" {
		fmt.Fprintf(out, "\n[cron] an input is required — the command/prompt the job injects\n")
		return
	}
	if mode != "" && mode != "shell" && mode != "prompt" && mode != "rysh" {
		fmt.Fprintf(out, "\n[cron] invalid --mode %q (shell|prompt|rysh)\n", mode)
		w.failRysh("invalid --mode %q (shell|prompt|rysh)", mode)
		return
	}
	if err := cron.Validate(name, schedule, tz, input); err != nil {
		w.failRysh("%v", err)
		fmt.Fprintf(out, "\n[cron] %v\n", err)
		return
	}
	if w.findCronJob(name) != nil {
		fmt.Fprintf(out, "\n[cron] a job named %q already exists — rm it first or pick another name\n", name)
		w.failRysh("a job named %q already exists — rm it first or pick another name", name)
		return
	}
	if len(w.cron.jobs) >= cron.MaxJobs {
		fmt.Fprintf(out, "\n[cron] job limit reached (%d)\n", cron.MaxJobs)
		return
	}

	j := &cron.Job{
		ID:       uuid.New().String(),
		Name:     name,
		Schedule: schedule,
		Timezone: tz,
		Target:   target,
		Mode:     mode,
		Input:    input,
		Enabled:  true,
	}
	_ = j.ComputeNext(w.cronClock())
	w.cron.jobs = append(w.cron.jobs, j)
	w.cronPersist()

	fmt.Fprintf(out, "\n[cron] added job %q\n", name)
	fmt.Fprintf(out, "  schedule : %s%s\n", schedule, tzSuffix(tz))
	fmt.Fprintf(out, "  target   : %s\n", target)
	fmt.Fprintf(out, "  input    : %s\n", input)
	fmt.Fprintf(out, "  next run : %s\n", fmtCronTime(j.NextRun))
}

func (w *WorkspaceActor) cronList(out *strings.Builder) {
	if len(w.cron.jobs) == 0 {
		fmt.Fprintf(out, "\n[cron] no jobs — ##cron add <name> \"<schedule>\" <input>\n")
		return
	}
	fmt.Fprintf(out, "\n[cron] jobs (%d)\n", len(w.cron.jobs))
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 72))
	for _, j := range w.cron.jobs {
		state := "on"
		if !j.Enabled {
			state = "off"
		}
		next := "—"
		if j.Enabled {
			next = fmtCronTime(j.NextRun)
		}
		fmt.Fprintf(out, "  %-16s [%s] %-14s next:%s  runs:%d  last:%s\n",
			j.Name, state, truncateCron(j.Schedule, 14), next, j.RunCount, orDash(j.LastStatus))
	}
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 72))
}

func (w *WorkspaceActor) cronShow(out *strings.Builder, name string) {
	j := w.findCronJob(name)
	if j == nil {
		fmt.Fprintf(out, "\n[cron] no job named %q\n", name)
		return
	}
	fmt.Fprintf(out, "\n[cron] job %q\n", j.Name)
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 50))
	fmt.Fprintf(out, "  enabled  : %v\n", j.Enabled)
	fmt.Fprintf(out, "  schedule : %s%s\n", j.Schedule, tzSuffix(j.Timezone))
	fmt.Fprintf(out, "  target   : %s\n", j.Target)
	fmt.Fprintf(out, "  mode     : %s\n", orDash(j.InferMode()))
	fmt.Fprintf(out, "  input    : %s\n", j.Input)
	fmt.Fprintf(out, "  next run : %s\n", fmtCronTime(j.NextRun))
	fmt.Fprintf(out, "  last run : %s (%s)\n", fmtCronTime(j.LastRun), orDash(j.LastStatus))
	fmt.Fprintf(out, "  runs     : %d\n", j.RunCount)
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 50))
}

// cronEdit opens $EDITOR (default vim) on job <name>'s Input in the calling
// pane's shell, chained with `&&` so the edit applies the moment the editor
// exits successfully. Only Input is editable this way — schedule/target/mode
// go through rm+add, same field split as cronShow.
//
// The daemon has no TTY of its own: everything a job does reaches the outside
// world through routeInput into a PANE's PTY (fireCronJob above), never a
// local terminal in this process. So "open vim" can only mean typing an
// editor invocation into the pane that asked for the edit — the same
// mechanism a firing shell-mode job already uses.
func (w *WorkspaceActor) cronEdit(ctx actor.Context, out *strings.Builder, paneID, name string) {
	j := w.findCronJob(name)
	if j == nil {
		fmt.Fprintf(out, "\n[cron] no job named %q\n", name)
		return
	}
	f, err := os.CreateTemp("", fmt.Sprintf("rysh-cron-%s-*.txt", name))
	if err != nil {
		fmt.Fprintf(out, "\n[cron] could not create a temp file: %v\n", err)
		w.failRysh("could not create a temp file: %v", err)
		return
	}
	path := f.Name()
	if _, err := f.WriteString(j.Input + "\n"); err != nil {
		f.Close()
		os.Remove(path)
		fmt.Fprintf(out, "\n[cron] could not write the temp file: %v\n", err)
		w.failRysh("could not write the temp file: %v", err)
		return
	}
	f.Close()

	tab := w.resolveOriginTab(paneID)
	// `rysh cron apply` (cmd/rysh/cron_cmd.go) reads the saved file and sends
	// it to this daemon over the same connect()/cliRequest() channel `rysh
	// exec` uses. A non-zero editor exit (:cq, ^C) short-circuits the "&&", so
	// a discarded edit never applies; the temp file is removed either way.
	shellCmd := fmt.Sprintf("${EDITOR:-vim} %s && rysh cron apply %s %s; rm -f %s",
		shellQuote(path), shellQuote(name), shellQuote(path), shellQuote(path))
	w.routeInput(ctx, paneID, tab, "shell", shellCmd)

	fmt.Fprintf(out, "\n[cron] editing %q — opening $EDITOR on its input; save & quit to apply\n", name)
}

// handleCLICronApply is the daemon side of `rysh cron apply <name> <file>`,
// chained onto `##cron edit <name>`'s $EDITOR invocation. It revalidates the
// same way ##cron add does (a job still cannot make itself run ##cron) and
// takes no ctx: this only mutates w.cron.jobs and persists, with nothing
// pane-facing to focus or echo — the same shape as handleCLIBoardPost.
func (w *WorkspaceActor) handleCLICronApply(m *msg.MsgCLICronApply) *msg.MsgCLIResponse {
	if m == nil {
		return &msg.MsgCLIResponse{OK: false, Error: "empty cron apply"}
	}
	name := strings.TrimSpace(m.JobName)
	if name == "" {
		return &msg.MsgCLIResponse{OK: false, Error: "job name is required"}
	}
	if w.cron == nil {
		return &msg.MsgCLIResponse{OK: false, Error: "cron service is not available in this workspace"}
	}
	var guard strings.Builder
	if !w.cronReady(&guard) {
		return &msg.MsgCLIResponse{OK: false, Error: strings.TrimSpace(guard.String())}
	}
	j := w.findCronJob(name)
	if j == nil {
		return &msg.MsgCLIResponse{OK: false, Error: fmt.Sprintf("no job named %q", name)}
	}
	input := strings.TrimRight(m.Input, "\r\n")
	if err := cron.Validate(j.Name, j.Schedule, j.Timezone, input); err != nil {
		return &msg.MsgCLIResponse{OK: false, Error: err.Error()}
	}
	j.Input = input
	w.cronPersist()
	return &msg.MsgCLIResponse{OK: true, Output: fmt.Sprintf("[cron] applied edit to %q\n", name)}
}

func (w *WorkspaceActor) cronRemove(out *strings.Builder, name string) {
	for i, j := range w.cron.jobs {
		if j.Name == name {
			w.cron.jobs = append(w.cron.jobs[:i], w.cron.jobs[i+1:]...)
			w.cronPersist()
			fmt.Fprintf(out, "\n[cron] removed job %q\n", name)
			return
		}
	}
	fmt.Fprintf(out, "\n[cron] no job named %q\n", name)
}

func (w *WorkspaceActor) cronSetEnabled(out *strings.Builder, name string, enabled bool) {
	j := w.findCronJob(name)
	if j == nil {
		fmt.Fprintf(out, "\n[cron] no job named %q\n", name)
		return
	}
	j.Enabled = enabled
	if enabled {
		if err := j.ComputeNext(w.cronClock()); err != nil {
			fmt.Fprintf(out, "\n[cron] cannot enable %q: %v\n", name, err)
			w.failRysh("cannot enable %q: %v", name, err)
			j.Enabled = false
			return
		}
		j.FailStreak = 0
		fmt.Fprintf(out, "\n[cron] enabled %q — next run %s\n", name, fmtCronTime(j.NextRun))
	} else {
		fmt.Fprintf(out, "\n[cron] disabled %q\n", name)
	}
	w.cronPersist()
}

// cronRunNow fires a job immediately (ad-hoc), independent of its schedule —
// recorded as a run so it appears in logs, but WITHOUT advancing NextRun (a
// manual fire leaves the schedule untouched). Runs on the mailbox goroutine we
// are already on (##cron is handled synchronously in Receive), so routing
// directly with the live ctx is safe.
func (w *WorkspaceActor) cronRunNow(ctx actor.Context, out *strings.Builder, name string) {
	j := w.findCronJob(name)
	if j == nil {
		fmt.Fprintf(out, "\n[cron] no job named %q\n", name)
		return
	}
	w.fireCronJob(ctx, j)
	w.cronPersist()
	fmt.Fprintf(out, "\n[cron] fired %q now — see the target pane for output\n", name)
}

func (w *WorkspaceActor) cronNext(out *strings.Builder) {
	type up struct {
		name string
		next time.Time
	}
	var ups []up
	for _, j := range w.cron.jobs {
		if j.Enabled && !j.NextRun.IsZero() {
			ups = append(ups, up{j.Name, j.NextRun})
		}
	}
	if len(ups) == 0 {
		fmt.Fprintf(out, "\n[cron] no enabled jobs scheduled\n")
		return
	}
	// Simple insertion sort by next time (small N).
	for i := 1; i < len(ups); i++ {
		for k := i; k > 0 && ups[k].next.Before(ups[k-1].next); k-- {
			ups[k], ups[k-1] = ups[k-1], ups[k]
		}
	}
	fmt.Fprintf(out, "\n[cron] upcoming\n")
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 50))
	for _, u := range ups {
		fmt.Fprintf(out, "  %s  %s\n", fmtCronTime(u.next), u.name)
	}
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 50))
}

func (w *WorkspaceActor) cronLogs(out *strings.Builder, name string, n int) {
	j := w.findCronJob(name)
	if j == nil {
		fmt.Fprintf(out, "\n[cron] no job named %q\n", name)
		return
	}
	if len(j.Runs) == 0 {
		fmt.Fprintf(out, "\n[cron] job %q has not run yet\n", name)
		return
	}
	runs := j.Runs
	if len(runs) > n {
		runs = runs[len(runs)-n:]
	}
	fmt.Fprintf(out, "\n[cron] %q — last %d run(s)\n", name, len(runs))
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 60))
	for _, r := range runs {
		fmt.Fprintf(out, "  %s  %-6s %s\n", fmtCronTime(r.At), r.Status, r.Note)
	}
	fmt.Fprintf(out, "%s\n", strings.Repeat("-", 60))
}
