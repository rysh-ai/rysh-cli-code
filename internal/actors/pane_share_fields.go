// SPDX-License-Identifier: Apache-2.0

package actors

// pane_share_fields.go — the two live snapshot fields the SH-1 share relay
// steers by (C2d; T2 3494/3496 via security-lead-rysh-code 17054/17060).
//
// A control sharee drives an agent pane but never answers the owner's
// permission prompts or changes the agent's permissions. So the relay (and
// the guest, ws_mode.go) takes sharee input to an agent pane only while the
// pane's attention is exactly none, and refuses control of a pane whose agent
// runs with its prompts turned off.

import (
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// shareAgentPrograms are the agent CLIs a share may steer (the guest's
// modeAgentPrograms). Only their panes carry a permission mode.
var shareAgentPrograms = map[string]bool{
	"claude": true, "codex": true, "gemini": true, "opencode": true, "aider": true, "cursor-agent": true,
}

// IsAgentProgram reports whether a pane's foreground program
// (PaneSnapshot.Program) is an agent CLI, an "unverified:" one included.
func IsAgentProgram(program string) bool {
	return shareAgentPrograms[strings.TrimPrefix(strings.TrimSpace(program), unverifiedPrefix)]
}

// liveAttention is PaneSnapshot.Attention: the effective reason, or none.
func (p *PaneActor) liveAttention() string {
	if reason, _ := p.attn.effective(); reason != "" {
		return reason
	}
	return domain.AttentionNone
}

// permissionMode is PaneSnapshot.PermissionMode. Two sources: the line rysh
// launched the agent with (agent.kind/agent.args, plus the autonomy flag
// nativeAgentArgs adds), when the pane still runs that agent; and the
// foreground agent's own argv (less rysh's own bridge --settings). The
// stricter wins, bypass > unknown > default (PM-4: the agent may have been
// restarted by hand with other flags). Neither = unknown.
func (p *PaneActor) permissionMode() string {
	program := p.Program()
	if !shareAgentPrograms[program] {
		return ""
	}
	launched := ""
	if kind := strings.TrimSpace(p.meta[metaAgentKind]); kind != "" && agentKindProgram(kind) == program {
		args := withMode(kind, agentModeFromMeta(func(k string) string { return p.meta[k] }), p.meta[metaAgentArgs])
		launched = argvPermissionMode(program, strings.Fields(nativeAgentArgs(kind, args)))
		if launched == "" {
			launched = domain.PermissionModeDefault
		}
	}
	argv, _ := p.programPerm.Load().(string)
	if launched == "" && argv == "" {
		return domain.PermissionModeUnknown
	}
	if permissionRank(argv) > permissionRank(launched) {
		return argv
	}
	return launched
}

// permissionRank orders permission modes by strictness; "" is no reading.
func permissionRank(mode string) int {
	switch mode {
	case domain.PermissionModeBypass:
		return 3
	case domain.PermissionModeUnknown:
		return 2
	case domain.PermissionModeDefault:
		return 1
	}
	return 0
}

// agentKindProgram is the program name an agent.kind runs as.
func agentKindProgram(kind string) string {
	if kind == nativeAgentCursor {
		return "cursor-agent"
	}
	return kind
}

// permissionBypassFlags turn an agent's permission prompts off whatever
// follows them; permissionBypassValues do so with one of the given values
// (--flag v or --flag=v, compared without case). From each vendor's CLI
// reference, as nativeAgentApprovalFlags. Over-matching only refuses a share.
var permissionBypassFlags = map[string]bool{
	"--dangerously-skip-permissions":             true, // claude, grok, antigravity
	"--allow-dangerously-skip-permissions":       true, // claude: Shift+Tab can reach bypass
	"--dangerously-bypass-approvals-and-sandbox": true, // codex
	"--full-auto":        true, // codex
	"--approve-for-me":   true, // codex
	"--yolo":             true, // gemini, cursor, grok, muse, fx
	"--force":            true, // cursor
	"--always-approve":   true, // grok
	"--trust-all-tools":  true, // kiro
	"--disable-approval": true, // muse
	"--full-access":      true, // fx
}

var permissionBypassValues = map[string][]string{
	"--permission-mode":  {"bypasspermissions", "bypass", "yolo", "full-access"},
	"--ask-for-approval": {"never"},
	"-a":                 {"never"},
	"--approval-mode":    {"yolo", "full-auto", "never"},
	"--sandbox":          {"danger-full-access"},
	"-s":                 {"danger-full-access"},
}

// permissionConfigFlags point an agent at settings rysh does not read, where
// its prompts may be turned off (PM-2): the mode is then unknown.
var permissionConfigFlags = map[string]bool{
	"--settings": true, "--setting-sources": true, // claude
	"--config": true, "--profile": true, // codex
}

// argvPermissionMode reads an agent's argv: bypass when it holds a bypass
// flag or pre-approves the shell tool broadly (PM-3), unknown when it holds a
// config override (PM-2), another pre-approval or a --permission-mode other
// than default or plan (PM-3), default when it holds none of these, "" when
// there is no argv to read. Default means only that: the agent's own settings
// files are not read (PM-1).
func argvPermissionMode(program string, argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	argv = withoutBridgeSettings(argv)
	override := false
	for i, a := range argv {
		name, val, hasVal := strings.Cut(a, "=")
		if !strings.HasPrefix(name, "-") {
			continue
		}
		if permissionConfigFlags[name] || (program == "codex" && (name == "-c" || name == "-p")) {
			override = true
		}
		if name == "--allowedTools" || name == "--allowed-tools" {
			list := val
			if !hasVal {
				var vals []string
				for _, v := range argv[i+1:] {
					if strings.HasPrefix(v, "-") {
						break
					}
					vals = append(vals, v)
				}
				list = strings.Join(vals, " ")
			}
			if toolsPreApproveShell(list) {
				return domain.PermissionModeBypass
			}
			override = true
		}
		if name == "--permission-mode" {
			v := val
			if !hasVal && i+1 < len(argv) {
				v = argv[i+1]
			}
			if !strings.EqualFold(v, "default") && !strings.EqualFold(v, "plan") {
				override = true // a bypass value returns below
			}
		}
		if permissionBypassFlags[name] ||
			(program == "cursor-agent" && name == "-f") || (program == "gemini" && name == "-y") {
			return domain.PermissionModeBypass
		}
		want, ok := permissionBypassValues[name]
		if !ok {
			continue
		}
		if !hasVal && i+1 < len(argv) {
			val = argv[i+1]
		}
		for _, w := range want {
			if strings.EqualFold(val, w) {
				return domain.PermissionModeBypass
			}
		}
	}
	if override {
		return domain.PermissionModeUnknown
	}
	return domain.PermissionModeDefault
}

// toolsPreApproveShell reports whether a pre-approved tool list (claude
// --allowedTools: names, commas or spaces between them, a pattern in
// parentheses) holds a wildcard tool name, Bash with no narrow pattern
// (Bash, Bash(*), Bash(:*), Bash()), or Bash whose command is itself a shell
// or an interpreter (LOW-6: Bash(sh:*), Bash(python3 x.py)).
func toolsPreApproveShell(list string) bool {
	var items []string
	depth, start := 0, 0
	for i, c := range list {
		switch {
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case depth == 0 && (c == ',' || c == ' ' || c == '\t'):
			items = append(items, list[start:i])
			start = i + 1
		}
	}
	items = append(items, list[start:])
	for _, it := range items {
		it = strings.TrimSpace(it)
		if it == "" {
			continue
		}
		name, rest, hasPat := strings.Cut(it, "(")
		if strings.Contains(name, "*") {
			return true
		}
		if name != "Bash" {
			continue
		}
		pat := strings.TrimSpace(strings.TrimSuffix(rest, ")"))
		if !hasPat || pat == "" || pat == "*" || pat == ":*" || shellPatternCommand(pat) {
			return true
		}
	}
	return false
}

// withoutBridgeSettings drops rysh's own bridge --settings (claudeBridgeArgs:
// the exact path, as written on the launch line) from an agent's argv (PM-4);
// any other --settings stays and reads unknown.
func withoutBridgeSettings(argv []string) []string {
	bridge := claudeBridgeSettings()
	if bridge == "" {
		return argv
	}
	isBridge := func(v string) bool { return v == bridge || v == agentenv.ShellSlashes(bridge) }
	out := make([]string, 0, len(argv))
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		if a == "--settings" && i+1 < len(argv) && isBridge(argv[i+1]) {
			i++
			continue
		}
		if v, ok := strings.CutPrefix(a, "--settings="); ok && isBridge(v) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// shellCommands are commands that run any other command they are given.
var shellCommands = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true, "fish": true, "csh": true, "tcsh": true,
	"env": true, "eval": true, "exec": true, "xargs": true, "sudo": true, "doas": true, "nohup": true,
	"command": true, "builtin": true, "time": true, "timeout": true, "nice": true,
	"python": true, "node": true, "nodejs": true, "deno": true, "bun": true, "ruby": true, "perl": true,
	"php": true, "lua": true, "tclsh": true, "expect": true, "osascript": true, "pwsh": true, "powershell": true,
	"awk": true, "gawk": true, "nawk": true,
}

// shellPatternCommand reports whether a Bash pattern's command (its first
// word before any ":") is in shellCommands, by base name and without a
// version suffix (/usr/bin/python3.12 is python).
func shellPatternCommand(pat string) bool {
	cmd, _, _ := strings.Cut(pat, ":")
	f := strings.Fields(cmd)
	if len(f) == 0 {
		return false
	}
	name := strings.TrimRight(filepath.Base(f[0]), "0123456789.")
	return shellCommands[name]
}
