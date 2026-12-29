// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/skills"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// SKILLS-CMD a (design 148, security-lead 16157): ##skills list, show, where,
// run, fanout and new. run types a skill's invoke text into other panes, so
// it goes through the ansa route and its refusals, all or nothing, audited
// before anything is typed.

// skillsRunMaxTargets is rule 1's cap: a fanout reaches at most 8 panes.
const skillsRunMaxTargets = 8

// skillsRunMaxArgBytes is C-1's cap on the args typed after the skill name.
const skillsRunMaxArgBytes = 4096

// skillsAuditFile is written under <session dir>/<session>/, 0600 (C-5).
const skillsAuditFile = "skills-audit.jsonl"

// ##skills new reads this many user turns by default, and at most the max.
const (
	skillsNewDefaultTurns = 20
	skillsNewMaxTurns     = 50
	// skillsTranscriptMaxLine bounds one transcript line the reader accepts.
	skillsTranscriptMaxLine = 8 << 20
)

// Refusal codes of ##skills run, on top of the ansa route codes it passes
// through unchanged (C-2).
const (
	skillsErrRelayed     = "relayed"
	skillsErrShared      = "shared_pane"
	skillsErrPipeline    = "pipeline_tab"
	skillsErrAtPrompt    = "at_prompt"
	skillsErrNoSkillsDir = "no_skills_dir"
	skillsErrNotVisible  = "not_visible"
	skillsErrTooMany     = "too_many_targets"
	skillsErrBadArgs     = "bad_args"
	skillsErrAudit       = "audit_failed"
)

// skillsKinds are the agent kinds with a known skills dir.
var skillsKinds = map[string]bool{"claude": true, "codex": true}

// skillsRunRequest is one ##skills run, as the edge sees it.
type skillsRunRequest struct {
	From     string // the caller pane
	Relayed  bool   // arrived as a relayed ####
	Skill    string
	Args     string
	Targets  []string // refs as typed: ids, @names, given names
	Entries  []skills.Entry
	Shared   map[string]bool // pane id -> shared
	Pipeline map[string]bool // pane id -> in a pipeline tab
}

// skillsAuditEntry is one line of skills-audit.jsonl: never the args.
type skillsAuditEntry struct {
	Time     time.Time `json:"time"`
	Caller   string    `json:"caller"`
	Targets  []string  `json:"targets"`
	Skill    string    `json:"skill"`
	Kind     string    `json:"kind,omitempty"`
	Outcome  string    `json:"outcome"`
	ArgBytes int       `json:"arg_bytes"`
}

// skillsRunResult is all or nothing: OK with Sent, or a coded refusal with
// nothing sent (or, only when a target turns to a prompt between the check
// and its send, what was already sent).
type skillsRunResult struct {
	OK         bool
	Code       string
	Error      string
	Pane       string // the target the refusal is about, if one
	Sent       []string
	Candidates []string
}

func skillsRefuse(code, pane, format string, a ...any) skillsRunResult {
	return skillsRunResult{Code: code, Pane: pane, Error: fmt.Sprintf(format, a...)}
}

func skillsFromAnsa(res *msg.MsgAnsaRouteResult, pane string) skillsRunResult {
	return skillsRunResult{Code: res.Code, Pane: pane, Error: res.Error, Candidates: res.Candidates}
}

// skillsArgsRefusal is C-1: no control byte (newline, CR, ESC, any other C0,
// DEL, C1) and at most 4 KiB.
func skillsArgsRefusal(args string) string {
	if len(args) > skillsRunMaxArgBytes {
		return fmt.Sprintf("the args are %d bytes; at most %d", len(args), skillsRunMaxArgBytes)
	}
	if !utf8.ValidString(args) {
		return "the args are not valid UTF-8"
	}
	for _, r := range args {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return "the args hold a control character (newline, tab, escape or another); type them on one plain line"
		}
	}
	return ""
}

