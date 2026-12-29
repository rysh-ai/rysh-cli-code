// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/skills"
)

// SKILLS-CMD a (design 148, security-lead 16157): ##skills run types a skill
// invoke into other panes, so every rule is all or nothing and audited first.

func skillsPanes() []ansaPane {
	kind := func(k, cwd string) map[string]string {
		return map[string]string{metaAgentKind: k, metaAgentCwd: cwd}
	}
	return []ansaPane{
		{ID: "pane-me", GivenName: "me", Meta: kind("claude", "/proj")},
		{ID: "pane-cl1", GivenName: "cl1", Meta: kind("claude", "/proj")},
		{ID: "pane-cl2", GivenName: "cl2", Meta: kind("claude", "/other")},
		{ID: "pane-cdx", GivenName: "cdx", Meta: kind("codex", "/proj")},
		{ID: "pane-oc", GivenName: "oc", Meta: kind("opencode", "/proj")},
		{ID: "pane-dupa", GivenName: "dup", Meta: kind("claude", "/proj")},
		{ID: "pane-dupb", GivenName: "dup", Meta: kind("claude", "/proj")},
	}
}

func skillsEntries() []skills.Entry {
	return []skills.Entry{
		{Name: "pr-writer", Agent: "claude", Source: skills.SourceUser, Panes: []string{"pane-me", "pane-cl1", "pane-cl2", "pane-dupa", "pane-dupb"}},
		{Name: "proj-only", Agent: "claude", Source: skills.SourceProject, Panes: []string{"pane-me", "pane-cl1", "pane-dupa", "pane-dupb"}},
		{Name: "cx", Agent: "codex", Source: skills.SourceUser, Panes: []string{"pane-cdx"}},
	}
}

type skillsAuditRec struct {
	entries     []skillsAuditEntry
	sentAtAudit []int
	err         error
}

func (a *skillsAuditRec) fn(tr *fakeAnsaTransport) func(skillsAuditEntry) error {
	return func(e skillsAuditEntry) error {
		a.entries = append(a.entries, e)
		a.sentAtAudit = append(a.sentAtAudit, len(tr.sent()))
		return a.err
	}
}

func skillsReq(skill, args string, targets ...string) skillsRunRequest {
	return skillsRunRequest{From: "pane-me", Skill: skill, Args: args, Targets: targets, Entries: skillsEntries()}
}

func runSkills(t *testing.T, tr *fakeAnsaTransport, req skillsRunRequest) (skillsRunResult, *skillsAuditRec) {
	t.Helper()
	if tr.panes == nil {
		tr.panes = skillsPanes()
	}
	a := &skillsAuditRec{}
	return skillsRunAtEdge(&ansaRouter{tr: tr}, req, a.fn(tr)), a
}

func wantRefused(t *testing.T, tr *fakeAnsaTransport, res skillsRunResult, code string) {
	t.Helper()
	if res.OK || res.Code != code {
		t.Errorf("result = %+v, want refused %q", res, code)
	}
	if sent := tr.sent(); len(sent) != 0 {
		t.Errorf("a refused run still typed into %d pane(s): %+v", len(sent), sent)
	}
}

func TestSkillsEntryInTableAndHelp(t *testing.T) {
	c, ok := ryshCommandIndex["skills"]
	if !ok {
		t.Fatal("no skills entry in the ## table")
	}
	if !c.statusAware {
		t.Error("skills entry is not statusAware")
	}
	help := strings.Join(c.help, "")
	for _, verb := range []string{"##skills list", "##skills show", "##skills where", "##skills run", "##skills fanout", "##skills new"} {
		if !strings.Contains(help, verb) {
			t.Errorf("help lacks %q:\n%s", verb, help)
		}
	}
}

