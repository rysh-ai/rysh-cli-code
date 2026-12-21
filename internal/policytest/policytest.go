// SPDX-License-Identifier: Apache-2.0

// Package policytest dry-runs a candidate policy against what the agents
// actually ran (POLICY-TEST, sprint 0.2.30): before a policy is switched on,
// replay last week's commands through it and the policy in force, and show
// every call whose verdict would change.
//
// The record replayed is claude's own transcripts: they are the only record
// on disk with a timestamp and the full command for each call (rysh keeps no
// per-call log of its own). Only shell commands are replayed, through the
// same verdict the shell hooks enforce (bash.deny, approval.always_gate);
// other tool calls are counted as not replayed.
package policytest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// Call is one tool call an agent made.
type Call struct {
	At      time.Time
	Agent   string
	Tool    string
	Command string // the shell command; empty for a call that is not one
	Cwd     string
}

// Verdict is what a policy says about one call.
type Verdict int

const (
	Allow Verdict = iota
	Ask
	Deny
)

func (v Verdict) String() string {
	switch v {
	case Ask:
		return "ask"
	case Deny:
		return "deny"
	}
	return "allow"
}

// Row is a call whose verdict differs between the two policies.
type Row struct {
	Call
	Now, Then Verdict // Now: the policy in force; Then: the candidate
	Rule      string  // the rule that decides under the candidate, else under the policy in force
}

// Report is a replay's result.
type Report struct {
	Calls       int // shell calls replayed
	NotReplayed int // other tool calls
	Same        int
	Tighter     []Row // the candidate asks or denies more
	Looser      []Row // the candidate asks or denies less
}

// claudeShellTools are claude's tools whose input carries a shell command.
var claudeShellTools = map[string]bool{"Bash": true}

// transcriptLineMax bounds one transcript entry (a pasted image can be large).
const transcriptLineMax = 64 << 20

type claudeEntry struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Cwd       string    `json:"cwd"`
	Message   struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeBlock struct {
	Type  string `json:"type"`
	Name  string `json:"name"`
	Input struct {
		Command string `json:"command"`
	} `json:"input"`
}

// ReadClaude returns the tool calls in the claude transcripts under
// projectsDir made at or after since in workspace (cwd equal to it or under
// it), oldest first.
func ReadClaude(projectsDir, workspace string, since time.Time) ([]Call, error) {
	ws := filepath.Clean(workspace)
	var calls []Call
	err := filepath.WalkDir(projectsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == projectsDir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") || !d.Type().IsRegular() {
			return nil
		}
		// A file last written before the window holds nothing in it.
		if info, err := d.Info(); err != nil || info.ModTime().Before(since) {
			return nil
		}
		got, err := readClaudeFile(path, ws, since)
		calls = append(calls, got...)
		return err
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(calls, func(i, j int) bool { return calls[i].At.Before(calls[j].At) })
	return calls, nil
}

func readClaudeFile(path, ws string, since time.Time) ([]Call, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var calls []Call
	br := bufio.NewReaderSize(f, 1<<16)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > transcriptLineMax {
			return calls, fmt.Errorf("policytest: %s: an entry is too large", filepath.Base(path))
		}
		if l := bytes.TrimSpace(line); len(l) > 0 {
			calls = append(calls, claudeCalls(l, ws, since)...)
		}
		if rerr == io.EOF {
			return calls, nil
		}
		if rerr != nil {
			return calls, rerr
		}
	}
}

// claudeCalls are the tool calls of one transcript entry; anything that is
// not a readable assistant entry in the window and the workspace is none.
func claudeCalls(l []byte, ws string, since time.Time) []Call {
	var e claudeEntry
	if json.Unmarshal(l, &e) != nil || e.Type != "assistant" || e.Timestamp.Before(since) || !inside(e.Cwd, ws) {
		return nil
	}
	var blocks []claudeBlock
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		return nil
	}
	var calls []Call
	for _, b := range blocks {
		if b.Type != "tool_use" || b.Name == "" {
			continue
		}
		c := Call{At: e.Timestamp, Agent: "claude", Tool: b.Name, Cwd: e.Cwd}
		if claudeShellTools[b.Name] {
			c.Command = b.Input.Command
		}
		calls = append(calls, c)
	}
	return calls
}