// skillsVisible is true when entries has name for kind and paneID sees it.
func skillsVisible(entries []skills.Entry, name, kind, paneID string) bool {
	for _, e := range entries {
		if e.Name != name || e.Agent != kind {
			continue
		}
		for _, p := range e.Panes {
			if p == paneID {
				return true
			}
		}
	}
	return false
}

// skillsAtPrompt reads the target's screen. A screen that cannot be read is
// refused too: the rule is "never into a waiting prompt", and not knowing is
// not "no".
func skillsAtPrompt(tr ansaTransport, paneID string) (bool, error) {
	rows, err := tr.Screen(paneID)
	if err != nil {
		return true, err
	}
	return detectAgentPrompt(rows), nil
}

// skillsRunAtEdge resolves every target, checks every rule, audits, then
// types the skill's invoke text into each target through the ansa route.
func skillsRunAtEdge(r *ansaRouter, req skillsRunRequest, audit func(skillsAuditEntry) error) skillsRunResult {
	base := skillsAuditEntry{Caller: clipRunes(strings.TrimSpace(req.From), 64), Skill: clipRunes(req.Skill, 64), ArgBytes: len(req.Args)}
	res, targets := skillsRunCheck(r, req)
	if !res.OK {
		e := base
		e.Time = time.Now().UTC()
		e.Outcome = "refused:" + res.Code
		_ = audit(e) // best effort: a refusal sends nothing either way
		return res
	}

	ids := make([]string, 0, len(targets))
	kinds := map[string]bool{}
	for _, p := range targets {
		ids = append(ids, p.ID)
		kinds[strings.TrimSpace(p.meta(metaAgentKind))] = true
	}
	ks := make([]string, 0, len(kinds))
	for k := range kinds {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	e := base
	e.Time = time.Now().UTC()
	e.Targets = ids
	e.Kind = strings.Join(ks, ",")
	e.Outcome = "sent"
	if err := audit(e); err != nil {
		return skillsRefuse(skillsErrAudit, "", "the run could not be written to the audit log, so nothing was sent: %v", err)
	}

	var sent []string
	for _, p := range targets {
		text := skillsInvokeText(strings.TrimSpace(p.meta(metaAgentKind)), req.Skill, req.Args)
		unlock := r.lockLane(p.ID)
		// L-1: the prompt is checked again right before this target is typed.
		if at, err := skillsAtPrompt(r.tr, p.ID); at {
			unlock()
			out := skillsRefuse(skillsErrAtPrompt, p.ID, "pane %s (%s) is waiting on a prompt now; it was not typed into%s", p.ID, ansaPersona(p), skillsErrNote(err))
			out.Sent = sent
			return out
		}
		rr := r.Route(msg.NewAnsaRoute(req.From, p.ID, msg.AnsaModePrompt, text))
		unlock()
		if !rr.OK {
			out := skillsFromAnsa(rr, p.ID)
			out.Sent = sent
			return out
		}
		sent = append(sent, p.ID)
	}
	return skillsRunResult{OK: true, Sent: sent}
}

func skillsErrNote(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf(" (its screen could not be read: %v)", err)
}

// skillsRunCheck is the all-or-nothing pass: every rule for every target
// before anything is typed.
func skillsRunCheck(r *ansaRouter, req skillsRunRequest) (skillsRunResult, []ansaPane) {
	if req.Relayed {
		return skillsRefuse(skillsErrRelayed, "", "##skills run is not allowed from a relayed #### command; type it in this session"), nil
	}
	if why := skillsArgsRefusal(req.Args); why != "" {
		return skillsRefuse(skillsErrBadArgs, "", "%s", why), nil
	}
	if len(req.Targets) > skillsRunMaxTargets {
		return skillsRefuse(skillsErrTooMany, "", "%d targets; a fanout reaches at most %d panes", len(req.Targets), skillsRunMaxTargets), nil
	}
	if len(req.Targets) == 0 {
		return skillsFromAnsa(msg.AnsaRefusal(msg.AnsaErrNoTarget, "no target: name a pane id or @given-name with --pane"), ""), nil
	}
	panes, err := r.tr.Panes()
	if err != nil {
		return skillsFromAnsa(msg.AnsaRefusal(msg.AnsaErrDirectory,
			"cannot enumerate the session's panes, so the targets can be neither found nor ruled out: %v", err), ""), nil
	}
	var targets []ansaPane
	seen := map[string]bool{}
	for _, ref := range req.Targets {
		p, refusal := ansaResolveTarget(panes, ref)
		if refusal != nil {
			return skillsFromAnsa(refusal, ""), nil
		}
		if !seen[p.ID] {
			seen[p.ID] = true
			targets = append(targets, p)
		}
	}
	for _, p := range targets {
		kind := strings.TrimSpace(p.meta(metaAgentKind))
		switch {
		case req.Shared[p.ID]:
			return skillsRefuse(skillsErrShared, p.ID, "pane %s (%s) is shared; ##skills run never types into a shared pane", p.ID, ansaPersona(p)), nil
		case req.Pipeline[p.ID]:
			return skillsRefuse(skillsErrPipeline, p.ID, "pane %s (%s) is in a pipeline tab; ##skills run never types there", p.ID, ansaPersona(p)), nil
		case !skillsKinds[kind]:
			return skillsRefuse(skillsErrNoSkillsDir, p.ID, "pane %s (%s) runs %q, which has no known skills dir (claude and codex do)", p.ID, ansaPersona(p), kind), nil
		case !skillsVisible(req.Entries, req.Skill, kind, p.ID):
			return skillsRefuse(skillsErrNotVisible, p.ID, "pane %s (%s) cannot see a %s skill %q (##skills where %s)", p.ID, ansaPersona(p), kind, req.Skill, req.Skill), nil
		}
		// The same liveness probe ##ansa prompt's route makes, with its code.
		if _, err := r.tr.Probe(p.ID); err != nil {
			return skillsFromAnsa(msg.AnsaRefusal(msg.AnsaErrUnreachable,
				"pane %s (%s) did not answer — it may have exited; nothing was delivered: %v", p.ID, ansaPersona(p), err), p.ID), nil
		}
		if at, err := skillsAtPrompt(r.tr, p.ID); at {
			return skillsRefuse(skillsErrAtPrompt, p.ID, "pane %s (%s) is waiting on a prompt; typed text must never answer it%s", p.ID, ansaPersona(p), skillsErrNote(err)), nil
		}
	}
	return skillsRunResult{OK: true}, targets
}

// skillsInvokeText is the text typed into a pane of kind to start name.
func skillsInvokeText(kind, name, args string) string {
	args = strings.TrimSpace(args)
	var t string
	switch kind {
	case "claude":
		t = "/" + name
	default:
		t = "Use the " + name + " skill."
	}
	if args != "" {
		t += " " + args
	}
	return t
}

// skillsWhereLines renders ##skills where: one block per agent kind.
func skillsWhereLines(entries []skills.Entry) []string {
	by := map[string][]skills.Entry{}
	var kinds []string
	for _, e := range entries {
		if _, ok := by[e.Agent]; !ok {
			kinds = append(kinds, e.Agent)
		}
		by[e.Agent] = append(by[e.Agent], e)
	}
	sort.Strings(kinds)
	var out []string
	for _, k := range kinds {
		out = append(out, k+":")
		es := by[k]
		sort.SliceStable(es, func(i, j int) bool { return es[i].Name < es[j].Name })
		for _, e := range es {
			panes := "no pane"
			if len(e.Panes) > 0 {
				panes = strings.Join(e.Panes, ", ")
			}
			out = append(out, fmt.Sprintf("  %-24s %-8s %s", e.Name, e.Source, panes))
		}
	}
	return out
}

// skillsNewRefusal is why ##skills new may not read from's transcript for
// caller, or nil. scope is the agentTranscriptScope check.
func skillsNewRefusal(relayed bool, caller, from string, scope func(caller, from string) error) error {
	if relayed {
		return errors.New("##skills new is not allowed from a relayed #### command; type it in this session")
	}
	if scope != nil {
		if err := scope(caller, from); err != nil {
			return fmt.Errorf("##skills new --from %s: %w", from, err)
		}
	}
	return nil
}

var skillsAuditMu sync.Mutex

// appendSkillsAudit appends one line to path, creating it 0600.
func appendSkillsAudit(path string, e skillsAuditEntry) error {
	if path == "" {
		return fmt.Errorf("no session directory")
	}
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	skillsAuditMu.Lock()
	defer skillsAuditMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(append(b, '\n'))
	return err
}

// ---------------------------------------------------------------------------
// the ## door
// ---------------------------------------------------------------------------

func (w *WorkspaceActor) appendSkillsAudit(e skillsAuditEntry) error {
	path := ""
	if w.cfg.SessionDir != "" {
		path = filepath.Join(w.cfg.SessionDir, w.cfg.SessionName, skillsAuditFile)
	}
	return appendSkillsAudit(path, e)
}

// skillsRedact is RedactSecrets bound to this session's known secrets.
func (w *WorkspaceActor) skillsRedact() func(string) string {
	known := w.knownSecretValues()
	return func(s string) string { return tools.RedactSecrets(s, known) }
}

// skillsScan scans the home targets and every pane's agent.
func (w *WorkspaceActor) skillsScan() ([]skills.Entry, []ansaPane, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil, err
	}
	ts, err := skills.DefaultTargets(home, os.Getenv("CODEX_HOME"))
	if err != nil {
		return nil, nil, err
	}
	panes, err := w.ansaRouterFor().tr.Panes()
	if err != nil {
		return nil, nil, err
	}
	var infos []skills.PaneInfo
	for _, p := range panes {
		infos = append(infos, skills.PaneInfo{ID: p.ID, Kind: strings.TrimSpace(p.meta(metaAgentKind)), Cwd: p.meta(metaAgentCwd)})
	}
	return skills.Scan(skills.ScanInput{Targets: ts, Panes: infos}), panes, nil
}

