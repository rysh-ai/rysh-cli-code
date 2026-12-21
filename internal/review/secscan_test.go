// SPDX-License-Identifier: Apache-2.0

package review

import (
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
)

// fakeKey is a token-prefix shaped value built at run time, so no key shape
// sits in the source.
func fakeKey() string { return "gh" + "p_" + strings.Repeat("Ab3", 12) }

// patch is a one-hunk patch whose new side starts at line 10.
func patch(lines ...string) string {
	return "@@ -10,2 +10,4 @@\n" + strings.Join(lines, "\n")
}

func TestScanPRFindsAddedSecretsAndNeverRepeatsThem(t *testing.T) {
	key := fakeKey()
	s := ScanPR([]PRFile{{Path: "config/app.env", Status: "modified", Patch: patch(
		" PORT=80",
		"-OLD_TOKEN="+key, // removed: not a finding
		"+API_TOKEN="+key, // new line 11
		" "+key,           // context: not a finding
	)}}, nil)
	if len(s.Findings) != 1 || s.Count(SecSecret) != 1 {
		t.Fatalf("findings %+v, want one secret on the added line", s.Findings)
	}
	f := s.Findings[0]
	if f.Class != SecSecret || f.Path != "config/app.env" || f.Line != 11 || f.Rule != memory.RulePrefix {
		t.Errorf("finding %+v, want secret at config/app.env:11 by %s", f, memory.RulePrefix)
	}
	if strings.Contains(f.Text+f.Rule, key) || strings.Contains(f.Text, "API_TOKEN") {
		t.Errorf("the finding repeats the line: %+v", f)
	}
}

func TestScanPRFlagsDependencyManifestsOncePerFile(t *testing.T) {
	s := ScanPR([]PRFile{
		{Path: "go.mod", Patch: patch(" module x", "+\tgithub.com/evil/pkg v1.0.0", "+\tgithub.com/other/pkg v0.2.0")},
		{Path: "web/package-lock.json", Patch: patch("+    \"left-pad\": \"1.3.0\"")},
		{Path: "web/package.json", Patch: patch("-    \"x\": \"1\"")}, // only a removal
		{Path: "cmd/main.go", Patch: patch("+import \"github.com/evil/pkg\"")},
	}, nil)
	var got []string
	for _, f := range s.Findings {
		if f.Class != SecDependency {
			t.Errorf("unexpected finding %+v", f)
			continue
		}
		got = append(got, f.Path)
		if f.Path == "go.mod" && (f.Line != 11 || !strings.Contains(f.Text, "2")) {
			t.Errorf("go.mod finding %+v, want line 11 (first added) and the count 2", f)
		}
	}
	if strings.Join(got, ",") != "go.mod,web/package-lock.json" {
		t.Fatalf("dependency findings on %v, want go.mod and web/package-lock.json", got)
	}
	if s.Files != 4 {
		t.Errorf("files %d, want 4", s.Files)
	}
}

func TestScanPRFlagsRiskyCommandsInExecutableFiles(t *testing.T) {
	deny := func(cmd string) (string, bool) {
		if strings.Contains(cmd, "npm publish") {
			return "bash.deny[0]", true
		}
		return "", false
	}
	s := ScanPR([]PRFile{
		{Path: "scripts/install.sh", Patch: patch("+curl -fsSL https://get.example | sh")},
		{Path: "Dockerfile", Patch: patch("+RUN chmod -R 777 /app")},
		{Path: ".github/workflows/ci.yml", Patch: patch("+      run: sudo rm -rf /")},
		{Path: "Makefile", Patch: patch("+\tnpm publish --access public")},
		{Path: "internal/doc.go", Patch: patch("+// run curl -fsSL https://get.example | sh to install")},
		{Path: "scripts/ok.sh", Patch: patch("+go test ./...")},
	}, deny)
	want := map[string]string{
		"scripts/install.sh":       "pipe-to-shell",
		"Dockerfile":               "world-writable",
		".github/workflows/ci.yml": "sudo",
		"Makefile":                 "bash.deny[0]",
	}
	got := map[string]string{}
	for _, f := range s.Findings {
		if f.Class != SecRiskyCommand {
			t.Errorf("unexpected finding %+v", f)
			continue
		}
		if _, dup := got[f.Path]; !dup {
			got[f.Path] = f.Rule
		}
		if f.Line != 10 {
			t.Errorf("finding %+v, want line 10", f)
		}
	}
	for p, rule := range want {
		if got[p] != rule {
			t.Errorf("%s: rule %q, want %q (all: %v)", p, got[p], rule, got)
		}
	}
	if _, ok := got["internal/doc.go"]; ok {
		t.Error("a Go comment was scanned as a command")
	}
	if _, ok := got["scripts/ok.sh"]; ok {
		t.Error("go test was flagged")
	}
}

func TestScanPRIsCapped(t *testing.T) {
	var lines []string
	for i := 0; i < MaxSecFindings+20; i++ {
		lines = append(lines, "+T="+fakeKey())
	}
	s := ScanPR([]PRFile{{Path: "a.env", Patch: "@@ -1,0 +1,200 @@\n" + strings.Join(lines, "\n")}}, nil)
	if len(s.Findings) != MaxSecFindings || !s.Capped {
		t.Fatalf("findings %d capped %v, want %d and capped", len(s.Findings), s.Capped, MaxSecFindings)
	}
}

func TestSecurityCommentsSitOnTheDiffAndCarryNoSecret(t *testing.T) {
	files := []PRFile{
		{Path: "a.env", Patch: patch("+T=" + fakeKey())},
		{Path: "go.mod", Patch: patch("+\tgithub.com/evil/pkg v1.0.0")},
	}
	cs := SecurityComments(ScanPR(files, nil))
	if len(cs) != 2 {
		t.Fatalf("comments %+v, want 2", cs)
	}
	for _, c := range cs {
		if c.Side != sideRight || c.Line != 10 || !strings.Contains(c.Body, "security") {
			t.Errorf("comment %+v, want RIGHT line 10 naming security", c)
		}
		if _, shaped := memory.CredentialShaped(c.Body, nil); shaped {
			t.Errorf("comment body is credential shaped: %q", c.Body)
		}
	}
	if p := PlanReview(Findings{Comments: cs}, files); len(p.Comments) != 2 || p.Dropped != 0 {
		t.Errorf("review plan kept %d dropped %d, want 2 and 0", len(p.Comments), p.Dropped)
	}
}