func TestSkillsWhereGroupsByAgentKind(t *testing.T) {
	lines := skillsWhereLines(skillsEntries())
	text := strings.Join(lines, "\n")
	ic, ix := strings.Index(text, "claude"), strings.Index(text, "codex")
	if ic < 0 || ix < 0 || ic > ix {
		t.Fatalf("where is not grouped claude then codex:\n%s", text)
	}
	if !strings.Contains(text[ic:ix], "pr-writer") || !strings.Contains(text[ix:], "cx") || strings.Contains(text[ix:], "pr-writer") {
		t.Errorf("skills under the wrong kind:\n%s", text)
	}
}

func TestSkillsRunRefusesSharedPane(t *testing.T) {
	tr := &fakeAnsaTransport{}
	req := skillsReq("pr-writer", "", "pane-cl1")
	req.Shared = map[string]bool{"pane-cl1": true}
	res, _ := runSkills(t, tr, req)
	wantRefused(t, tr, res, skillsErrShared)
}

func TestSkillsRunRefusesPipelineTab(t *testing.T) {
	tr := &fakeAnsaTransport{}
	req := skillsReq("pr-writer", "", "pane-cl1")
	req.Pipeline = map[string]bool{"pane-cl1": true}
	res, _ := runSkills(t, tr, req)
	wantRefused(t, tr, res, skillsErrPipeline)
}

func TestSkillsRunRefusesPaneAtAPrompt(t *testing.T) {
	tr := &fakeAnsaTransport{screens: [][]string{screen(
		"Do you want to proceed?",
		"❯ 1. Yes",
		"  2. No, and tell Claude what to do differently (esc)",
	)}}
	res, _ := runSkills(t, tr, skillsReq("pr-writer", "", "pane-cl1"))
	wantRefused(t, tr, res, skillsErrAtPrompt)
}

// 16157 L-1: the prompt is checked again right before each target is typed.
func TestSkillsRunRechecksPromptAtSend(t *testing.T) {
	tr := &fakeAnsaTransport{screens: [][]string{
		nil,
		screen("Do you want to proceed?", "❯ 1. Yes", "  2. No, and tell Claude what to do differently (esc)"),
	}}
	res, _ := runSkills(t, tr, skillsReq("pr-writer", "", "pane-cl1"))
	wantRefused(t, tr, res, skillsErrAtPrompt)
	if tr.screenCall < 2 {
		t.Errorf("screen read %d time(s), want a re-read at send", tr.screenCall)
	}
}

func TestSkillsRunRefusesKindWithNoSkillsDir(t *testing.T) {
	tr := &fakeAnsaTransport{}
	res, _ := runSkills(t, tr, skillsReq("pr-writer", "", "pane-oc"))
	wantRefused(t, tr, res, skillsErrNoSkillsDir)
}

func TestSkillsRunRefusesSkillNotVisibleToTarget(t *testing.T) {
	for name, req := range map[string]skillsRunRequest{
		"project skill, other cwd": skillsReq("proj-only", "", "pane-cl2"),
		"claude skill, codex pane": skillsReq("pr-writer", "", "pane-cdx"),
		"no such skill":            skillsReq("nope", "", "pane-cl1"),
	} {
		tr := &fakeAnsaTransport{}
		res, _ := runSkills(t, tr, req)
		if res.OK || res.Code != skillsErrNotVisible || len(tr.sent()) != 0 {
			t.Errorf("%s: %+v sent %d", name, res, len(tr.sent()))
		}
	}
}

func TestSkillsRunRefusedWhenRelayed(t *testing.T) {
	tr := &fakeAnsaTransport{}
	req := skillsReq("pr-writer", "", "pane-cl1")
	req.Relayed = true
	res, _ := runSkills(t, tr, req)
	wantRefused(t, tr, res, skillsErrRelayed)
}

func TestSkillsRunAllOrNothing(t *testing.T) {
	tr := &fakeAnsaTransport{}
	res, a := runSkills(t, tr, skillsReq("pr-writer", "x", "pane-cl1", "pane-cl2", "pane-oc"))
	wantRefused(t, tr, res, skillsErrNoSkillsDir)
	if res.Pane != "pane-oc" {
		t.Errorf("refusal names pane %q, want pane-oc", res.Pane)
	}
	for _, e := range a.entries {
		if e.Outcome == "sent" {
			t.Errorf("a refused run audited as sent: %+v", e)
		}
	}
}