// skillsPaneFlags maps every pane to shared and to in-a-pipeline-tab.
func (w *WorkspaceActor) skillsPaneFlags() (shared, pipeline map[string]bool) {
	shared, pipeline = map[string]bool{}, map[string]bool{}
	snap := w.collectSnapshot(true, true, "")
	for i := range snap.Tabs {
		t := &snap.Tabs[i]
		for p := range domain.PanesInTab(t) {
			if p.Sharing {
				shared[p.ID] = true
			}
			if t.PipelineEnabled {
				pipeline[p.ID] = true
			}
		}
	}
	return shared, pipeline
}

// skillsUsage prints why and the usage, and records a usage failure.
func (w *WorkspaceActor) skillsUsage(out *strings.Builder, why string) error {
	w.failRyshUsage("%s", why)
	if why != "" {
		fmt.Fprintf(out, "%s\n", why)
	}
	for _, l := range skillsHelp {
		out.WriteString(l)
	}
	return errors.New(strings.TrimSpace(why))
}

var skillsHelp = []string{
	"  ##skills list [--agent A] [--pane <ref>] [--json]   skills each agent pane can use (bare ##skills lists)\n",
	"  ##skills show <name> [--agent A] [--pane <ref>]       print a skill's SKILL.md (redacted)\n",
	"  ##skills where [<name>]      which panes see which skills, by agent kind\n",
	"  ##skills run <name> [args] --pane <ref>[,<ref>...]    start a skill in panes (at most 8)\n",
	"  ##skills fanout <name> [args] --panes a,b,c          the same, for a list of panes\n",
	"  ##skills new <name> [--from <pane>] [--turns N]      draft a project skill from a pane's turns\n",
}

