// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// ExecFunc replaces the current process. syscall.Exec in production; a test
// double captures the call instead.
type ExecFunc func(path string, argv []string, env []string) error

// Main implements `rysh exec-clean [--agent claude|codex] [--explain]
// [--sandbox <profile> --rysh-dir <dir> --workspace <dir>] -- cmd args…`
// and `rysh exec-clean --print-static`. It filters environ for the agent and
// replaces itself with cmd (the same pid: nothing is left running, and no
// NAME=VALUE ever appears in argv). It returns an exit code only when it does
// NOT exec (usage error, --print-static, a failed exec).
//
// --explain writes the dropped NAMES (never values), one per line, to stderr
// before the exec; it is for tests and for a person checking what was removed.
func Main(args, environ []string, stdout, stderr io.Writer, execFn ExecFunc) int {
	kind := Claude
	explain := false
	managedFile, managedSum := "", ""
	var secretNames []string
	secretDir := ""
	openCodeHandoff := ""
	var sbx sandboxRequest
	for len(args) > 0 {
		a := args[0]
		switch {
		case (a == "--sandbox" || a == "--rysh-dir" || a == "--workspace") && len(args) > 1:
			switch a {
			case "--sandbox":
				sbx.Profile = args[1]
			case "--rysh-dir":
				sbx.RyshDir = args[1]
			default:
				sbx.Workspace = args[1]
			}
			args = args[2:]
		case a == "--managed-env" && len(args) > 1:
			// SC-E8: the workspace policy's managed env, written by the daemon.
			managedFile = args[1]
			args = args[2:]
		case a == "--secret-env" && len(args) > 1:
			// E1-CX: an allow-listed key from the pane's one-shot file.
			secretNames = append(secretNames, args[1])
			args = args[2:]
		case a == "--secret-dir" && len(args) > 1:
			secretDir = args[1]
			args = args[2:]
		case a == "--opencode-server" && len(args) > 1:
			// N3-CX: start opencode's private server here, in the pane's env,
			// and hand its address to the daemon through this file.
			openCodeHandoff = args[1]
			args = args[2:]
		case a == "--managed-env-sha256" && len(args) > 1:
			managedSum = args[1]
			args = args[2:]
		case a == "--bus-data-dir" && len(args) > 1:
			sbx.BusDataDirs = append(sbx.BusDataDirs, args[1])
			args = args[2:]
		case a == "--":
			args = args[1:]
			goto run
		case a == "--print-static":
			fmt.Fprintln(stdout, StaticPrefix())
			return 0
		case a == "--explain":
			explain = true
			args = args[1:]
		case a == "--agent" && len(args) > 1:
			k, ok := ParseKind(args[1])
			if !ok {
				fmt.Fprintf(stderr, "exec-clean: unknown --agent %q (claude|codex|opencode|cursor|grok|kiro|antigravity|acp|pi|muse|fx)\n", args[1])
				return 2
			}
			kind = k
			args = args[2:]
		case strings.HasPrefix(a, "--agent="):
			k, ok := ParseKind(strings.TrimPrefix(a, "--agent="))
			if !ok {
				fmt.Fprintf(stderr, "exec-clean: unknown --agent %q (claude|codex|opencode|cursor|grok|kiro|antigravity|acp|pi|muse|fx)\n", strings.TrimPrefix(a, "--agent="))
				return 2
			}
			kind = k
			args = args[1:]
		default:
			goto run
		}
	}
run:
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: exec-clean [--agent claude|codex|opencode|cursor|grok|kiro|antigravity|acp|pi|muse|fx] [--explain] -- <command> [args…]")
		return 2
	}
	env := Filter(environ, kind)
	var fileManaged Managed
	if managedFile != "" {
		// Named but unreadable fails closed: the agent would otherwise run
		// without the settings its workspace manages. Never a value in the
		// message.
		m, err := readManagedFile(managedFile, managedSum)
		if err != nil {
			fmt.Fprintln(stderr, "exec-clean: the workspace policy's managed environment could not be read (the agent was not started); run ##policy reload")
			return 2
		}
		fileManaged = m
		env = fileManaged.apply(env)
	}
	if len(secretNames) > 0 || secretDir != "" {
		// Never a half-specified hand-over, never into a sandbox (its auth
		// rules stay its own), never a value in a message.
		if len(secretNames) == 0 || secretDir == "" {
			fmt.Fprintln(stderr, "usage: exec-clean --secret-env <NAME> --secret-dir <dir> "+secretRefused)
			return 2
		}
		if sbx.Profile != "" || sbx.RyshDir != "" || sbx.Workspace != "" || len(sbx.BusDataDirs) > 0 {
			fmt.Fprintln(stderr, "exec-clean: --secret-env is refused with --sandbox "+secretRefused)
			return 2
		}
		e, err := applySecretEnv(kind, secretNames, secretDir, env, fileManaged.denied)
		if err != nil {
			fmt.Fprintf(stderr, "exec-clean: secret-env: %v %s\n", err, secretRefused)
			return 2
		}
		env = e
	}
	if explain {
		for _, n := range secretNames {
			fmt.Fprintln(stderr, "secret-env "+n)
		}
		for _, n := range Dropped(environ, kind) {
			fmt.Fprintln(stderr, n)
		}
		for _, kv := range environ {
			if name, _, _ := strings.Cut(kv, "="); fileManaged.denied(name) {
				fmt.Fprintln(stderr, name)
			}
		}
	}
	if sbx.Profile != "" || sbx.RyshDir != "" || sbx.Workspace != "" || len(sbx.BusDataDirs) > 0 {
		// --sandbox needs all three: a half-specified sandbox is a usage error,
		// never a reason to run the agent without one.
		for _, d := range sbx.BusDataDirs {
			if !filepath.IsAbs(d) {
				fmt.Fprintf(stderr, "exec-clean: --bus-data-dir %q must be an absolute path (the agent was not started)\n", d)
				return 2
			}
		}
		if sbx.Profile == "" || sbx.RyshDir == "" || sbx.Workspace == "" {
			fmt.Fprintln(stderr, "usage: exec-clean [--agent claude] --sandbox <profile> --rysh-dir <dir> --workspace <dir> -- <command> [args…] (the agent was not started)")
			return 2
		}
		return runSandboxed(kind, sbx, args, env, stderr, execFn)
	}
	// The account goes only to a direct exec: a sandboxed claude (above) keeps
	// the sandbox's own auth rules.
	if kind == Claude {
		env = withClaudeAccount(env, stderr, explain)
	}
	path, err := lookPath(args[0], env)
	if err != nil {
		if kind == Claude && filepath.Base(args[0]) == "claude" {
			fmt.Fprint(stderr, claudeNotFound)
		} else {
			fmt.Fprintf(stderr, "exec-clean: %v\n", err)
		}
		return 127
	}
	if openCodeHandoff != "" && kind == OpenCode {
		// No private server is not a reason to keep opencode from starting:
		// it then runs on its own server, and messages reach it next turn.
		a, e, err := startOpenCodeForTUI(path, args, env, openCodeHandoff)
		if err != nil {
			fmt.Fprintf(stderr, "rysh: mid-turn delivery is off for this opencode (%v)\n", err)
		} else {
			args, env = a, e
		}
	}
	if err := execFn(path, args, env); err != nil {
		fmt.Fprintf(stderr, "exec-clean: exec %s: %v\n", args[0], err)
		return 126
	}
	return 0 // only reached by a test double
}

