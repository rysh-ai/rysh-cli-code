// SPDX-License-Identifier: Apache-2.0

package importer

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// CursorBegin and CursorEnd mark the AGENTS.md section `rysh import cursor`
// owns. Text outside them is the user's and is kept byte for byte.
const (
	CursorBegin = "<!-- rysh import cursor: begin -->"
	CursorEnd   = "<!-- rysh import cursor: end -->"
)

// CursorInput is what `rysh import cursor` read from the project: the rule
// files (.cursor/rules/*.mdc, then .cursorrules), .cursor/mcp.json and the
// current AGENTS.md and .rysh/mcp.json (nil when absent).
type CursorInput struct {
	Rules       []NamedFile
	MCP         []byte
	MCPLabel    string
	MCPExisting []byte
	AgentsMD    []byte
}

// RuleItem is one Cursor rule written to AGENTS.md: where it came from and
// when Cursor applied it.
type RuleItem struct {
	Source  string `json:"source"`
	Applies string `json:"applies"`
}

// ruleSecretLine is a NAME=value or NAME: value line whose NAME is a
// credential word. The value is never kept: the line becomes NAME=${NAME}.
var ruleSecretLine = regexp.MustCompile(`^(\s*(?:export\s+)?)([A-Za-z_][A-Za-z0-9_]*)(\s*[:=]\s*)(\S.*)$`)

// ParseCursor builds a plan that writes Cursor's rules into a marked section
// of AGENTS.md and adds the servers of .cursor/mcp.json to .rysh/mcp.json
// (the mcp import's rules: added entries only, values never read).
func ParseCursor(in CursorInput) (*Plan, error) {
	if len(in.Rules) == 0 && len(in.MCP) == 0 {
		return nil, errors.New("no Cursor setup found: looked for .cursor/rules/*.mdc, .cursorrules and .cursor/mcp.json")
	}
	p := &Plan{Source: "cursor"}
	if len(in.MCP) > 0 {
		label := in.MCPLabel
		if label == "" {
			label = ".cursor/mcp.json"
		}
		mp, err := ParseMCP(in.MCP, in.MCPExisting, label)
		if err != nil {
			return nil, err
		}
		p.Inputs = append(p.Inputs, mp.Inputs...)
		p.MCP, p.mcpExisting, p.Secrets = mp.MCP, mp.mcpExisting, mp.Secrets
		for _, n := range mp.Notes {
			p.note("%s", n)
		}
	}
	if len(in.Rules) == 0 {
		return p, nil
	}
	var sec strings.Builder
	sec.WriteString(CursorBegin + "\n")
	sec.WriteString("## Rules imported from Cursor\n\n")
	sec.WriteString("Written by `rysh import cursor`; a re-import replaces this section, `rysh import --undo` removes it.\n")
	for _, f := range in.Rules {
		p.Inputs = append(p.Inputs, f.Label)
		front, body := splitFrontMatter(string(f.Data))
		applies := ruleApplies(front, f.Label)
		p.Rules = append(p.Rules, RuleItem{Source: f.Label, Applies: applies})
		fmt.Fprintf(&sec, "\n### %s\n\n", f.Label)
		if d := front["description"]; d != "" {
			fmt.Fprintf(&sec, "%s. ", p.ruleTokens(d, f.Label))
		}
		fmt.Fprintf(&sec, "Applies: %s.\n\n", applies)
		sec.WriteString(strings.TrimRight(p.ruleBody(body, f.Label), "\n") + "\n")
	}
	sec.WriteString(CursorEnd + "\n")
	p.extra = append(p.extra, Change{Path: AgentsFile, Data: withSection(in.AgentsMD, sec.String())})
	return p, nil
}