// handleSkillsCommand is `##skills`.
func (w *WorkspaceActor) handleSkillsCommand(out *strings.Builder, paneID string, args []string) error {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "--") {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list", "ls":
		return w.skillsList(out, args)
	case "show":
		return w.skillsShow(out, args)
	case "where":
		return w.skillsWhere(out, args)
	case "run", "fanout":
		return w.skillsRun(out, paneID, args)
	case "new":
		return w.skillsNew(out, paneID, args)
	case "status", "install", "update", "remove":
		return w.skillsUsage(out, "##skills "+sub+": run `rysh skills "+sub+"` in a shell; slice a lists and runs skills only")
	}
	return w.skillsUsage(out, "##skills: unknown subcommand "+strconv.Quote(sub))
}

// skillsFlags splits --agent, --pane/--panes, --json, --from, --turns out of
// args; the rest is positional.
type skillsFlagSet struct {
	agent, pane, from string
	turns             int
	json              bool
	rest              []string
}

func parseSkillsFlags(args []string) (skillsFlagSet, error) {
	f := skillsFlagSet{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		next := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch a {
		case "--agent":
			f.agent, err = next()
		case "--pane", "--panes":
			f.pane, err = next()
		case "--from":
			f.from, err = next()
		case "--turns":
			var v string
			if v, err = next(); err == nil {
				f.turns, err = strconv.Atoi(v)
				if err == nil && (f.turns < 1 || f.turns > skillsNewMaxTurns) {
					err = fmt.Errorf("--turns is 1 to %d", skillsNewMaxTurns)
				}
			}
		case "--json":
			f.json = true
		default:
			f.rest = append(f.rest, a)
		}
		if err != nil {
			return f, err
		}
	}
	return f, nil
}