// claudeNotFound is what ##claude says when the pane's PATH has no claude
// (DESKTOP-FIRST-RUN): the plain reason and the official install line, never
// only the internal exec-clean error.
const claudeNotFound = "rysh: claude is not installed, or not on this pane's PATH.\n" +
	"  Install it:  curl -fsSL https://claude.ai/install.sh | bash\n" +
	"  Then open a new pane (or run: exec $SHELL -l) and start it again with ##claude.\n"

// lookPath resolves name against the PATH of the FILTERED environment — the
// one the agent will run with (PATH is never filtered, so this is the caller's).
func lookPath(name string, env []string) (string, error) {
	if strings.Contains(name, "/") {
		if _, err := os.Stat(name); err != nil {
			return "", err
		}
		return name, nil
	}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			for _, dir := range filepath.SplitList(v) {
				if dir == "" {
					dir = "."
				}
				p := filepath.Join(dir, name)
				if fi, err := os.Stat(p); err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0 {
					return p, nil
				}
			}
			return "", fmt.Errorf("%s: not found in PATH", name)
		}
	}
	p, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}
	return p, nil
}

// SysExec is the production ExecFunc.
func SysExec(path string, argv []string, env []string) error {
	return syscall.Exec(path, argv, env)
}

// --- typed lines ------------------------------------------------------------

var (
	binOnce sync.Once
	binPath string
)

