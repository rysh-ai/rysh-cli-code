// SPDX-License-Identifier: Apache-2.0

// ACP-ANY (design 136): an ACP profile names an agent that speaks ACP, so
// ##<name> runs it as ##acp <command> <args…> does. Profiles come from the
// embedded defaults below and from the workspace file .rysh/agents.yaml:
//
//	acp_agents:
//	  - name: goose          # ##goose
//	    command: goose       # a program on PATH or an absolute path
//	    args: [acp]          # at most 16, each one word
//	    sign_in: run goose configure first   # text only
//
// The file names a program to run, so it is a workspace trust file
// (internal/config/workspace_trust.go) and every value is checked here: one bad
// entry refuses the whole file. A command is never shell text and never an
// option; an arg is one word with no control character. There is no env, cwd,
// URL or key field: a profile agent gets nothing a typed ##acp would not.
package agentcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// ACPSource is where a profile came from, as rysh agents shows it.
type ACPSource string

const (
	ACPBuiltIn      ACPSource = "built-in profile"
	ACPFile         ACPSource = "workspace file"
	ACPFileReplaces ACPSource = "workspace file, replaces built-in profile"
)

// ACPProfile is one ACP agent rysh can start as ##<Name>.
type ACPProfile struct {
	Name    string
	Command string
	Args    []string
	SignIn  string
	Source  ACPSource
}

// FromFile reports whether the workspace file gave this profile.
func (p ACPProfile) FromFile() bool { return p.Source != ACPBuiltIn }

// ACPProfilesFile is the workspace file, in the workspace's .rysh directory.
const ACPProfilesFile = "agents.yaml"

const (
	acpMaxArgs    = 16
	acpMaxArg     = 256
	acpMaxSignIn  = 200
	acpMaxCommand = 1024
	acpMaxFile    = 64 << 10
)

