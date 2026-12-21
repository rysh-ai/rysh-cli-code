// SPDX-License-Identifier: Apache-2.0

package main

// `rysh hook emit` — the receiving end of the claude bridge (gap G8,
// internal/hooks/bridge.go). A bridged claude pane's --settings file runs it
// for PreToolUse, PostToolUse, Notification, Stop and UserPromptSubmit; it
// reads claude's hook input on stdin, runs the workspace's .rysh/hooks.yaml
// in this process (never in the daemon), and exits with claude's codes:
// 0 go on, 2 refuse the tool call.
//
//	rysh hook emit --rysh-dir <abs .rysh> [--pane-id <p>] [--session <n>] [--event <claude event>] [--plan-first]
//	rysh hook emit --gate-dir <abs gate dir> --event beforeShellExecution   (a governed Cursor pane, CURSOR-GOV)
//	rysh hook emit --gate-dir <abs gate dir> --event kiroPreToolUse         (a governed Kiro pane, KIRO-GOV)

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/hooks"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

const hookUsage = "usage: rysh hook emit --rysh-dir <absolute .rysh dir> | --gate-dir <absolute gate dir> [--pane-id <pane>] [--session <name>] [--event <claude, cursor or kiro event>] [--plan-first [--read-root <absolute dir>]]"

func parseHookEmitArgs(args []string) (hooks.EmitOptions, error) {
	var o hooks.EmitOptions
	if len(args) < 2 || args[1] != "emit" {
		return o, errors.New(progname.Rewrite(hookUsage))
	}
	rest := args[2:]
	rest, o.RyshDir = extractStringFlag(rest, "--rysh-dir")
	rest, o.GateDir = extractStringFlag(rest, "--gate-dir")
	rest, o.PaneID = extractStringFlag(rest, "--pane-id")
	rest, o.Session = extractStringFlag(rest, "--session")
	rest, o.Event = extractStringFlag(rest, "--event")
	rest, o.PlanFirst = extractBoolFlag(rest, "--plan-first")
	rest, o.ReadRoot = extractStringFlag(rest, "--read-root")
	if len(rest) > 0 {
		return o, fmt.Errorf("unexpected argument %q\n%s", rest[0], progname.Rewrite(hookUsage))
	}
	switch {
	case o.GateDir != "":
		// A gate dir is read only for a governed agent's shell hook
		// (Cursor's, Kiro's), never with a rysh dir beside it: one source of
		// rules.
		if o.RyshDir != "" || !filepath.IsAbs(o.GateDir) || !hooks.IsGovernedShellEvent(o.Event) {
			return o, errors.New(progname.Rewrite(hookUsage))
		}
	case o.RyshDir == "" || !filepath.IsAbs(o.RyshDir) || (o.ReadRoot != "" && !filepath.IsAbs(o.ReadRoot)):
		return o, errors.New(progname.Rewrite(hookUsage))
	}
	return o, nil
}

// runHookCmd returns the process exit code.
func runHookCmd(args []string) int {
	o, err := parseHookEmitArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		// A misconfigured bridge must not open the gate, nor keep claude from
		// stopping: the line's own --event decides, if it was parsed.
		return hooks.FailureExit(o.Event)
	}
	return hooks.Emit(context.Background(), os.Stdin, os.Stdout, os.Stderr, o)
}

// hookUsesGateDir reports whether a `rysh hook` line names --gate-dir: the
// governed Cursor or Kiro hook, dispatched before config and logging (main).
func hookUsesGateDir(args []string) bool {
	for _, a := range args {
		if a == "--gate-dir" || strings.HasPrefix(a, "--gate-dir=") {
			return true
		}
	}
	return false
}