func TestSkillsRunCapEightPanes(t *testing.T) {
	var panes []ansaPane
	var refs []string
	var vis []string
	for i := 0; i < 9; i++ {
		id := "pane-n" + string(rune('a'+i))
		panes = append(panes, ansaPane{ID: id, Meta: map[string]string{metaAgentKind: "claude", metaAgentCwd: "/proj"}})
		refs = append(refs, id)
		vis = append(vis, id)
	}
	req := skillsRunRequest{From: "pane-me", Skill: "pr-writer", Targets: refs,
		Entries: []skills.Entry{{Name: "pr-writer", Agent: "claude", Source: skills.SourceUser, Panes: vis}}}
	tr := &fakeAnsaTransport{panes: panes}
	res, _ := runSkills(t, tr, req)
	wantRefused(t, tr, res, skillsErrTooMany)

	tr8 := &fakeAnsaTransport{panes: panes}
	req.Targets = refs[:8]
	res8, _ := runSkills(t, tr8, req)
	if !res8.OK || len(tr8.sent()) != 8 {
		t.Errorf("8 targets: %+v sent %d, want OK and 8", res8, len(tr8.sent()))
	}
}

func TestSkillsRunWritesAuditBeforeSend(t *testing.T) {
	tr := &fakeAnsaTransport{}
	args := "fix the title"
	res, a := runSkills(t, tr, skillsReq("pr-writer", args, "pane-cl1", "@cl2"))
	if !res.OK || len(tr.sent()) != 2 {
		t.Fatalf("result %+v sent %d, want OK and 2", res, len(tr.sent()))
	}
	if len(a.entries) == 0 || a.sentAtAudit[0] != 0 {
		t.Fatalf("audit %+v written after %v sends, want before any", a.entries, a.sentAtAudit)
	}
	e := a.entries[0]
	if e.Caller != "pane-me" || e.Skill != "pr-writer" || e.ArgBytes != len(args) || e.Outcome == "" {
		t.Errorf("audit entry = %+v", e)
	}
	if strings.Join(e.Targets, ",") != "pane-cl1,pane-cl2" {
		t.Errorf("audit targets = %v, want resolved ids", e.Targets)
	}
}

func TestSkillsRunAuditFailSendsNothing(t *testing.T) {
	tr := &fakeAnsaTransport{panes: skillsPanes()}
	a := &skillsAuditRec{err: errors.New("disk full")}
	res := skillsRunAtEdge(&ansaRouter{tr: tr}, skillsReq("pr-writer", "", "pane-cl1"), a.fn(tr))
	wantRefused(t, tr, res, skillsErrAudit)
}

func TestSkillsRunClaudeInvokeText(t *testing.T) {
	if got := skillsInvokeText("claude", "pr-writer", "fix the title"); got != "/pr-writer fix the title" {
		t.Errorf("invoke = %q", got)
	}
	if got := skillsInvokeText("claude", "pr-writer", ""); got != "/pr-writer" {
		t.Errorf("invoke no args = %q", got)
	}
	tr := &fakeAnsaTransport{}
	res, _ := runSkills(t, tr, skillsReq("pr-writer", "fix the title", "@cl1"))
	sent := tr.sent()
	if !res.OK || len(sent) != 1 || sent[0].PaneID != "pane-cl1" || sent[0].Text != "/pr-writer fix the title" || sent[0].Mode != msg.AnsaModePrompt {
		t.Errorf("result %+v sent %+v", res, sent)
	}
}

