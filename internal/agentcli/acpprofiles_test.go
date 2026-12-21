// SPDX-License-Identifier: Apache-2.0

package agentcli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ACP-ANY (design 136 RED 1, 2, 4, 6).

// dispatchNames stands in for the live ## table (the actors test checks that).
func dispatchNames(n string) bool {
	return slices.Contains([]string{"acp", "agents", "pane", "tab", "workspace", "help"}, n)
}

func TestACPProfileBecomesPaneType(t *testing.T) {
	ps, err := ParseACPProfiles([]byte("acp_agents:\n  - name: goose\n    command: goose\n    args: [acp]\n    sign_in: run goose configure first\n"), dispatchNames)
	if err != nil || len(ps) != 1 {
		t.Fatalf("parse = %+v, %v", ps, err)
	}
	p := ps[0]
	if p.Name != "goose" || p.Command != "goose" || !slices.Equal(p.Args, []string{"acp"}) || p.Source != ACPFile || p.SignIn != "run goose configure first" {
		t.Errorf("profile = %+v", p)
	}
	if got := p.Argv([]string{"--verbose"}); !slices.Equal(got, []string{"goose", "acp", "--verbose"}) {
		t.Errorf("argv = %q", got)
	}
	if got := p.Argv(nil); !slices.Equal(got, []string{"goose", "acp"}) {
		t.Errorf("argv with no extra = %q", got)
	}
	// An absolute command is kept as written.
	ps, err = ParseACPProfiles([]byte("acp_agents:\n  - name: my-agent\n    command: /opt/agent/bin/agent\n"), dispatchNames)
	if err != nil || len(ps) != 1 || ps[0].Command != "/opt/agent/bin/agent" || len(ps[0].Args) != 0 {
		t.Errorf("absolute command = %+v, %v", ps, err)
	}
	// The embedded defaults are the three docs/agents.md already names.
	var names []string
	for _, b := range BuiltinACPProfiles() {
		names = append(names, b.Name+"="+strings.Join(b.Argv(nil), " "))
		if b.Source != ACPBuiltIn {
			t.Errorf("%s source = %q", b.Name, b.Source)
		}
	}
	want := []string{"kiro-acp=kiro-cli acp", "agy-acp=agy acp", "grok-acp=grok agent stdio"}
	if !slices.Equal(names, want) {
		t.Errorf("built-in = %q, want %q", names, want)
	}
}

func TestACPProfileCannotShadowBuiltin(t *testing.T) {
	for _, name := range []string{"claude", "codex", "opencode", "cursor", "grok", "kiro", "antigravity", "acp", "agents", "pane", "tab", "workspace", "help"} {
		body := "acp_agents:\n  - name: ok-one\n    command: x\n  - name: " + name + "\n    command: x\n"
		ps, err := ParseACPProfiles([]byte(body), dispatchNames)
		if err == nil || len(ps) != 0 {
			t.Errorf("%s: shadowing accepted: %+v", name, ps)
			continue
		}
		if !strings.Contains(err.Error(), "line 4") || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: error does not name the line and name: %v", name, err)
		}
	}
	// Every built-in agent kind is refused even with no dispatch table.
	for _, a := range Agents() {
		if _, err := ParseACPProfiles([]byte("acp_agents:\n  - name: "+a.Kind+"\n    command: x\n"), func(string) bool { return false }); err == nil {
			t.Errorf("%s accepted with an empty dispatch table", a.Kind)
		}
	}
	// A file entry with an embedded name replaces it, and says so.
	file, err := ParseACPProfiles([]byte("acp_agents:\n  - name: kiro-acp\n    command: /opt/kiro/kiro-cli\n    args: [acp, --trust-none]\n  - name: goose\n    command: goose\n    args: [acp]\n"), dispatchNames)
	if err != nil {
		t.Fatal(err)
	}
	merged := MergeACPProfiles(BuiltinACPProfiles(), file)
	got := map[string]ACPProfile{}
	for _, p := range merged {
		if _, dup := got[p.Name]; dup {
			t.Errorf("%s listed twice", p.Name)
		}
		got[p.Name] = p
	}
	if k := got["kiro-acp"]; k.Source != ACPFileReplaces || k.Command != "/opt/kiro/kiro-cli" {
		t.Errorf("replaced default = %+v", k)
	}
	if g := got["goose"]; g.Source != ACPFile {
		t.Errorf("file entry = %+v", g)
	}
	if a := got["agy-acp"]; a.Source != ACPBuiltIn {
		t.Errorf("untouched default = %+v", a)
	}
	if len(merged) != 4 {
		t.Errorf("merged = %d profiles, want 4", len(merged))
	}
}

