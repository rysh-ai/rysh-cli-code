// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"strings"
)

// native_agent_cwd.go — `##claude --cwd <dir>` (and `##codex --cwd <dir>`):
// start the agent in a directory the caller names, instead of wherever the
// pane's shell happens to be.
//
// WHY A FLAG WHEN THE SHELL HAS cd. "No cd at launch: the pane's shell is
// already where the user put it" (nativeAgentCommand) holds for a human typing
// ##claude in their own pane. It does not hold for a supervisor starting a
// child in a pane it has just opened: `##new stack` opens panes in the
// workspace root, and the child belongs in the supervisor's own directory, or
// in a fleet member's worktree. `##cmd pane <p> cd <dir>` followed by `##claude`
// is a race — nativeAgentCwd reads the shell's cwd as of its LAST PROMPT, so a
// launch sent before that prompt has redrawn starts in the old directory,
// stamps agent.cwd with it, and every later resume follows the stamp. With the
// flag the cd is part of the launch line itself (nativeAgentInDir: a missing
// directory starts nothing) and agent.cwd is the directory the caller named.
//
// The value is checked exactly as `##pane new --claude --cwd` checks its own
// (validPaneNewClaudeCwd): absolute, clean, plain path characters, at most 512
// bytes — the path is typed into the pane's shell. A relative path is refused
// rather than resolved: it would resolve against a cwd that is sometimes a
// guess (nativeAgentCwd's "daemon" fallback), the exact thing this flag exists
// to rule out.

const nativeAgentCwdFlag = "--cwd"

// nativeAgentStripCwd pulls --cwd out of args, from any position and in both
// `--cwd dir` and `--cwd=dir` forms, so it never reaches a CLI that would abort
// on it (and never lands in agent.args: the directory has its own key). dir is
// "" when the flag was not given. Given twice, without a value, or with a path
// validPaneNewClaudeCwd rejects, it is an error rather than a guess: the
// directory decides where the agent's sessions live and where a resume lands.
func nativeAgentStripCwd(args []string) (rest []string, dir string, err error) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := strings.TrimSpace(args[i])
		if a != nativeAgentCwdFlag && !strings.HasPrefix(a, nativeAgentCwdFlag+"=") {
			rest = append(rest, args[i])
			continue
		}
		val := ""
		if eq := strings.IndexByte(a, '='); eq > 0 {
			val = a[eq+1:]
		} else if i+1 < len(args) {
			i++
			val = args[i]
		}
		val = strings.TrimSpace(val)
		switch {
		case val == "" || strings.HasPrefix(val, "--"):
			return nil, "", fmt.Errorf("%s needs a directory", nativeAgentCwdFlag)
		case dir != "":
			return nil, "", fmt.Errorf("%s given twice", nativeAgentCwdFlag)
		case !validPaneNewClaudeCwd(val):
			return nil, "", fmt.Errorf("%s %q %s", nativeAgentCwdFlag, val, paneNewClaudeCwdRule())
		}
		dir = val
	}
	return rest, dir, nil
}

// nativeAgentLaunchCwd decides the directory a launch records and whether the
// typed line cd's there. snapDir/snapSource are the pane shell's own
// (nativeAgentCwd); flag is --cwd or "". Without the flag nothing moves: the
// shell is where the user put it and the line gets no cd. With it, the flag's
// directory is the fact in every place that holds one — agent.cwd, the sandbox
// workspace, codex discovery, and the cd on the line.
func nativeAgentLaunchCwd(flag, snapDir, snapSource string) (dir, source, lineCwd string) {
	if flag = strings.TrimSpace(flag); flag != "" {
		return flag, "flag", flag
	}
	return snapDir, snapSource, ""
}

// nativeAgentSessionFlags are claude's own conversation selectors. rysh puts one
// on every line it types — `--session-id <pane id>` at launch, `--resume <id>`
// after — so a second one from the user leaves claude two to choose from, and
// it exits on the duplicate: after the pane was stamped and, with
// --fresh-session, after the old transcript was moved aside. Refused before
// anything changes, naming the rysh spelling of each request.
var nativeAgentSessionFlags = []string{"--session-id", "--resume", "-r", "--continue", "-c"}

// nativeAgentSessionFlagRefusal is why args cannot be launched, or "". Claude
// only: codex's resume is a subcommand, not a flag, and its -c is --config.
func nativeAgentSessionFlagRefusal(kind string, args []string) string {
	if nativeAgentKind(kind) != nativeAgentClaude {
		return ""
	}
	for _, a := range args {
		name := strings.TrimSpace(a)
		if i := strings.IndexByte(name, '='); i > 0 {
			name = name[:i]
		}
		for _, f := range nativeAgentSessionFlags {
			if name == f {
				return f + " is rysh's to set — the session id is this pane's id. A plain ##claude resumes it, " +
					"`new` starts over under a new id, --fresh-session starts over under this pane's id"
			}
		}
	}
	return ""
}
