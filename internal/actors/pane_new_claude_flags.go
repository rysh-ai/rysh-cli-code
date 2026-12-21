// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"path"
	"regexp"
	"runtime"
	"strings"
)

// `##pane new --claude` flags, read only BEFORE the prompt (BP part B: the
// Boat server starts a moved agent in the guest with
// `##pane new --json --claude --session-id <sid> [--resume] --cwd <dir>` and
// finds the pane again by its claude.session_id meta):
//
//	--session-id <uuid>  pin this id instead of a new one
//	--resume             `claude --resume <id>` instead of a fresh session
//	--cwd <abs dir>      the pane's shell starts there
//	--                   end of flags; the rest is the prompt
//
// An unknown flag before the prompt is an error, so a typo never silently
// starts a fresh session with the flag as its prompt.

// paneNewClaudeOptions are the parsed flags and the prompt after them.
type paneNewClaudeOptions struct {
	SessionID string
	Resume    bool
	Cwd       string
	Prompt    string
}

// paneNewClaudeCwd is what --cwd accepts: a ## line splits on whitespace and
// the path is typed into a shell (quoted), so plain path characters only.
var paneNewClaudeCwd = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)

const maxPaneNewClaudeCwd = 512

// paneCwdWindows: whether --cwd is checked by Windows path rules (seam). The
// pane is local to the daemon that runs the command (a Boat move sends it to
// the Linux guest's own daemon), so this host's rules decide.
var paneCwdWindows = runtime.GOOS == "windows"

// paneNewClaudeCwdWindows is a Windows --cwd (WIN-P, desktop G10; security-lead
// read): drive-absolute only (no UNC, no \\?\ device prefix, no second ':'
// as in an alternate data stream), then parts of the same plain characters as
// on POSIX joined by '\'. It is typed into the pane's shell, so no space,
// quote or cmd/PowerShell metacharacter (; & | < > ` $ % ^).
var paneNewClaudeCwdWindows = regexp.MustCompile(`^[A-Za-z]:\\([A-Za-z0-9._-]+(\\[A-Za-z0-9._-]+)*)?$`)

// validPaneNewClaudeCwd: an absolute, clean path of at most
// maxPaneNewClaudeCwd characters by this host's rules. POSIX is exactly the
// earlier check; Windows is written out (filepath follows the build OS, and
// the rule must be testable on any host).
func validPaneNewClaudeCwd(v string) bool {
	if len(v) > maxPaneNewClaudeCwd {
		return false
	}
	if !paneCwdWindows {
		return path.IsAbs(v) && path.Clean(v) == v && paneNewClaudeCwd.MatchString(v)
	}
	if !paneNewClaudeCwdWindows.MatchString(v) {
		return false
	}
	for _, part := range strings.Split(v[3:], `\`) {
		if part == "." || part == ".." || strings.HasPrefix(part, "-") {
			return false
		}
	}
	return true
}

// paneNewClaudeCwdRule says what a --cwd must look like on this host — one
// sentence for `##pane new --claude --cwd` and `##claude --cwd` alike, so the
// two never describe the same check differently.
func paneNewClaudeCwdRule() string {
	if paneCwdWindows {
		return fmt.Sprintf("must be a drive-absolute, clean Windows path of at most %d characters (C:\\..., A-Z a-z 0-9 . _ - \\, no part starting with -)", maxPaneNewClaudeCwd)
	}
	return fmt.Sprintf("must be an absolute, clean path of at most %d characters (A-Z a-z 0-9 . _ / -)", maxPaneNewClaudeCwd)
}

func parsePaneNewClaudeArgs(args []string) (paneNewClaudeOptions, error) {
	var o paneNewClaudeOptions
	i := 0
	value := func(flag string) (string, error) {
		if i+1 >= len(args) {
			return "", fmt.Errorf("%s needs a value", flag)
		}
		i++
		return args[i], nil
	}
flags:
	for ; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			i++
			break flags
		case a == "--session-id":
			v, err := value(a)
			if err != nil {
				return o, err
			}
			v = strings.ToLower(strings.TrimSpace(v))
			if !validAgentSessionID(v) {
				return o, fmt.Errorf("--session-id %q is not a session id (a uuid)", v)
			}
			o.SessionID = v
		case a == "--resume":
			o.Resume = true
		case a == "--cwd":
			v, err := value(a)
			if err != nil {
				return o, err
			}
			if !validPaneNewClaudeCwd(v) {
				return o, fmt.Errorf("--cwd %q %s", v, paneNewClaudeCwdRule())
			}
			o.Cwd = v
		case strings.HasPrefix(a, "--"):
			return o, fmt.Errorf("unknown flag %q (##pane new --claude [--session-id <uuid>] [--resume] [--cwd <dir>] [prompt])", a)
		default:
			break flags
		}
	}
	if o.Resume && o.SessionID == "" {
		return o, fmt.Errorf("--resume needs --session-id: the session to resume")
	}
	o.Prompt = strings.TrimSpace(strings.Join(args[i:], " "))
	return o, nil
}

// claudePaneLaunch is one claude launch in a pane.
type claudePaneLaunch struct {
	SessionID, PromptFile, ExtraArgs, Cwd string
	Resume                                bool
	// PromptOnce: the line removes PromptFile once it has read it.
	PromptOnce bool
}