func TestACPProfileFileValidation(t *testing.T) {
	entry := func(fields string) string { return "acp_agents:\n  - name: good\n    command: good\n  - " + fields }
	args17 := "[" + strings.TrimSuffix(strings.Repeat("a, ", 17), ", ") + "]"
	bad := map[string]string{
		"upper name":          entry("name: Goose\n    command: goose\n"),
		"one-char name":       entry("name: g\n    command: goose\n"),
		"25-char name":        entry("name: " + strings.Repeat("a", 25) + "\n    command: goose\n"),
		"digit first":         entry("name: 9goose\n    command: goose\n"),
		"underscore":          entry("name: goo_se\n    command: goose\n"),
		"17 args":             entry("name: goose\n    command: goose\n    args: " + args17 + "\n"),
		"257-byte arg":        entry("name: goose\n    command: goose\n    args: [" + strings.Repeat("a", 257) + "]\n"),
		"NUL in arg":          entry("name: goose\n    command: goose\n    args: [\"a\\0b\"]\n"),
		"newline in arg":      entry("name: goose\n    command: goose\n    args: [\"a\\nb\"]\n"),
		"space in arg":        entry("name: goose\n    command: goose\n    args: [\"a b\"]\n"),
		"tab in arg":          entry("name: goose\n    command: goose\n    args: [\"a\\tb\"]\n"),
		"ESC in arg":          entry("name: goose\n    command: goose\n    args: [\"a\\eb\"]\n"),
		"space in command":    entry("name: goose\n    command: \"goose acp\"\n"),
		"shell command":       entry("name: goose\n    command: \"sh -c goose\"\n"),
		"relative with slash": entry("name: goose\n    command: bin/goose\n"),
		"dot command":         entry("name: goose\n    command: ./goose\n"),
		"empty command":       entry("name: goose\n    command: \"\"\n"),
		"no command":          entry("name: goose\n    args: [acp]\n"),
		"env key":             entry("name: goose\n    command: goose\n    env: {A: b}\n"),
		"url key":             entry("name: goose\n    command: goose\n    url: https://example.invalid\n"),
		"cwd key":             entry("name: goose\n    command: goose\n    cwd: /tmp\n"),
		"duplicate":           entry("name: good\n    command: other\n"),
		"201-byte hint":       entry("name: goose\n    command: goose\n    sign_in: " + strings.Repeat("h", 201) + "\n"),
		"control in hint":     entry("name: goose\n    command: goose\n    sign_in: \"a\\x1b[31mred\"\n"),
		"unknown top key":     "acp_agents:\n  - name: goose\n    command: goose\nagents_extra: 1\n",
		"not a list":          "acp_agents:\n  name: goose\n",
		"args not a list":     entry("name: goose\n    command: goose\n    args: acp\n"),
	}
	for what, body := range bad {
		ps, err := ParseACPProfiles([]byte(body), dispatchNames)
		if err == nil {
			t.Errorf("%s: accepted (%d profiles)", what, len(ps))
			continue
		}
		if len(ps) != 0 {
			t.Errorf("%s: refused but still loaded %d profiles", what, len(ps))
		}
		if !strings.Contains(err.Error(), "line ") {
			t.Errorf("%s: error names no line: %v", what, err)
		}
	}
	// An empty file and an empty list load nothing and are not an error.
	for _, body := range []string{"", "acp_agents: []\n"} {
		if ps, err := ParseACPProfiles([]byte(body), dispatchNames); err != nil || len(ps) != 0 {
			t.Errorf("%q = %+v, %v", body, ps, err)
		}
	}
	// 16 args of 256 bytes are the limits, not past them.
	args16 := "[" + strings.TrimSuffix(strings.Repeat(strings.Repeat("a", 256)+", ", 16), ", ") + "]"
	if ps, err := ParseACPProfiles([]byte("acp_agents:\n  - name: goose\n    command: goose\n    args: "+args16+"\n    sign_in: "+strings.Repeat("h", 200)+"\n"), dispatchNames); err != nil || len(ps) != 1 {
		t.Errorf("at the limits = %+v, %v", ps, err)
	}
}

func TestACPProfileLoad(t *testing.T) {
	dir := t.TempDir()
	if ps, err := LoadACPProfiles(dir, dispatchNames); err != nil || ps != nil {
		t.Errorf("no file = %+v, %v", ps, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ACPProfilesFile), []byte("acp_agents:\n  - name: goose\n    command: goose\n    args: [acp]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ps, err := LoadACPProfiles(dir, dispatchNames); err != nil || len(ps) != 1 || ps[0].Name != "goose" {
		t.Errorf("file = %+v, %v", ps, err)
	}
	// A link at the file is refused, as the trust check never trusts one.
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, ACPProfilesFile), filepath.Join(link, ACPProfilesFile)); err != nil {
		t.Fatal(err)
	}
	if ps, err := LoadACPProfiles(link, dispatchNames); err == nil || len(ps) != 0 {
		t.Errorf("link = %+v, %v", ps, err)
	}
}

