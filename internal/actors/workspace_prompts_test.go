// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/promptlib"
)

// PROMPT-LIB (root design 150): ##prompts decides everything before a byte is
// typed, and types one line by the ##ansa prompt route.

func promptsRepo(t *testing.T, files map[string]string) promptlib.Lib {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".rysh", "prompts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name+".md"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return promptlib.Lib{RepoRoot: root}
}

func TestPromptsEntryInTableAndHelp(t *testing.T) {
	c, ok := ryshCommandIndex["prompts"]
	if !ok {
		t.Fatal("no prompts entry in the ## table")
	}
	if !c.statusAware {
		t.Error("prompts entry is not statusAware")
	}
	help := strings.Join(c.help, "")
	for _, verb := range []string{"##prompts list", "##prompts show", "##prompts use"} {
		if !strings.Contains(help, verb) {
			t.Errorf("help lacks %q:\n%s", verb, help)
		}
	}
	if p, ok := ryshCommandIndex["prompt"]; !ok || p == c {
		t.Error("##prompt (send and wait) must stay its own entry")
	}
}

func TestPromptsUseRefusedWhenRelayed(t *testing.T) {
	res := promptsPrepare(promptsUseRequest{Ref: "review@1", Args: []string{"pr=12"}, Relayed: true, TargetKind: "claude"})
	if res.Code != promptsErrRelayed || res.Text != "" {
		t.Errorf("relayed use = %+v, want refused %q with no text", res, promptsErrRelayed)
	}
}

func TestPromptsUseRefusesAgentMismatch(t *testing.T) {
	lib := promptsRepo(t, map[string]string{"cx": "---\nname: cx\nversion: 1\nagent: codex\n---\nfor codex only\n"})
	for _, kind := range []string{"claude", ""} {
		res := promptsPrepare(promptsUseRequest{Ref: "cx", TargetKind: kind, Lib: lib})
		if res.Code != promptsErrAgent || res.Text != "" {
			t.Errorf("kind %q: %+v, want refused %q", kind, res, promptsErrAgent)
		}
	}
	if res := promptsPrepare(promptsUseRequest{Ref: "cx", TargetKind: "codex", Lib: lib}); res.Code != "" || res.Text != "for codex only" {
		t.Errorf("codex target: %+v", res)
	}
}

func TestPromptsUseTextIsOneLine(t *testing.T) {
	lib := promptsRepo(t, map[string]string{"multi": "---\nname: multi\nversion: 2\nvars: [pr, who]\n---\nLook at PR {{pr}}.\n\n  Then ask {{who}}.\n"})
	res := promptsPrepare(promptsUseRequest{Ref: "multi@2", Args: []string{"pr=12", "who=ana"}, TargetKind: "claude", Lib: lib})
	if res.Code != "" || res.Err != nil {
		t.Fatalf("use = %+v", res)
	}
	if res.Text != "Look at PR 12. Then ask ana." || res.Prompt.Source != promptlib.SourceRepo {
		t.Errorf("text = %q (source %s)", res.Text, res.Prompt.Source)
	}
	for _, args := range [][]string{{"pr"}, {"pr=12", "pr=13", "who=x"}, {"=12"}, {"pr=12"}} {
		r := promptsPrepare(promptsUseRequest{Ref: "multi", Args: args, TargetKind: "claude", Lib: lib})
		if r.Code == "" || r.Text != "" {
			t.Errorf("args %v: %+v, want a refusal", args, r)
		}
	}
	if r := promptsPrepare(promptsUseRequest{Ref: "multi@1", Args: []string{"pr=1", "who=x"}, TargetKind: "claude", Lib: lib}); r.Code != promptsErrNoPrompt {
		t.Errorf("multi@1: %+v, want %q", r, promptsErrNoPrompt)
	}
}

func TestPromptsListNamesSourceAndShadow(t *testing.T) {
	lib := promptsRepo(t, map[string]string{"review": "---\nname: review\nversion: 2\nvars: [pr]\n---\nours {{pr}}\n"})
	ps, errs := lib.List()
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	text := strings.Join(promptsListLines(ps), "\n")
	var reviewLine string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "review") {
			reviewLine = l
		}
	}
	for _, want := range []string{"review", "2", "repo", "pr", "replaces built-in"} {
		if !strings.Contains(reviewLine, want) {
			t.Errorf("review line %q lacks %q", reviewLine, want)
		}
	}
	if !strings.Contains(text, "fix-failing-test") || !strings.Contains(text, "built-in") {
		t.Errorf("list lacks the built-ins:\n%s", text)
	}
}

func TestPromptsShowMasksKnownSecret(t *testing.T) {
	known := "kn0wn" + strings.Repeat("Q7x", 6) + time.Now().UTC().Format("150405")
	lib := promptsRepo(t, map[string]string{"deploy": "---\nname: deploy\nversion: 1\n---\nDeploy with token " + known + " and report.\n"})
	p, err := lib.Get("deploy")
	if err != nil {
		t.Fatal(err)
	}
	got := promptsShowText(p, []string{known})
	if strings.Contains(got, known) {
		t.Fatal("show printed a known secret")
	}
	for _, want := range []string{"deploy", "version: 1", "repo", "and report."} {
		if !strings.Contains(got, want) {
			t.Errorf("show lacks %q:\n%s", want, got)
		}
	}
}
