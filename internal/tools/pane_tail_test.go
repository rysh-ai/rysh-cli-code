// SPDX-License-Identifier: Apache-2.0

package tools

// N3a (sprint 0.2.18 row U1; security-lead's conditions at the 0.2.17 freeze,
// e20-v0217-s0-verdict.md): a humanoid may relay the tail of the pane its owner
// pinned the chat to — only that pane, bounded, SecretNAT-redacted, every relay
// audited. pane_inspect stays off humanoids (ledger 113 C1).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

type tailFetch struct {
	calls []string
	out   string
}

func (f *tailFetch) fetch(_ context.Context, pane string) (string, error) {
	f.calls = append(f.calls, pane)
	return f.out, nil
}

func newTailForTest(pin string, out string, known []string) (*PaneTailTool, *tailFetch, *[]PaneTailAudit) {
	f := &tailFetch{out: out}
	var audits []PaneTailAudit
	t := newPaneTailTool(func() string { return pin }, f.fetch,
		func() []string { return known },
		func(a PaneTailAudit) error { audits = append(audits, a); return nil })
	return t, f, &audits
}

func runTail(t *testing.T, tool *PaneTailTool, params string) *ToolOutput {
	t.Helper()
	out, err := tool.Execute(context.Background(), json.RawMessage(params))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return out
}

func numbered(n int) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "line %03d\n", i)
	}
	return b.String()
}

// fakeGitHubToken is a GitHub-token-shaped test value, assembled at run time.
func fakeGitHubToken() string { return "gh" + "p_" + strings.Repeat("Q7rT", 9) }

func TestPaneTailRefusesWithoutAGrant(t *testing.T) {
	tool, f, audits := newTailForTest("", numbered(5), nil)
	out := runTail(t, tool, `{}`)
	if out.Error == "" || !strings.Contains(out.Error, "pinned") {
		t.Fatalf("no grant: want a refusal naming the pin, got %+v", out)
	}
	if len(f.calls) != 0 || len(*audits) != 0 {
		t.Fatalf("no grant: the pane was read (%v) or audited (%d)", f.calls, len(*audits))
	}
}

func TestPaneTailReadsOnlyTheGrantedPane(t *testing.T) {
	tool, f, _ := newTailForTest("a1b2c3d4e5f6", numbered(3), nil)
	if out := runTail(t, tool, `{}`); out.Error != "" {
		t.Fatalf("granted read failed: %s", out.Error)
	}
	if len(f.calls) != 1 || f.calls[0] != "a1b2c3d4e5f6" {
		t.Fatalf("read %v, want exactly the granted pane", f.calls)
	}
	// The schema has no pane_id: naming a pane (or anything else) is refused,
	// so the model cannot ask for another pane's output.
	for _, p := range []string{`{"pane_id":"f6e5d4c3b2a1"}`, `{"pane":"x"}`, `{"lines":5,"title":true}`} {
		out := runTail(t, tool, p)
		if out.Error == "" {
			t.Errorf("params %s: want a refusal, got %q", p, out.Content)
		}
	}
	if len(f.calls) != 1 {
		t.Fatalf("a refused call read the pane: %v", f.calls)
	}
	if strings.Contains(tool.Spec().Description, "pane_inspect") ||
		strings.Contains(string(tool.Spec().Parameters), "pane_id") {
		t.Fatal("the spec must not offer a pane choice")
	}
}

func TestPaneTailIsBounded(t *testing.T) {
	tool, _, _ := newTailForTest("p1", numbered(200), nil)

	out := runTail(t, tool, `{}`)
	if got := strings.Count(out.Content, "line "); got != paneTailDefaultLines {
		t.Fatalf("default: %d lines, want %d", got, paneTailDefaultLines)
	}
	if !strings.Contains(out.Content, "line 200") || strings.Contains(out.Content, "line 180\n") {
		t.Fatalf("default: not the last %d lines:\n%s", paneTailDefaultLines, out.Content)
	}
	out = runTail(t, tool, `{"lines":5000}`)
	if got := strings.Count(out.Content, "line "); got != paneTailMaxLines {
		t.Fatalf("lines 5000: %d lines, want the cap %d", got, paneTailMaxLines)
	}

	long := strings.Repeat("x", 3000) + "\n" + strings.Repeat("y", 3000) + "\n"
	tool, _, audits := newTailForTest("p1", long, nil)
	out = runTail(t, tool, `{}`)
	if len(out.Content) > paneTailMaxBytes+256 { // + the short header
		t.Fatalf("answer is %d bytes, cap %d", len(out.Content), paneTailMaxBytes)
	}
	if !strings.Contains(out.Content, "yyyy") || !(*audits)[0].Truncated {
		t.Fatalf("byte cap keeps the end and says it cut: %+v", (*audits)[0])
	}
}