func inside(cwd, ws string) bool {
	if cwd == "" {
		return false
	}
	cwd = filepath.Clean(cwd)
	return cwd == ws || strings.HasPrefix(cwd, ws+string(filepath.Separator))
}

// LoadCandidate reads a candidate policy file; a missing or unparseable file
// is an error, never an empty policy.
func LoadCandidate(path string) (*policy.Policy, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("policytest: name the candidate policy file")
	}
	p := policy.LoadOrg(path)
	if p == nil {
		return nil, errors.New("policytest: name the candidate policy file")
	}
	if p.Err != nil {
		return nil, fmt.Errorf("policytest: candidate: %w", p.Err)
	}
	return p, nil
}

// verdict is what p says about a shell command: the shell hooks' verdict.
func verdict(p *policy.Policy, cmd string) (Verdict, string) {
	switch v, rule := p.ShellRules().Verdict(cmd); v {
	case policy.ShellDeny:
		return Deny, rule
	case policy.ShellAsk:
		return Ask, rule
	}
	return Allow, ""
}

// Replay runs every call through the policy in force and the candidate.
func Replay(current, candidate *policy.Policy, calls []Call) Report {
	var r Report
	for _, c := range calls {
		if c.Command == "" {
			r.NotReplayed++
			continue
		}
		r.Calls++
		now, nowRule := verdict(current, c.Command)
		then, thenRule := verdict(candidate, c.Command)
		rule := thenRule
		if rule == "" {
			rule = nowRule
		}
		row := Row{Call: c, Now: now, Then: then, Rule: rule}
		switch {
		case then > now:
			r.Tighter = append(r.Tighter, row)
		case then < now:
			r.Looser = append(r.Looser, row)
		default:
			r.Same++
		}
	}
	return r
}

// commandShown caps one command in the report.
const commandShown = 160

// Format writes r for a person: the counts, then at most max rows of each
// change, every command passed through redact first.
func (r Report) Format(w io.Writer, redact func(string) string, max int) {
	fmt.Fprintf(w, "replayed %d shell call(s) (%d other tool call(s) not replayed): %d unchanged, %d would be stricter, %d would be looser\n",
		r.Calls, r.NotReplayed, r.Same, len(r.Tighter), len(r.Looser))
	section := func(title string, rows []Row) {
		if len(rows) == 0 {
			return
		}
		fmt.Fprintf(w, "%s:\n", title)
		for i, row := range rows {
			if i == max {
				fmt.Fprintf(w, "  ... and %d more\n", len(rows)-max)
				break
			}
			cmd := strings.Join(strings.Fields(redact(row.Command)), " ")
			if rs := []rune(cmd); len(rs) > commandShown {
				cmd = string(rs[:commandShown]) + "…"
			}
			fmt.Fprintf(w, "  %s  %s -> %s  %s  %s: %s\n", row.At.UTC().Format("2006-01-02 15:04"), row.Now, row.Then, row.Rule, row.Agent, cmd)
		}
	}
	section("stricter under the candidate", r.Tighter)
	section("looser under the candidate", r.Looser)
}

// Options are one dry run's inputs.
type Options struct {
	Current       *policy.Policy // the effective policy in force
	Org           *policy.Policy // the org policy in force, merged over the candidate; nil: none
	CandidatePath string
	ProjectsDir   string // claude's projects dir
	Workspace     string
	Since         time.Time
	Redact        func(string) string
	Max           int
}

// Run is the dry run ##policy test prints. Nothing is switched on: the
// candidate is only read.
func Run(w io.Writer, o Options) error {
	cand, err := LoadCandidate(o.CandidatePath)
	if err != nil {
		return err
	}
	if o.Redact == nil {
		return errors.New("policytest: no redaction for the report")
	}
	cand = policy.Merge(o.Org, cand)
	calls, err := ReadClaude(o.ProjectsDir, o.Workspace, o.Since)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "dry run of %s against claude's calls in %s since %s (nothing is switched on)\n",
		filepath.Base(o.CandidatePath), o.Workspace, o.Since.UTC().Format("2006-01-02 15:04 UTC"))
	Replay(o.Current, cand, calls).Format(w, o.Redact, o.Max)
	return nil
}