// skillsFilter keeps entries for agent and for the pane ref resolves to.
func skillsFilter(entries []skills.Entry, panes []ansaPane, agent, ref string) ([]skills.Entry, error) {
	id := ""
	if ref != "" {
		p, refusal := ansaResolveTarget(panes, ref)
		if refusal != nil {
			return nil, errors.New(ansaRefusalLine(refusal))
		}
		id = p.ID
	}
	var out []skills.Entry
	for _, e := range entries {
		if agent != "" && e.Agent != agent {
			continue
		}
		if id != "" {
			found := false
			for _, p := range e.Panes {
				found = found || p == id
			}
			if !found {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func (w *WorkspaceActor) skillsList(out *strings.Builder, args []string) error {
	f, err := parseSkillsFlags(args)
	if err != nil || len(f.rest) > 0 {
		return w.skillsUsage(out, "##skills list: bad arguments")
	}
	entries, panes, err := w.skillsScan()
	if err != nil {
		w.failRysh("##skills: %v", err)
		return err
	}
	if entries, err = skillsFilter(entries, panes, f.agent, f.pane); err != nil {
		w.failRysh("##skills: %v", err)
		return err
	}
	redact := w.skillsRedact()
	type row struct {
		Name        string   `json:"name"`
		Agent       string   `json:"agent"`
		Source      string   `json:"source"`
		State       string   `json:"state,omitempty"`
		Description string   `json:"description"`
		Panes       []string `json:"panes"`
	}
	rows := []row{}
	for _, e := range entries {
		// C-5: a description is a user's text and may hold a pasted token.
		rows = append(rows, row{e.Name, e.Agent, e.Source, e.State, redact(e.Description), e.Panes})
	}
	if f.json {
		b, err := json.Marshal(rows)
		if err != nil {
			return err
		}
		out.Write(append(b, '\n'))
		return nil
	}
	if len(rows) == 0 {
		out.WriteString("no skills found\n")
		return nil
	}
	for _, r := range rows {
		fmt.Fprintf(out, "%-24s %-7s %-8s %s\n", r.Name, r.Agent, r.Source, clipRunes(r.Description, 80))
	}
	return nil
}

func (w *WorkspaceActor) skillsShow(out *strings.Builder, args []string) error {
	f, err := parseSkillsFlags(args)
	if err != nil || len(f.rest) != 1 {
		return w.skillsUsage(out, "##skills show needs one skill name")
	}
	name := f.rest[0]
	if !skills.ValidName(name) {
		return w.skillsUsage(out, "##skills show: "+strconv.Quote(name)+" is not a skill name")
	}
	entries, panes, err := w.skillsScan()
	if err != nil {
		w.failRysh("##skills: %v", err)
		return err
	}
	if entries, err = skillsFilter(entries, panes, f.agent, f.pane); err != nil {
		w.failRysh("##skills: %v", err)
		return err
	}
	var match []skills.Entry
	for _, e := range entries {
		if e.Name == name {
			match = append(match, e)
		}
	}
	switch len(match) {
	case 0:
		w.failRysh("##skills show: no skill %q", name)
		return fmt.Errorf("no skill %q", name)
	case 1:
	default:
		w.failRysh("##skills show: %q is in %d places; name --agent or --pane", name, len(match))
		return fmt.Errorf("%q is ambiguous", name)
	}
	body, err := skills.ReadSkillFile(match[0].Path)
	if err != nil {
		w.failRysh("##skills show: %v", err)
		return err
	}
	fmt.Fprintf(out, "%s (%s, %s)\n\n", name, match[0].Agent, match[0].Source)
	out.WriteString(w.skillsRedact()(string(body)))
	if !strings.HasSuffix(out.String(), "\n") {
		out.WriteString("\n")
	}
	return nil
}

func (w *WorkspaceActor) skillsWhere(out *strings.Builder, args []string) error {
	if len(args) > 1 {
		return w.skillsUsage(out, "##skills where takes at most one skill name")
	}
	entries, _, err := w.skillsScan()
	if err != nil {
		w.failRysh("##skills: %v", err)
		return err
	}
	if len(args) == 1 {
		var keep []skills.Entry
		for _, e := range entries {
			if e.Name == args[0] {
				keep = append(keep, e)
			}
		}
		entries = keep
	}
	if len(entries) == 0 {
		out.WriteString("no skills found\n")
		return nil
	}
	for _, l := range skillsWhereLines(entries) {
		out.WriteString(l + "\n")
	}
	return nil
}

func (w *WorkspaceActor) skillsRun(out *strings.Builder, paneID string, args []string) error {
	f, err := parseSkillsFlags(args)
	if err != nil || len(f.rest) < 1 || f.pane == "" {
		return w.skillsUsage(out, "##skills run needs a skill name and --pane <ref>[,<ref>...]")
	}
	entries, _, err := w.skillsScan()
	if err != nil {
		w.failRysh("##skills: %v", err)
		return err
	}
	shared, pipeline := w.skillsPaneFlags()
	var targets []string
	for _, t := range strings.Split(f.pane, ",") {
		if t = strings.TrimSpace(t); t != "" {
			targets = append(targets, t)
		}
	}
	req := skillsRunRequest{
		From: paneID, Relayed: w.relayedRysh, Skill: f.rest[0], Args: strings.Join(f.rest[1:], " "),
		Targets: targets, Entries: entries, Shared: shared, Pipeline: pipeline,
	}
	res := skillsRunAtEdge(w.ansaRouterFor(), req, w.appendSkillsAudit)
	if !res.OK {
		line := "[" + res.Code + "] " + res.Error
		fmt.Fprintf(out, "##skills: %s\n", line)
		for _, id := range res.Candidates {
			fmt.Fprintf(out, "    %s\n", id)
		}
		if len(res.Sent) > 0 {
			fmt.Fprintf(out, "already started in: %s\n", strings.Join(res.Sent, ", "))
		}
		w.failRysh("%s", line)
		return errors.New(line)
	}
	fmt.Fprintf(out, "started %s in %s\n", req.Skill, strings.Join(res.Sent, ", "))
	return nil
}

func (w *WorkspaceActor) skillsNew(out *strings.Builder, paneID string, args []string) error {
	f, err := parseSkillsFlags(args)
	if err != nil || len(f.rest) != 1 {
		return w.skillsUsage(out, "##skills new needs one skill name")
	}
	from := paneID
	if f.from != "" {
		panes, err := w.ansaRouterFor().tr.Panes()
		if err != nil {
			w.failRysh("##skills new: %v", err)
			return err
		}
		p, refusal := ansaResolveTarget(panes, f.from)
		if refusal != nil {
			w.failRysh("##skills new: %s", ansaRefusalLine(refusal))
			return errors.New(ansaRefusalLine(refusal))
		}
		from = p.ID
	}
	scope := func(caller, target string) error {
		return agentTranscriptScope(w.policy.SearchRules(), caller, false, target)
	}
	if err := skillsNewRefusal(w.relayedRysh, paneID, from, scope); err != nil {
		w.failRysh("%v", err)
		return err
	}
	turnsN := skillsNewDefaultTurns
	if f.turns > 0 {
		turnsN = f.turns
	}
	snap := w.paneSnapshotByID(from)
	if snap == nil {
		w.failRysh("##skills new: no pane %s", from)
		return fmt.Errorf("no pane %s", from)
	}
	kind := strings.TrimSpace(snap.Meta[metaAgentKind])
	sid := strings.TrimSpace(snap.Meta[metaClaudeSessionID])
	if kind != "claude" || sid == "" {
		w.failRysh("##skills new: pane %s has no claude transcript rysh knows (slice a drafts from claude panes)", from)
		return fmt.Errorf("pane %s has no claude transcript", from)
	}
	home, _ := ansaClaudeHome()
	turns, err := claudeUserTurns(home, sid, turnsN)
	if err != nil {
		w.failRysh("##skills new: %v", err)
		return err
	}
	cwd := snap.Meta[metaAgentCwd]
	res, err := skills.WriteDraft(cwd, skills.DraftInput{
		Name: f.rest[0], FromPane: from, SourceKind: kind, Turns: turns,
		Known: w.knownSecretValues(), Redact: w.skillsRedact(), Now: time.Now(),
	})
	if err != nil {
		w.failRysh("%v", err)
		return err
	}
	fmt.Fprintf(out, "draft %s written to .claude/skills/%s in the pane's project (%d turns; %d lines withheld, %d redacted). Fill in its description, then read every step.\n",
		f.rest[0], f.rest[0], len(turns), res.Withheld, res.Redacted)
	return nil
}

// claudeUserTurns is the last n plain user turns of claude session sid: the
// text a person typed, not tool results or rysh/claude command echoes.
func claudeUserTurns(home, sid string, n int) ([]string, error) {
	if home == "" || !ansaClaudeSessionIDRe.MatchString(sid) {
		return nil, errors.New("no claude session id")
	}
	root := filepath.Join(home, "projects")
	des, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	path := ""
	var newest time.Time
	for _, de := range des {
		if !de.IsDir() {
			continue
		}
		p := filepath.Join(root, de.Name(), sid+".jsonl")
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if path == "" || fi.ModTime().After(newest) {
			path, newest = p, fi.ModTime()
		}
	}
	if path == "" {
		return nil, errors.New("the pane's claude transcript was not found")
	}
	fh, err := os.OpenFile(path, os.O_RDONLY|artifactNoFollow, 0)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 0, 64<<10), skillsTranscriptMaxLine)
	var turns []string
	for sc.Scan() {
		if t, ok := claudeUserText(sc.Bytes()); ok {
			turns = append(turns, t)
			if len(turns) > n {
				turns = turns[1:]
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return turns, nil
}

// claudeUserText is the typed text of one transcript line, if it is a user
// turn a person wrote.
func claudeUserText(line []byte) (string, bool) {
	var rec struct {
		Type    string `json:"type"`
		IsMeta  bool   `json:"isMeta"`
		Message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "user" || rec.IsMeta || rec.Message.Role != "user" {
		return "", false
	}
	var text string
	if json.Unmarshal(rec.Message.Content, &text) != nil {
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			return "", false
		}
		var parts []string
		for _, b := range blocks {
			if b.Type != "text" {
				return "", false // a tool result, not a typed turn
			}
			parts = append(parts, b.Text)
		}
		text = strings.Join(parts, "\n")
	}
	text = strings.TrimSpace(text)
	if text == "" || strings.HasPrefix(text, "<command-") || strings.HasPrefix(text, "<local-command") ||
		strings.HasPrefix(text, "<system-reminder>") {
		return "", false
	}
	return text, true
}