func TestPaneTailRedactsBeforeRelay(t *testing.T) {
	known := "correct-horse-battery-staple-42"
	tok := fakeGitHubToken()
	screen := strings.Join([]string{
		"$ deploy --verbose",
		"using key " + known + " for upload",
		"token " + tok,
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		"build ok",
	}, "\n") + "\n"
	tool, _, audits := newTailForTest("p1", screen, []string{known})
	out := runTail(t, tool, `{}`)
	if out.Error != "" {
		t.Fatalf("read failed: %s", out.Error)
	}
	for _, secret := range []string{known, tok, "BEGIN OPENSSH PRIVATE KEY"} {
		if strings.Contains(out.Content, secret) {
			t.Fatalf("relayed text still carries a secret (rule under test leaked):\n%s", out.Content)
		}
	}
	for _, kept := range []string{"$ deploy --verbose", "build ok"} {
		if !strings.Contains(out.Content, kept) {
			t.Errorf("ordinary line %q was dropped:\n%s", kept, out.Content)
		}
	}
	if !strings.Contains(out.Content, "[redacted:") || !strings.Contains(out.Content, "[line withheld") {
		t.Fatalf("want redaction and withheld markers:\n%s", out.Content)
	}
	a := (*audits)[0]
	if a.Redacted < 2 || a.Withheld < 1 {
		t.Fatalf("audit counts: %+v, want >= 2 redacted, >= 1 withheld", a)
	}
}

// A secret split by the byte cap must not slip past the detectors: redaction
// runs on whole lines before the cap.
func TestPaneTailRedactsBeforeTheByteCap(t *testing.T) {
	tok := fakeGitHubToken()
	pad := strings.Repeat("z", paneTailMaxBytes-20)
	tool, _, _ := newTailForTest("p1", "token "+tok+pad+"\n", nil)
	out := runTail(t, tool, `{}`)
	if strings.Contains(out.Content, tok[len(tok)-12:]) {
		t.Fatalf("a cut secret's tail reached the answer:\n%.200s", out.Content)
	}
}

func TestPaneTailAuditsEveryRelayWithoutContent(t *testing.T) {
	known := "correct-horse-battery-staple-42"
	tool, _, audits := newTailForTest("a1b2c3d4e5f6", numbered(3)+"key "+known+"\n", []string{known})
	runTail(t, tool, `{"lines":2}`)
	runTail(t, tool, `{}`)
	if len(*audits) != 2 {
		t.Fatalf("%d audit records, want one per relay", len(*audits))
	}
	a := (*audits)[0]
	if a.PaneID != "a1b2c3d4e5f6" || a.Lines != 2 || a.Bytes <= 0 {
		t.Fatalf("audit record %+v", a)
	}
	b, _ := json.Marshal(*audits)
	if strings.Contains(string(b), known) || strings.Contains(string(b), "line 00") {
		t.Fatalf("the audit record carries pane content: %s", b)
	}
}

// security-lead ledger 242: the audit is a durable write, and a relay whose
// audit record cannot be written is refused (fail closed): no content leaves.
func TestPaneTailRefusesWhenTheAuditFails(t *testing.T) {
	known := "correct-horse-battery-staple-42"
	f := &tailFetch{out: "build ok\nkey " + known + "\n"}
	for _, tc := range []struct {
		name  string
		audit func(PaneTailAudit) error
	}{
		{"audit write fails", func(PaneTailAudit) error { return errors.New("stream unavailable") }},
		{"no audit at all", nil},
	} {
		tool := newPaneTailTool(func() string { return "p1" }, f.fetch, func() []string { return []string{known} }, tc.audit)
		out := runTail(t, tool, `{}`)
		if out.Error == "" || !strings.Contains(out.Error, "audit") {
			t.Errorf("%s: want a refusal naming the audit, got %+v", tc.name, out)
		}
		if strings.Contains(out.Content, "build ok") || strings.Contains(out.Error, "build ok") {
			t.Errorf("%s: pane content left without an audit record", tc.name)
		}
	}
}
