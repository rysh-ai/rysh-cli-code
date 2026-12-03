// SPDX-License-Identifier: Apache-2.0

package usagehist

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
)

// DefaultOptions says where this machine's harness records live: Claude
// Code's under $CLAUDE_CONFIG_DIR (else ~/.claude), Codex's under $CODEX_HOME
// (else ~/.codex), Pi's under $PI_CODING_AGENT_SESSION_DIR (else
// $PI_CODING_AGENT_DIR/sessions, else ~/.pi/agent/sessions), Grok's under
// $GROK_HOME/sessions (else ~/.grok/sessions) and Muse Code's under
// ${XDG_DATA_HOME:-~/.local/share}/muse/sessions.
func DefaultOptions() Options {
	home, _ := os.UserHomeDir()
	claude := os.Getenv("CLAUDE_CONFIG_DIR")
	if claude == "" && home != "" {
		claude = filepath.Join(home, ".claude")
	}
	codex := os.Getenv("CODEX_HOME")
	if codex == "" && home != "" {
		codex = filepath.Join(home, ".codex")
	}
	var o Options
	if claude != "" {
		o.ClaudeDir = filepath.Join(claude, "projects")
	}
	if codex != "" {
		o.CodexDir = filepath.Join(codex, "sessions")
	}
	o.OpenCodeDB = openCodeDB(home)
	o.PiDir = envDir(home, "PI_CODING_AGENT_SESSION_DIR", "", "")
	if o.PiDir == "" {
		o.PiDir = envDir(home, "PI_CODING_AGENT_DIR", ".pi/agent", "sessions")
	}
	o.GrokDir = envDir(home, "GROK_HOME", ".grok", "sessions")
	o.MuseDir = envDir(home, "XDG_DATA_HOME", ".local/share", "muse/sessions")
	return o
}

// envDir is $name (a leading ~/ is the home directory), else home/fallback,
// then sub under it; "" when neither is there.
func envDir(home, name, fallback, sub string) string {
	dir := os.Getenv(name)
	switch {
	case strings.HasPrefix(dir, "~/") && home != "":
		dir = filepath.Join(home, dir[2:])
	case dir == "" && fallback != "" && home != "":
		dir = filepath.Join(home, filepath.FromSlash(fallback))
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, filepath.FromSlash(sub))
}

// WriteTable renders a scan grouped by "model", "workspace" or "day", with
// the labels every surface carries (UH-3): the numbers are reported by this
// machine, and the cost is the list-price equivalent.
func WriteTable(w io.Writer, scan Scan, by string) error {
	rows, err := Group(scan.Rows, by)
	if err != nil {
		return err
	}
	window := scan.From + " to " + scan.To + " (UTC)"
	if scan.Since != "" {
		window = "last 24 h since " + scan.Since
	}
	fmt.Fprintf(w, "usage history %s, by %s: reported by your machine's agent harnesses (%s)\n", window, by, harnessNames(scan.Harnesses))
	fmt.Fprintln(w, "cost is the list-price equivalent, not what was paid; ~ marks a model with no list price")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	head := map[string]string{"model": "HARNESS\tMODEL", "workspace": "WORKSPACE", "day": "DAY"}[by]
	fmt.Fprintf(tw, "%s\tIN\tOUT\tCACHE READ\tCACHE WRITE\tREPLIES\tLIST COST\n", head)
	var total Row
	total.CostKnown = true
	for _, r := range rows {
		var key string
		switch by {
		case "model":
			key = r.Harness + "\t" + r.Model
		case "workspace":
			key = filepath.Base(r.Workspace)
			if r.Workspace == "" {
				key = "(none)"
			}
		case "day":
			key = r.Day
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%s\n", key, r.In, r.Out, r.CacheRead, r.CacheWrite, r.Replies, usdCell(r))
		total.In += r.In
		total.Out += r.Out
		total.CacheRead += r.CacheRead
		total.CacheWrite += r.CacheWrite
		total.Replies += r.Replies
		total.CostMicroUSD += r.CostMicroUSD
		total.CostKnown = total.CostKnown && r.CostKnown
	}
	pad := map[string]string{"model": "TOTAL\t", "workspace": "TOTAL", "day": "TOTAL"}[by]
	fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%s\n", pad, total.In, total.Out, total.CacheRead, total.CacheWrite, total.Replies, usdCell(total))
	if err := tw.Flush(); err != nil {
		return err
	}
	ledger := false
	for _, r := range scan.Rows {
		ledger = ledger || r.Model == LedgerModel
	}
	if ledger {
		fmt.Fprintf(w, "model %s rows come from rysh's own usage ledger (its agents and the CLIs behind its proxy)\n", LedgerModel)
	}
	if len(scan.ProxySaw) > 0 {
		var saw Row
		saw.CostKnown = true
		for _, r := range scan.ProxySaw {
			saw.In += r.In
			saw.Out += r.Out
			saw.CacheRead += r.CacheRead
			saw.CacheWrite += r.CacheWrite
			saw.CostMicroUSD += r.CostMicroUSD
			saw.CostKnown = saw.CostKnown && r.CostKnown
		}
		fmt.Fprintf(w, "proxy saw %d tokens, %s on claude and codex panes: a cross-check, already counted above\n",
			saw.In+saw.Out+saw.CacheRead+saw.CacheWrite, usdCell(saw))
	}
	for _, n := range scan.NotRead {
		fmt.Fprintf(w, "%s: not read (%s)\n", harnessName(n.Harness), n.Reason)
	}
	fmt.Fprintln(w, "not in this view: Cursor (keeps no token record on this machine), Antigravity (binary records with no published format), Kiro (no published record format), fx (only estimated running totals); a pane of theirs behind rysh's proxy shows as (ledger) rows")
	if scan.Since != "" && ledger {
		fmt.Fprintln(w, "(ledger) rows are whole UTC days")
	}
	if scan.Unreadable > 0 || scan.LongLines > 0 || len(scan.SkippedFiles) > 0 {
		fmt.Fprintf(w, "not counted: %d unreadable line(s), %d over-long line(s), %d file(s) over the size cap\n",
			scan.Unreadable, scan.LongLines, len(scan.SkippedFiles))
	}
	return nil
}

var harnessTitles = map[string]string{HarnessClaude: "Claude Code", HarnessCodex: "Codex", HarnessOpenCode: "OpenCode",
	HarnessPi: "Pi", HarnessGrok: "Grok Build", HarnessMuse: "Muse Code"}

func harnessName(h string) string {
	if t, ok := harnessTitles[h]; ok {
		return t
	}
	return h
}

// harnessNames lists the harnesses read, for the header; a scan from before
// the list existed read Claude Code and Codex.
func harnessNames(hs []string) string {
	if len(hs) == 0 {
		return "Claude Code, Codex"
	}
	names := make([]string, 0, len(hs))
	for _, h := range hs {
		names = append(names, harnessName(h))
	}
	return strings.Join(names, ", ")
}

func usdCell(r Row) string {
	s := fmt.Sprintf("$%d.%02d", r.CostMicroUSD/1_000_000, r.CostMicroUSD%1_000_000/10_000)
	if !r.CostKnown {
		s = "~" + s
	}
	return s
}