func TestACPProfilesListedInRyshAgents(t *testing.T) {
	file, err := ParseACPProfiles([]byte("acp_agents:\n  - name: goose\n    command: goose\n    args: [acp]\n    sign_in: run goose configure first\n  - name: kiro-acp\n    command: /opt/kiro/kiro-cli\n    args: [acp]\n"), dispatchNames)
	if err != nil {
		t.Fatal(err)
	}
	ps := MergeACPProfiles(BuiltinACPProfiles(), file)
	// A hint that reaches the rows by another way than the parser is escaped.
	ps = append(ps, ACPProfile{Name: "odd", Command: "odd", SignIn: "a\x1b[2Jb\u202e", Source: ACPFile})
	look := func(c string) (string, error) {
		if c == "goose" || c == "agy" {
			return "/b/" + c, nil
		}
		return "", errors.New("not found")
	}
	rows := ACPProfileRows(ps, look, true)
	row := func(name string) string {
		for _, r := range rows {
			if strings.HasPrefix(r, name+" ") {
				return r
			}
		}
		t.Errorf("no row for %s in %q", name, rows)
		return ""
	}
	if r := row("goose"); !strings.Contains(r, string(ACPFile)) || !strings.Contains(r, "found") || strings.Contains(r, "not found") ||
		!strings.Contains(r, "run goose configure first") || !strings.Contains(r, "goose acp") {
		t.Errorf("goose row = %q", r)
	}
	if r := row("kiro-acp"); !strings.Contains(r, string(ACPFileReplaces)) || !strings.Contains(r, "not found") {
		t.Errorf("kiro-acp row = %q", r)
	}
	if r := row("agy-acp"); !strings.Contains(r, string(ACPBuiltIn)) || strings.Contains(r, "not found") {
		t.Errorf("agy-acp row = %q", r)
	}
	if r := row("grok-acp"); !strings.Contains(r, string(ACPBuiltIn)) || !strings.Contains(r, "not found") {
		t.Errorf("grok-acp row = %q", r)
	}
	if r := row("odd"); strings.ContainsAny(r, "\x1b\u202e") {
		t.Errorf("hint not escaped: %q", r)
	}
	for _, r := range rows {
		if strings.Contains(r, "not trusted") {
			t.Errorf("trusted workspace row says not trusted: %q", r)
		}
	}
	// Untrusted: the file's rows say so; the embedded ones do not.
	for _, r := range ACPProfileRows(ps, look, false) {
		fromFile := strings.Contains(r, string(ACPFile))
		if fromFile != strings.Contains(r, "not trusted") {
			t.Errorf("untrusted row = %q", r)
		}
	}
}

// security-lead row 16126: the command is a program name or an absolute path,
// never shell text and never an option, whatever the quoting does.
func TestACPProfileCommandRefusesShellText(t *testing.T) {
	for _, c := range []string{"-x", "--help", "go;id", "go&&id", "go|id", "$(id)", "`id`", "$HOME/bin/a", "go*", "go?", "[a]",
		"a'b", "\"a\"", "a\\\\b", "~/bin/a", "~a", "a>b", "a<b", "a(b)", "a{b}", "a#b", "a!b", "/opt/a;b", "/opt/$x", "/-x", "a=b",
		".", "..", "/opt/../bin/x", "/opt/./x", "/opt//x", "/"} {
		body := "acp_agents:\n  - name: goose\n    command: '" + strings.ReplaceAll(c, "'", "''") + "'\n"
		if ps, err := ParseACPProfiles([]byte(body), dispatchNames); err == nil || len(ps) != 0 {
			t.Errorf("command %q accepted: %+v", c, ps)
		} else if !strings.Contains(err.Error(), "line 3") {
			t.Errorf("command %q: error names no line 3: %v", c, err)
		}
	}
	for _, c := range []string{"goose", "kiro-cli", "my_agent.v2", "/opt/agent/bin/agent", "/usr/local/bin/grok", "agent+x", "a@1"} {
		if ps, err := ParseACPProfiles([]byte("acp_agents:\n  - name: goose\n    command: "+c+"\n"), dispatchNames); err != nil || len(ps) != 1 || ps[0].Command != c {
			t.Errorf("command %q refused: %+v %v", c, ps, err)
		}
	}
}