// Binary is the absolute path of the running rysh executable — the binary that
// is typing the line, so it is guaranteed to have exec-clean. Overridable in
// tests via SetBinaryForTest.
func Binary() string {
	binOnce.Do(func() {
		if p, err := os.Executable(); err == nil {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				p = r
			}
			binPath = p
		}
	})
	return binPath
}

// withOpenCodePassword sets OPENCODE_PASSWORD (opencode's client reads it, or
// the legacy OPENCODE_SERVER_PASSWORD) once, dropping any inherited value.
func withOpenCodePassword(env []string, pw string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if strings.HasPrefix(kv, "OPENCODE_PASSWORD=") || strings.HasPrefix(kv, "OPENCODE_SERVER_PASSWORD=") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "OPENCODE_PASSWORD="+pw)
}

// SetBinaryForTest pins Binary (tests only).
func SetBinaryForTest(p string) { binOnce.Do(func() {}); binPath = p }

// TypedLine wraps cmd (a shell line starting with the agent binary) so the pane
// shell runs it through exec-clean, in ONE form for sh, bash, zsh and fish:
//
//	test -x BIN && BIN exec-clean --agent K -- CMD || test -x BIN || env -u … CMD
//
// When BIN exists the agent runs through exec-clean; if the agent itself exits
// non-zero, `test -x BIN` is true and nothing is re-run. Only a host WITHOUT the
// binary (a remote pane) takes the generated StaticPrefix fallback. No value can
// appear in the line: it carries names and the command only.
func TypedLine(kind Kind, cmd string) string { return TypedLineUnless(kind, "", cmd) }

// TypedLineUnless is TypedLine whose static fallback also stops when stop (a
// shell test, "" for none) succeeds:
//
//	test -x BIN && BIN exec-clean … -- CMD || test -x BIN || STOP || env -u … CMD
//
// A line that cds first passes `test "$PWD" != DIR`: the chain runs left to
// right, so without it a failed cd fell through to the fallback and started
// the agent in the wrong directory on a host without rysh (security-lead
// ledger 450). Brace-free, so fish 3.x still parses it.
func TypedLineUnless(kind Kind, stop, cmd string) string {
	return TypedLineUnlessWith(kind, stop, cmd)
}

// TypedLineSecret is TypedLineUnlessWith whose exec-clean branch also carries
// `--secret-env NAME … --secret-dir DIR` (E1-CX): names and a path, never a
// value. The static fallback never gets them: a host without rysh starts the
// agent with no key, which fails closed.
func TypedLineSecret(kind Kind, stop, cmd string, names []string, dir string, flags ...string) string {
	if len(names) > 0 && dir != "" {
		var sf []string
		for _, n := range names {
			sf = append(sf, "--secret-env", n)
		}
		flags = append(append(sf, "--secret-dir", dir), flags...)
	}
	return TypedLineUnlessWith(kind, stop, cmd, flags...)
}

// TypedLineUnlessWith is TypedLineUnless with extra exec-clean flags given as
// flag/value pairs (each value quoted), e.g. --opencode-server <handoff>.
// The static fallback has no exec-clean, so it gets none of them.
func TypedLineUnlessWith(kind Kind, stop, cmd string, flags ...string) string {
	bin := Binary()
	if bin == "" {
		return StaticPrefix() + " " + cmd
	}
	q := quoteAnyShell(ShellSlashes(bin))
	managedArg := ""
	if m := currentManaged(); m.File != "" {
		managedArg = " --managed-env " + quoteAnyShell(ShellSlashes(m.File)) + " --managed-env-sha256 " + quoteAnyShell(m.SHA256) // SC-E8, E8-4
	}
	guard := ""
	if stop != "" {
		guard = " || " + stop
	}
	extra := ""
	for i := 0; i+1 < len(flags); i += 2 {
		extra += " " + flags[i] + " " + quoteAnyShell(flags[i+1])
	}
	return "test -x " + q + " && " + q + " exec-clean --agent " + string(kind) + managedArg + extra + " -- " + cmd +
		" || test -x " + q + guard + " || " + StaticPrefix() + " " + cmd
}

// quoteAnyShell single-quotes s for sh, bash, zsh and fish alike (the same rule
// as actors.shellQuoteAnyShell: fish treats a backslash inside single quotes as
// an escape, so it is spelled '\\').
func quoteAnyShell(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			b.WriteString(`'\''`)
		case '\\':
			b.WriteString(`'\\'`)
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('\'')
	return b.String()
}