// ruleBody keeps a rule's text and replaces each credential value with its
// name, listing the name as a secret.
func (p *Plan) ruleBody(body, label string) string {
	secret := func(name string) {
		p.Secrets = append(p.Secrets, Secret{Name: name, Where: "cursor rule " + label,
			How: "not copied; the rule now names it as ${" + name + "}"})
	}
	lines := strings.Split(p.ruleTokens(body, label), "\n")
	for i, l := range lines {
		// NAME: value or NAME=value as the whole line.
		if m := ruleSecretLine.FindStringSubmatch(l); m != nil && credentialWord.MatchString(m[2]) {
			lines[i] = m[1] + m[2] + "=${" + m[2] + "}"
			secret(m[2])
			continue
		}
		// NAME=value as a word anywhere in the line.
		words := strings.Fields(l)
		hit := false
		for j, w := range words {
			name, _, ok := strings.Cut(w, "=")
			if ok && ruleName.MatchString(name) && credentialWord.MatchString(name) {
				words[j] = name + "=${" + name + "}"
				secret(name)
				hit = true
			}
		}
		if hit {
			lines[i] = strings.Join(words, " ")
		}
	}
	return strings.Join(lines, "\n")
}

// ruleToken and ruleKeyBlock are credential shapes in a rule's prose, with no
// NAME in front (security-lead 15487 LOW-1). The prefixes are the ones
// internal/memory/scrub.go refuses; a private key block goes whole.
var (
	ruleToken    = regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|xox[abprs]-[A-Za-z0-9-]{10,}|(AKIA|ASIA)[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|ya29\.[0-9A-Za-z_-]{20,}|sk-[A-Za-z0-9_-]{20,})|(?i)\bbearer\s+[A-Za-z0-9._~+/=-]{12,}`)
	ruleKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY[A-Z ]*-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY[A-Z ]*-----|\z)`)
)

// ruleTokens replaces each credential shape in a rule's text and notes how
// many were dropped; the values are never listed.
func (p *Plan) ruleTokens(body, label string) string {
	n := 0
	body = ruleKeyBlock.ReplaceAllStringFunc(body, func(string) string { n++; return "[private key not copied]" })
	body = ruleToken.ReplaceAllStringFunc(body, func(string) string { n++; return "[credential-shaped value not copied]" })
	if n > 0 {
		p.note("cursor rule %s: %d credential-shaped value(s) not copied into %s; keep them in a secret store", label, n, AgentsFile)
	}
	return body
}

// ruleName is an environment-variable-like name.
var ruleName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// splitFrontMatter returns the `key: value` lines of a leading --- block and
// the text after it. Only flat keys are read; nothing in it is executed.
func splitFrontMatter(s string) (map[string]string, string) {
	front := map[string]string{}
	if !strings.HasPrefix(s, "---\n") {
		return front, s
	}
	end := strings.Index(s[4:], "\n---")
	if end < 0 {
		return front, s
	}
	for _, l := range strings.Split(s[4:4+end], "\n") {
		k, v, ok := strings.Cut(l, ":")
		if ok {
			front[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	rest := s[4+end+4:]
	return front, strings.TrimPrefix(rest, "\n")
}

// ruleApplies says when Cursor used a rule: always, for some files, or when
// the agent asks for it (a description and no globs).
func ruleApplies(front map[string]string, label string) string {
	switch {
	case !strings.HasSuffix(label, ".mdc"), front["alwaysApply"] == "true":
		return "always"
	case front["globs"] != "":
		return "files matching `" + front["globs"] + "`"
	default:
		return "when relevant (Cursor applied it on request)"
	}
}

// withSection puts sec into agents: in place of an earlier section, or
// appended after the file's own text.
func withSection(agents []byte, sec string) []byte {
	if len(agents) == 0 {
		return []byte(sec)
	}
	b := bytes.Index(agents, []byte(CursorBegin))
	e := bytes.Index(agents, []byte(CursorEnd))
	if b >= 0 && e > b {
		e += len(CursorEnd)
		if e < len(agents) && agents[e] == '\n' {
			e++
		}
		out := append([]byte{}, agents[:b]...)
		out = append(out, sec...)
		return append(out, agents[e:]...)
	}
	out := append([]byte{}, agents...)
	if !bytes.HasSuffix(out, []byte("\n")) {
		out = append(out, '\n')
	}
	out = append(out, '\n')
	return append(out, sec...)
}