var (
	acpNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{1,23}$`)
	// One program name or path element: no shell text, never an option.
	acpWordRe = regexp.MustCompile(`^[A-Za-z0-9_.+@][A-Za-z0-9_.+@-]*$`)
)

// BuiltinACPProfiles are the embedded defaults: the agents whose ACP start
// command docs/agents.md already states.
func BuiltinACPProfiles() []ACPProfile {
	return []ACPProfile{
		{Name: "kiro-acp", Command: "kiro-cli", Args: []string{"acp"}, Source: ACPBuiltIn},
		{Name: "agy-acp", Command: "agy", Args: []string{"acp"}, Source: ACPBuiltIn},
		{Name: "grok-acp", Command: "grok", Args: []string{"agent", "stdio"}, Source: ACPBuiltIn},
	}
}

// acpReservedName: a profile never takes a built-in agent kind or acp, and
// never a name reserved reports (the live ## table).
func acpReservedName(name string, reserved func(string) bool) bool {
	if name == "acp" || (reserved != nil && reserved(name)) {
		return true
	}
	for _, a := range Agents() {
		if a.Kind == name {
			return true
		}
	}
	return false
}

// ParseACPProfiles reads .rysh/agents.yaml. Any unknown key, duplicate or bad
// value refuses the whole file, naming the line; an empty file is no profiles.
func ParseACPProfiles(data []byte, reserved func(string) bool) ([]ACPProfile, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	top := doc.Content[0]
	if top.Kind == yaml.ScalarNode && top.Tag == "!!null" {
		return nil, nil
	}
	if top.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: the file must be a map with acp_agents", top.Line)
	}
	var list *yaml.Node
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i], top.Content[i+1]
		if k.Value != "acp_agents" {
			return nil, fmt.Errorf("line %d: unknown key %q (only acp_agents)", k.Line, acpShown(k.Value))
		}
		if list != nil {
			return nil, fmt.Errorf("line %d: acp_agents twice", k.Line)
		}
		list = v
	}
	if list == nil || (list.Kind == yaml.ScalarNode && list.Tag == "!!null") {
		return nil, nil
	}
	if list.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d: acp_agents must be a list", list.Line)
	}
	var out []ACPProfile
	seen := map[string]int{}
	for _, e := range list.Content {
		p, err := parseACPEntry(e, reserved)
		if err != nil {
			return nil, err
		}
		if first, dup := seen[p.Name]; dup {
			return nil, fmt.Errorf("line %d: name %q is already used on line %d", e.Line, p.Name, first)
		}
		seen[p.Name] = e.Line
		out = append(out, p)
	}
	return out, nil
}

func parseACPEntry(e *yaml.Node, reserved func(string) bool) (ACPProfile, error) {
	p := ACPProfile{Source: ACPFile}
	if e.Kind != yaml.MappingNode {
		return p, fmt.Errorf("line %d: each entry is a map with name and command", e.Line)
	}
	keys := map[string]bool{}
	var nameLine, cmdLine int
	for i := 0; i+1 < len(e.Content); i += 2 {
		k, v := e.Content[i], e.Content[i+1]
		if keys[k.Value] {
			return p, fmt.Errorf("line %d: %s twice", k.Line, acpShown(k.Value))
		}
		keys[k.Value] = true
		scalar := func() (string, error) {
			if v.Kind != yaml.ScalarNode {
				return "", fmt.Errorf("line %d: %s must be a single value", v.Line, k.Value)
			}
			return v.Value, nil
		}
		var err error
		switch k.Value {
		case "name":
			nameLine = k.Line
			p.Name, err = scalar()
		case "command":
			cmdLine = k.Line
			p.Command, err = scalar()
		case "sign_in":
			if p.SignIn, err = scalar(); err == nil {
				err = acpCheckSignIn(p.SignIn, v.Line)
			}
		case "args":
			if v.Kind != yaml.SequenceNode {
				return p, fmt.Errorf("line %d: args must be a list", v.Line)
			}
			if len(v.Content) > acpMaxArgs {
				return p, fmt.Errorf("line %d: at most %d args", v.Line, acpMaxArgs)
			}
			for _, a := range v.Content {
				if a.Kind != yaml.ScalarNode {
					return p, fmt.Errorf("line %d: each arg is a single value", a.Line)
				}
				if err := acpCheckArg(a.Value); err != nil {
					return p, fmt.Errorf("line %d: arg: %v", a.Line, err)
				}
				p.Args = append(p.Args, a.Value)
			}
		default:
			return p, fmt.Errorf("line %d: unknown key %q (name, command, args, sign_in only)", k.Line, acpShown(k.Value))
		}
		if err != nil {
			return p, err
		}
	}
	switch {
	case nameLine == 0:
		return p, fmt.Errorf("line %d: an entry has no name", e.Line)
	case !acpNameRe.MatchString(p.Name):
		return p, fmt.Errorf("line %d: name %q: lower-case letters, digits and -, 2 to 24, a letter first", nameLine, acpShown(p.Name))
	case acpReservedName(p.Name, reserved):
		return p, fmt.Errorf("line %d: name %q is a built-in ## command or agent kind", nameLine, p.Name)
	case cmdLine == 0:
		return p, fmt.Errorf("line %d: %s has no command", e.Line, p.Name)
	}
	if err := acpCheckCommand(p.Command); err != nil {
		return p, fmt.Errorf("line %d: command: %v", cmdLine, err)
	}
	return p, nil
}

// acpCheckCommand: a program name looked up on PATH, or an absolute path whose
// every element is a plain word. Never shell text, an option, ~ or relative.
func acpCheckCommand(c string) error {
	if c == "" || len(c) > acpMaxCommand {
		return errors.New("must be a program name or an absolute path")
	}
	if !strings.HasPrefix(c, "/") {
		if !acpWordRe.MatchString(c) || c == "." || c == ".." {
			return errors.New("a program name is letters, digits and . _ + @ -, not starting with -; anything else must be an absolute path")
		}
		return nil
	}
	for _, el := range strings.Split(c[1:], "/") {
		if !acpWordRe.MatchString(el) || el == "." || el == ".." {
			return errors.New("an absolute path of plain names (letters, digits and . _ + @ -, none starting with -)")
		}
	}
	return nil
}

func acpCheckArg(a string) error {
	switch {
	case a == "":
		return errors.New("empty")
	case len(a) > acpMaxArg:
		return fmt.Errorf("longer than %d bytes", acpMaxArg)
	case !utf8.ValidString(a):
		return errors.New("not UTF-8")
	}
	for _, r := range a {
		if unicode.IsSpace(r) || unicode.IsControl(r) || !unicode.IsPrint(r) {
			return errors.New("one word: no space or control character")
		}
	}
	return nil
}

func acpCheckSignIn(s string, line int) error {
	if len(s) > acpMaxSignIn {
		return fmt.Errorf("line %d: sign_in is longer than %d bytes", line, acpMaxSignIn)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("line %d: sign_in is not UTF-8", line)
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return fmt.Errorf("line %d: sign_in is printable text only", line)
		}
	}
	return nil
}

// acpShown is file text in an error or a row: at most 40 bytes.
func acpShown(s string) string { return acpClip(s, 40) }

// acpClip is at most n bytes of s, valid UTF-8, every non-printing character
// as '?'.
func acpClip(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}

// MergeACPProfiles lays the file's profiles over the embedded ones: a file
// entry with an embedded name replaces it, in its place, and says so.
func MergeACPProfiles(builtin, file []ACPProfile) []ACPProfile {
	out := slices.Clone(builtin)
	for _, f := range file {
		i := slices.IndexFunc(out, func(p ACPProfile) bool { return p.Name == f.Name })
		if i < 0 {
			f.Source = ACPFile
			out = append(out, f)
			continue
		}
		f.Source = ACPFileReplaces
		out[i] = f
	}
	return out
}

// LoadACPProfiles reads <ryshDir>/agents.yaml: no file is no profiles; a link
// or anything but a regular file is refused, as workspace trust refuses it.
func LoadACPProfiles(ryshDir string, reserved func(string) bool) ([]ACPProfile, error) {
	data, err := readACPFile(ryshDir)
	if data == nil || err != nil {
		return nil, err
	}
	ps, err := ParseACPProfiles(data, reserved)
	if err != nil {
		return nil, fmt.Errorf("%s: %v; no profile from it was loaded", filepath.Join(".rysh", ACPProfilesFile), err)
	}
	return ps, nil
}

// ACPFileNames are the names the workspace file gives, read without the
// checks, so ##<name> from a refused file says why instead of "unknown
// command". Nothing here is run.
func ACPFileNames(ryshDir string) []string {
	data, err := readACPFile(ryshDir)
	if data == nil || err != nil {
		return nil
	}
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil
	}
	var names []string
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != "acp_agents" || top.Content[i+1].Kind != yaml.SequenceNode {
			continue
		}
		for _, e := range top.Content[i+1].Content {
			for j := 0; e.Kind == yaml.MappingNode && j+1 < len(e.Content); j += 2 {
				if e.Content[j].Value == "name" && e.Content[j+1].Kind == yaml.ScalarNode {
					names = append(names, e.Content[j+1].Value)
				}
			}
		}
	}
	return names
}

// readACPFile is the file's bytes, nil when there is none.
func readACPFile(ryshDir string) ([]byte, error) {
	if strings.TrimSpace(ryshDir) == "" {
		return nil, nil
	}
	path := filepath.Join(ryshDir, ACPProfilesFile)
	shown := filepath.Join(".rysh", ACPProfilesFile)
	li, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %v", shown, err)
	}
	if li.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%s is a link, which is never trusted", shown)
	}
	if !li.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", shown)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", shown, err)
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !os.SameFile(li, fi) {
		return nil, fmt.Errorf("%s changed while it was read", shown)
	}
	data, err := io.ReadAll(io.LimitReader(f, acpMaxFile+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", shown, err)
	}
	if len(data) > acpMaxFile {
		return nil, fmt.Errorf("%s is larger than %d bytes", shown, acpMaxFile)
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
}

// Argv is the agent's command line with the user's extra args.
func (p ACPProfile) Argv(extra []string) []string {
	out := append([]string{p.Command}, p.Args...)
	return append(out, extra...)
}

// ACPProfileRows are the rysh agents rows for the profiles: name, source,
// whether the command is found, the command line, the sign-in hint (the only
// text from the file, shown escaped), and "not trusted" for a file profile in
// an untrusted workspace.
func ACPProfileRows(ps []ACPProfile, lookPath func(string) (string, error), fileTrusted bool) []string {
	rows := make([]string, 0, len(ps))
	for _, p := range ps {
		found := "command found"
		if _, err := lookPath(p.Command); err != nil {
			found = "command not found"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%-12s %-17s %s: %s", p.Name, found, p.Source, acpShown(strings.Join(p.Argv(nil), " ")))
		if p.FromFile() && !fileTrusted {
			b.WriteString(" (not trusted: ##workspace trust)")
		}
		if p.SignIn != "" {
			fmt.Fprintf(&b, "\n             sign in: %s", acpClip(p.SignIn, acpMaxSignIn))
		}
		rows = append(rows, b.String())
	}
	return rows
}