// 16157 C-1: args never carry their own Enter or an escape sequence.
func TestSkillsRunRefusesControlBytesInArgs(t *testing.T) {
	for name, args := range map[string]string{
		"newline": "a\nb", "cr": "a\rb", "esc": "a\x1b[2Jb", "nul": "a\x00b", "tab": "a\tb", "del": "a\x7fb",
		"over 4 KiB": strings.Repeat("a", skillsRunMaxArgBytes+1),
	} {
		tr := &fakeAnsaTransport{}
		res, _ := runSkills(t, tr, skillsReq("pr-writer", args, "pane-cl1"))
		if res.OK || res.Code != skillsErrBadArgs || len(tr.sent()) != 0 {
			t.Errorf("%s: %+v sent %d", name, res, len(tr.sent()))
		}
	}
	tr := &fakeAnsaTransport{}
	if res, _ := runSkills(t, tr, skillsReq("pr-writer", strings.Repeat("a", skillsRunMaxArgBytes), "pane-cl1")); !res.OK {
		t.Errorf("4 KiB of plain args refused: %+v", res)
	}
}

// 16157 C-2: every target refusal ##ansa prompt gives, ##skills run gives
// too, with the same code, and it delivers as a prompt like ##ansa prompt.
func TestSkillsRunCallerSameAsAnsaPrompt(t *testing.T) {
	cases := []struct {
		name, ref, code string
		probeErr        error
	}{
		{"unknown", "@ghost", msg.AnsaErrUnknownTarget, nil},
		{"ambiguous", "@dup", msg.AnsaErrAmbiguousTarget, nil},
		{"unreachable", "pane-cl1", msg.AnsaErrUnreachable, errors.New("gone")},
		{"empty", "", msg.AnsaErrNoTarget, nil},
	}
	for _, c := range cases {
		// What ##ansa prompt answers for the same ref.
		atr := &fakeAnsaTransport{panes: skillsPanes(), probeErr: c.probeErr}
		ansaCode := ""
		if p, ref := ansaResolveTarget(atr.panes, c.ref); ref != nil {
			ansaCode = ref.Code
		} else {
			ansaCode = (&ansaRouter{tr: atr}).Route(msg.NewAnsaRoute("pane-me", p.ID, msg.AnsaModePrompt, "x")).Code
		}
		if ansaCode != c.code {
			t.Fatalf("%s: fixture: ansa prompt gives %q, want %q", c.name, ansaCode, c.code)
		}
		tr := &fakeAnsaTransport{probeErr: c.probeErr}
		res, _ := runSkills(t, tr, skillsReq("pr-writer", "", c.ref))
		if res.OK || res.Code != ansaCode || len(tr.sent()) != 0 {
			t.Errorf("%s: skills run = %+v sent %d, want ansa prompt's %q", c.name, res, len(tr.sent()), ansaCode)
		}
		if c.code == msg.AnsaErrAmbiguousTarget && len(res.Candidates) != 2 {
			t.Errorf("ambiguous: candidates %v, want both ids", res.Candidates)
		}
	}
}

// 16157 C-4: ##skills new is refused when relayed.
func TestDraftRefusedWhenRelayed(t *testing.T) {
	allow := func(caller, from string) error { return nil }
	if err := skillsNewRefusal(true, "pane-me", "pane-me", allow); err == nil {
		t.Error("relayed ##skills new: want a refusal")
	}
	if err := skillsNewRefusal(false, "pane-me", "pane-me", allow); err != nil {
		t.Errorf("own pane, not relayed: %v", err)
	}
}

func TestNewHonoursTranscriptScope(t *testing.T) {
	deny := func(caller, from string) error {
		if caller != from {
			return errors.New("search scope: other pane")
		}
		return nil
	}
	if err := skillsNewRefusal(false, "pane-me", "pane-cl1", deny); err == nil {
		t.Error("##skills new --from another pane the scope denies: want a refusal")
	}
	if err := skillsNewRefusal(false, "pane-me", "pane-me", deny); err != nil {
		t.Errorf("own pane: %v", err)
	}
}

// 16157 C-5: the audit file is 0600.
func TestSkillsAuditFileIsOwnerOnly(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sess", skillsAuditFile)
	if err := appendSkillsAudit(p, skillsAuditEntry{Caller: "pane-me", Skill: "pr-writer", Outcome: "sent"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("audit mode %v, want 0600", info.Mode().Perm())
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"skill":"pr-writer"`) {
		t.Errorf("audit line = %s", b)
	}
}
