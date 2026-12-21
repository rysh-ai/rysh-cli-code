// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// handleLimit implements ##limit (0.2.19 W3, W-G4):
//
//	##limit [list]                         panes stopped at a usage limit, and when it resets
//	##limit resume on|off <pane> [--text T] resume that pane after the reset (once per limit)
func (w *WorkspaceActor) handleLimit(out *strings.Builder, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub = strings.ToLower(args[0])
	}
	switch sub {
	case "list":
		return w.limitList(out)
	case "resume":
		return w.limitResume(out, args[1:])
	case "rotate":
		return w.limitRotate(out, args[1:])
	case "back":
		return w.limitBack(out, args[1:])
	}
	err := fmt.Errorf("##limit: unknown subcommand %q (have: list, resume on|off <pane>, rotate <pane> <agents>|off, back <pane>)", args[0])
	fmt.Fprintf(out, "\n[rysh] %v\n", err)
	return err
}

func (w *WorkspaceActor) limitList(out *strings.Builder) error {
	var lines []string
	now := time.Now()
	for _, tab := range w.tabs {
		recs, ok := w.paneRecordsInTab(tab)
		if !ok {
			continue
		}
		for _, r := range recs {
			vendor := r.Meta[domain.PaneMetaUsageLimit]
			if vendor == "" {
				continue
			}
			name := r.GivenName
			if name == "" {
				name = r.Title
			}
			reset := "reset time unknown (never resumed)"
			if ms, err := strconv.ParseInt(r.Meta[domain.PaneMetaUsageLimitReset], 10, 64); err == nil {
				at := time.UnixMilli(ms)
				reset = "resets " + at.Local().Format("Mon 15:04")
				if d := at.Sub(now); d > 0 {
					reset += " (in " + d.Round(time.Minute).String() + ")"
				} else {
					reset += " (passed)"
				}
			}
			resume := "resume off"
			if r.Meta[domain.PaneMetaUsageLimitResume] == "on" {
				resume = "resume on"
			}
			lines = append(lines, fmt.Sprintf("  %s  %-12s %-6s %s, %s%s", shortID(r.ID), name, vendor, reset, resume, limitRotateNote(r.Meta)))
		}
	}
	if len(lines) == 0 {
		fmt.Fprintf(out, "\n[rysh] ##limit: no pane is at a usage limit\n")
		return nil
	}
	fmt.Fprintf(out, "\n[rysh] ##limit: %d pane(s) at a usage limit\n", len(lines))
	for _, l := range lines {
		fmt.Fprintln(out, l)
	}
	fmt.Fprintf(out, "  ##limit resume on <pane>  continue it after the reset\n")
	fmt.Fprintf(out, "  ##limit rotate <pane> codex  continue it on another agent you use (design 135)\n")
	return nil
}

func (w *WorkspaceActor) limitResume(out *strings.Builder, args []string) error {
	fail := func(err error) error {
		fmt.Fprintf(out, "\n[rysh] %v\n", err)
		return err
	}
	var text string
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--text" {
			if i+1 >= len(args) {
				return fail(errors.New("##limit resume: --text needs a value"))
			}
			text = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	if text != "" && !validResumeText(text) {
		return fail(fmt.Errorf("##limit resume: --text must be one printable line of at most %d characters, not starting with ! or /", resumeTextMax))
	}
	if len(rest) != 2 || (rest[0] != "on" && rest[0] != "off") {
		return fail(errors.New("usage: ##limit resume on|off <pane> [--text <text>]"))
	}
	id := w.resolvePaneID(rest[1])
	if id == "" {
		return fail(fmt.Errorf("##limit resume: pane not found: %s", rest[1]))
	}
	value := ""
	if rest[0] == "on" {
		value = "on"
	}
	// Reserved keys (PM-3d): only this command writes them, granted.
	_ = sendPaneMetaAsDaemon(w.pub, id, domain.PaneMetaUsageLimitResume, value)
	if text != "" || value == "" {
		_ = sendPaneMetaAsDaemon(w.pub, id, domain.PaneMetaUsageLimitResumeText, text)
	}
	fmt.Fprintf(out, "\n[rysh] ##limit: resume %s for pane %s\n", rest[0], shortID(id))
	return nil
}
