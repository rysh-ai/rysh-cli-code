// SPDX-License-Identifier: Apache-2.0

package main

// `rysh sandbox` (rr-order-154 C10): drive rysh Sandboxes from a shell.
//
//	rysh sandbox create [--name n] [--size default] [--ssh-key <file.pub>] [--json]
//	rysh sandbox list|ls [--json]
//	rysh sandbox get|stop|resume|delete <id> [--json]
//	rysh sandbox exec <id> [--cwd d] [--timeout s] [--stdin] -- <argv...>
//	rysh sandbox cp <local> <id>:<path> | <id>:<path> <local>
//	rysh sandbox prompt <id> [--pane p] [--wait s] -- <text>
//	rysh sandbox steer <id> [--pane p] -- <text>
//	rysh sandbox interrupt <id> [--pane p]   (steer/interrupt: agent panes only, never a shell)
//	rysh sandbox events <id>
//	rysh sandbox create --ssh …            (a fresh key; the host key is pinned)
//	rysh sandbox ssh <id> [-- <command…>]   (ssh with the pinned config only)
//	rysh sandbox port <id> ls | public <port> on|off | url <port>
//	rysh sandbox screenshot <id> <file.png>
//	rysh sandbox signup --email <addr> --agent-name <name>   (C13; sandbox_signup.go)
//
// The server is the upstream: block of rysh.config.yaml (as ##hosted). No
// model key is read from the environment here. Exit codes: exec returns the
// command's own exit code; everything else 0 ok, 1 error. --pane defaults to
// the sandbox's first pane.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

const sandboxUsage = `usage: rysh sandbox create [--name n] [--size default] [--ssh-key <file.pub>] [--json]
       rysh sandbox list [--include-deleted] [--json]
       rysh sandbox get|stop|resume|delete <id> [--json]
       rysh sandbox open <id> [--wake] [--no-open]
       rysh sandbox exec <id> [--cwd d] [--timeout s] [--stdin] -- <argv...>
       rysh sandbox cp <local> <id>:<path> | <id>:<path> <local>
       rysh sandbox prompt <id> [--pane p] [--wait s] -- <text>
       rysh sandbox steer <id> [--pane p] -- <text>
       rysh sandbox interrupt <id> [--pane p]
       rysh sandbox events <id>
       rysh sandbox create --ssh …   |   rysh sandbox ssh <id> [-- <command…>]
       rysh sandbox port <id> ls | public <port> on|off | url <port>
       rysh sandbox ai <id> block|unblock
       rysh sandbox share <id> <email|user-id> [--control] | unshare <id> <email|user-id> | shares <id> [--json]
       rysh sandbox screenshot <id> <file.png>
       rysh sandbox fork <id> [--count n]   |   rysh sandbox create --from-snapshot <snap>
       rysh sandbox snapshot create <id> <name> | ls | rm <snap>
       rysh sandbox desktop <id> [--control]
       rysh sandbox env ls | get <name> [--version n] | put <name> <file.json> | rm <name>
       rysh sandbox signup --email <addr> --agent-name <name> [--server <url>] [--no-wait] [--json] | --poll <signup-id>
       create also takes: --environment <name> --env K=V --secret NAME[:path] --allow host:port[,port]
         --allow-git github (adds github.com:443 + codeload.github.com:443 to the allow-list, for a clone over HTTPS)
         --claude-signin (sign in to Claude Code inside the sandbox yourself; rysh never takes the sign-in)
       resume also takes: --environment <name> [--version n] --env K=V --secret NAME[:path] (a stopped sandbox keeps no secrets)
         (a --secret value is read from the environment variable NAME, never from the command line)`

type sandboxArgs struct {
	Sub, ID, Name, Size, SSHKey, Cwd, Pane, Text, Src, Dst string
	Timeout, Wait                                          int
	JSON, Stdin                                            bool
	Argv                                                   []string
	SSH                                                    bool   // create --ssh
	PortOp                                                 string // port: ls | public | url
	AIOp                                                   string // ai: block | unblock
	Port                                                   int
	Public                                                 bool
	Count                                                  int      // fork --count (default 1)
	SnapOp                                                 string   // snapshot: create | ls | rm
	Snapshot                                               string   // snapshot id (rm; create --from-snapshot)
	Control                                                bool     // desktop --control
	Environment                                            string   // create/resume --environment
	EnvVars, SecretNames, Allow                            []string // create/resume --env K=V, --secret NAME[:path]; create --allow host:port[,port] (+ --allow-git presets)
	EnvOp                                                  string   // env: ls | get | put | rm
	Version                                                int      // env get --version, resume --version
	IncludeDeleted                                         bool     // list --include-deleted
	ClaudeSignin                                           bool     // create --claude-signin (C1-SUB)
	Wake, NoOpen                                           bool     // open --wake, --no-open (SM-1)
}

// extractRepeatedFlag removes every "--name v" / "--name=v" and returns the
// values in order; a flag with no value is an error.
func extractRepeatedFlag(args []string, name string) ([]string, []string, error) {
	var rest, vals []string
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == name:
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("%s needs a value", name)
			}
			vals = append(vals, args[i+1])
			i++
		case strings.HasPrefix(args[i], name+"="):
			vals = append(vals, strings.TrimPrefix(args[i], name+"="))
		default:
			rest = append(rest, args[i])
		}
	}
	return rest, vals, nil
}

// parseAllow reads "host:443" or "host:443,22" into an egress rule.
func parseAllow(s string) (hosted.SandboxEgressRule, error) {
	i := strings.LastIndex(s, ":")
	if i <= 0 || i == len(s)-1 {
		return hosted.SandboxEgressRule{}, fmt.Errorf("--allow %q: want host:port[,port]", s)
	}
	r := hosted.SandboxEgressRule{Host: s[:i]}
	for _, p := range strings.Split(s[i+1:], ",") {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return hosted.SandboxEgressRule{}, fmt.Errorf("--allow %q: port %q must be 1..65535", s, p)
		}
		r.Ports = append(r.Ports, n)
	}
	return r, nil
}

// allowGitPresets are the hosts --allow-git <preset> adds to the egress
// allow-list: what a clone over HTTPS needs and nothing more (ALLOW-GIT; qa
// DN-1 cloned a public repo with exactly these two). No port 22: ssh clones
// are not in the preset.
var allowGitPresets = map[string][]string{
	"github": {"github.com:443", "codeload.github.com:443"},
}

// addAllowGit appends a preset's hosts to allow, skipping any already there.
func addAllowGit(allow []string, preset string) ([]string, error) {
	hosts, ok := allowGitPresets[preset]
	if !ok {
		return allow, fmt.Errorf("--allow-git %q: the known preset is github", preset)
	}
	for _, h := range hosts {
		if !slices.Contains(allow, h) {
			allow = append(allow, h)
		}
	}
	return allow, nil
}

var sandboxSizeNames = map[string]bool{"small": true, "default": true, "large": true, "xlarge": true}

func parseSandboxArgs(args []string) (sandboxArgs, error) {
	usage := errors.New(progname.Rewrite(sandboxUsage))
	var a sandboxArgs
	if len(args) < 2 {
		return a, usage
	}
	a.Sub = args[1]
	if a.Sub == "ls" {
		a.Sub = "list"
	}
	rest := args[2:]
	var tail []string
	hasTail := false
	if i := indexOf(rest, "--"); i >= 0 {
		tail, hasTail = rest[i+1:], true
		rest = rest[:i]
	}
	var timeout, wait string
	rest, a.Name = extractStringFlag(rest, "--name")
	rest, a.Size = extractStringFlag(rest, "--size")
	rest, a.SSHKey = extractStringFlag(rest, "--ssh-key")
	rest, a.Cwd = extractStringFlag(rest, "--cwd")
	rest, a.Pane = extractStringFlag(rest, "--pane")
	var version string
	rest, version = extractStringFlag(rest, "--version")
	if version != "" {
		n, err := strconv.Atoi(version)
		if err != nil || n < 1 {
			return a, errors.New("--version must be a positive integer")
		}
		a.Version = n
	}
	rest, timeout = extractStringFlag(rest, "--timeout")
	rest, wait = extractStringFlag(rest, "--wait")
	rest, a.JSON = extractBoolFlag(rest, "--json")
	rest, a.Stdin = extractBoolFlag(rest, "--stdin")
	rest, a.SSH = extractBoolFlag(rest, "--ssh")
	rest, a.Control = extractBoolFlag(rest, "--control")
	rest, a.IncludeDeleted = extractBoolFlag(rest, "--include-deleted")
	rest, a.ClaudeSignin = extractBoolFlag(rest, "--claude-signin")
	rest, a.Wake = extractBoolFlag(rest, "--wake")
	rest, a.NoOpen = extractBoolFlag(rest, "--no-open")
	if (a.Wake || a.NoOpen) && a.Sub != "open" {
		return a, usage
	}
	var count string
	rest, count = extractStringFlag(rest, "--count")
	rest, a.Snapshot = extractStringFlag(rest, "--from-snapshot")
	rest, a.Environment = extractStringFlag(rest, "--environment")
	for _, f := range []struct {
		name string
		into *[]string
	}{{"--env", &a.EnvVars}, {"--secret", &a.SecretNames}, {"--allow", &a.Allow}} {
		var err error
		if rest, *f.into, err = extractRepeatedFlag(rest, f.name); err != nil {
			return a, err
		}
	}
	for _, kv := range a.EnvVars {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			return a, fmt.Errorf("--env %q: want NAME=value", kv)
		}
	}
	for _, s := range a.SecretNames {
		if n, _, _ := strings.Cut(s, ":"); n == "" {
			return a, errors.New("--secret needs NAME or NAME:path")
		}
	}
	var allowGit []string
	var err error
	if rest, allowGit, err = extractRepeatedFlag(rest, "--allow-git"); err != nil {
		return a, err
	}
	for _, p := range allowGit {
		if a.Allow, err = addAllowGit(a.Allow, p); err != nil {
			return a, err
		}
	}
	for _, s := range a.Allow { // the --allow-git hosts too (security-lead AG-1)
		if _, err := parseAllow(s); err != nil {
			return a, err
		}
	}
	if (a.Environment != "" || len(a.EnvVars)+len(a.SecretNames) > 0) && a.Sub != "create" && a.Sub != "resume" {
		return a, usage
	}
	if len(a.Allow) > 0 && a.Sub != "create" { // egress is not settable on resume
		return a, usage
	}
	if a.Version != 0 && a.Sub != "env" && a.Sub != "resume" {
		return a, usage
	}
	if a.IncludeDeleted && a.Sub != "list" {
		return a, usage
	}
	if a.ClaudeSignin && a.Sub != "create" {
		return a, usage
	}
	if count != "" {
		n, err := strconv.Atoi(count)
		if err != nil || n < 1 || n > 10 {
			return a, errors.New("--count must be 1..10")
		}
		a.Count = n
	}
	if a.Snapshot != "" && a.Sub != "create" {
		return a, usage
	}
	for _, f := range []struct {
		s   string
		dst *int
	}{{timeout, &a.Timeout}, {wait, &a.Wait}} {
		if f.s != "" {
			n, err := strconv.Atoi(f.s)
			if err != nil || n < 0 {
				return a, fmt.Errorf("not a number of seconds: %q", f.s)
			}
			*f.dst = n
		}
	}
	if a.Size != "" && !sandboxSizeNames[a.Size] {
		return a, errors.New("--size must be small, default, large or xlarge")
	}
	for _, r := range rest {
		if strings.HasPrefix(r, "-") {
			return a, usage
		}
	}
	needID := func() error {
		if len(rest) != 1 {
			return usage
		}
		a.ID = rest[0]
		return nil
	}
	switch a.Sub {
	case "create", "list":
		if len(rest) != 0 || hasTail || (a.SSH && a.SSHKey != "") || (a.SSH && a.Sub != "create") {
			return a, usage
		}
	case "ssh":
		if err := needID(); err != nil {
			return a, err
		}
		a.Argv = tail
	case "desktop":
		if err := needID(); err != nil || hasTail {
			return a, usage
		}
	case "fork":
		if err := needID(); err != nil || hasTail {
			return a, usage
		}
		if a.Count == 0 {
			a.Count = 1
		}
	case "env":
		if len(rest) == 0 || hasTail {
			return a, usage
		}
		a.EnvOp = rest[0]
		switch {
		case a.EnvOp == "ls" && len(rest) == 1 && a.Version == 0:
		case a.EnvOp == "get" && len(rest) == 2:
			a.Name = rest[1]
		case a.EnvOp == "put" && len(rest) == 3 && a.Version == 0:
			a.Name, a.Src = rest[1], rest[2]
		case a.EnvOp == "rm" && len(rest) == 2 && a.Version == 0:
			a.Name = rest[1]
		default:
			return a, usage
		}
	case "snapshot":
		if len(rest) == 0 || hasTail {
			return a, usage
		}
		a.SnapOp = rest[0]
		switch {
		case a.SnapOp == "ls" && len(rest) == 1:
		case a.SnapOp == "create" && len(rest) == 3:
			a.ID, a.Name = rest[1], rest[2]
		case a.SnapOp == "rm" && len(rest) == 2:
			a.Snapshot = rest[1]
		default:
			return a, usage
		}
	case "screenshot":
		if len(rest) != 2 || hasTail {
			return a, usage
		}
		a.ID, a.Dst = rest[0], rest[1]
	case "ai":
		if len(rest) != 2 || hasTail || (rest[1] != "block" && rest[1] != "unblock") {
			return a, usage
		}
		a.ID, a.AIOp = rest[0], rest[1]
	case "share", "unshare":
		if len(rest) != 2 || hasTail || (a.Control && a.Sub == "unshare") {
			return a, usage
		}
		a.ID, a.Name = rest[0], rest[1]
	case "shares":
		if err := needID(); err != nil || hasTail {
			return a, usage
		}
	case "port":
		if len(rest) < 2 || hasTail {
			return a, usage
		}
		a.ID, a.PortOp = rest[0], rest[1]
		port := func(s string) error {
			n, err := strconv.Atoi(s)
			if err != nil || n < 1 || n > 65535 || n == 22 {
				return errors.New("port must be 1..65535 and not 22")
			}
			a.Port = n
			return nil
		}
		switch {
		case a.PortOp == "ls" && len(rest) == 2:
		case a.PortOp == "url" && len(rest) == 3:
			if err := port(rest[2]); err != nil {
				return a, err
			}
		case a.PortOp == "public" && len(rest) == 4 && (rest[3] == "on" || rest[3] == "off"):
			if err := port(rest[2]); err != nil {
				return a, err
			}
			a.Public = rest[3] == "on"
		default:
			return a, usage
		}
	case "get", "stop", "resume", "delete", "events", "interrupt", "open":
		if err := needID(); err != nil || hasTail {
			return a, usage
		}
	case "exec":
		if err := needID(); err != nil || len(tail) == 0 {
			return a, usage
		}
		a.Argv = tail
	case "prompt", "steer":
		if err := needID(); err != nil {
			return a, err
		}
		a.Text = strings.Join(tail, " ")
		if strings.TrimSpace(a.Text) == "" {
			return a, usage
		}
	case "cp":
		if len(rest) != 2 || hasTail {
			return a, usage
		}
		a.Src, a.Dst = rest[0], rest[1]
		if _, _, _, _, err := cpDirection(a.Src, a.Dst); err != nil {
			return a, err
		}
	default:
		return a, usage
	}
	return a, nil
}

// cpDirection reads `cp` operands: exactly one is <id>:<path>.
func cpDirection(src, dst string) (up bool, id, remote, local string, err error) {
	split := func(s string) (string, string, bool) {
		i := strings.Index(s, ":")
		if i <= 0 || !strings.HasPrefix(s[i+1:], "/") {
			return "", "", false
		}
		return s[:i], s[i+1:], true
	}
	sid, sp, sok := split(src)
	did, dp, dok := split(dst)
	switch {
	case sok && !dok:
		return false, sid, sp, dst, nil
	case dok && !sok:
		return true, did, dp, src, nil
	}
	return false, "", "", "", errors.New("cp: exactly one side must be <sandbox id>:<absolute path>")
}

func runSandboxCmd(cfg config.Config, args []string) (int, error) {
	if len(args) >= 2 && args[1] == "signup" { // public routes: no api key yet
		return runSandboxSignup(cfg, args[2:])
	}
	a, err := parseSandboxArgs(args)
	if err != nil {
		return 1, err
	}
	if a.Sub == "ssh" { // local only: the pinned config, no server call
		return sandboxDo(context.Background(), nil, a, os.Stdin, os.Stdout, os.Stderr)
	}
	conn, err := sandboxConn(cfg, productLoginDir) // the project's, else the per-user sign-in (PD-CLI-LOGIN)
	if err != nil {
		return 1, fmt.Errorf("sandbox: %w", err)
	}
	if err := conn.Validate(); err != nil {
		return 1, fmt.Errorf("sandbox: %w", err)
	}
	c := &hosted.Client{Conn: conn, Retry: hosted.Retry503{Notify: capacityNotice(os.Stderr)}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return sandboxDo(ctx, c, a, os.Stdin, os.Stdout, os.Stderr)
}

// capacityNotice tells the user, on stderr, that the client is waiting out a full sandbox host
// (rysh-server's 503 + Retry-After, BG go-live S4).
func capacityNotice(w io.Writer) func(attempt, max int, wait time.Duration) {
	return func(attempt, max int, wait time.Duration) {
		fmt.Fprintf(w, "no sandbox host has room right now; trying again in %v (retry %d of %d)\n", wait, attempt, max)
	}
}

// sandboxEventsPause is the pause before an events stream is reopened.
var sandboxEventsPause = 500 * time.Millisecond

// sandboxPollEvery and sandboxWaitMax bound waitSandboxUp (vars for tests).
var (
	sandboxPollEvery = 5 * time.Second
	sandboxWaitMax   = 10 * time.Minute
	// sandboxSessionWaitMax bounds the wait for the work session (SM-1 C-3).
	sandboxSessionWaitMax = 3 * time.Minute
)

// sandboxOpener opens a link in the local browser (a var for tests).
var sandboxOpener = openInBrowser

// waitSandboxUp waits on the server's state after a create or resume: until
// the sandbox runs, fails, or sandboxWaitMax passes (a dev boot takes ~2.5
// min). It prints a progress line now and then. A failed sandbox is an
// error; a timeout returns the sandbox as it is, with a line saying it may
// still come up and how to check.
func waitSandboxUp(ctx context.Context, c *hosted.Client, sb hosted.Sandbox, stderr io.Writer) (hosted.Sandbox, error) {
	start := time.Now()
	lastLine := time.Time{}
	for {
		switch sb.State {
		case "running":
			return sb, nil
		case "failed", "stopped", "deleted":
			msg := fmt.Sprintf("sandbox %s is %s", sb.ID, sb.State)
			if sb.Reason != "" {
				msg += ": " + sb.Reason
			}
			return sb, errors.New(msg)
		}
		waited := time.Since(start)
		if waited >= sandboxWaitMax {
			fmt.Fprintf(stderr, "sandbox %s is still %s after %s; it may still come up: check with rysh sandbox get %s\n",
				sb.ID, sb.State, sandboxWaitMax.Round(time.Second), sb.ID)
			return sb, nil
		}
		if lastLine.IsZero() || time.Since(lastLine) >= 30*time.Second {
			fmt.Fprintf(stderr, "waiting for sandbox %s to start (%s, %s so far)…\n", sb.ID, sb.State, waited.Round(time.Second))
			lastLine = time.Now()
		}
		select {
		case <-ctx.Done():
			return sb, ctx.Err()
		case <-time.After(sandboxPollEvery):
		}
		next, err := c.SandboxGet(ctx, sb.ID)
		if err != nil {
			fmt.Fprintf(stderr, "sandbox %s: could not read its state (%v); it may still come up: check with rysh sandbox get %s\n", sb.ID, err, sb.ID)
			return sb, nil
		}
		sb = next
	}
}

func printSandbox(w io.Writer, sb hosted.Sandbox, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(sb)
		fmt.Fprintln(w, string(b))
		return
	}
	line := fmt.Sprintf("%s  %-10s %-8s %s", sb.ID, sb.State, sb.Size, sb.Name)
	if sb.ClaudeSignin {
		line += "  claude sign-in: in guest"
	}
	fmt.Fprintln(w, line)
}

// sandboxDo runs one parsed command against c.
func sandboxDo(ctx context.Context, c *hosted.Client, a sandboxArgs, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	pane := func() (string, error) {
		if a.Pane != "" {
			return a.Pane, nil
		}
		ps, err := c.SandboxPanes(ctx, a.ID)
		if err != nil {
			return "", err
		}
		if len(ps) == 0 {
			return "", errors.New("the sandbox has no pane yet")
		}
		return ps[0].ID, nil
	}
	switch a.Sub {
	case "create":
		o := hosted.SandboxCreateOptions{Name: a.Name, Size: a.Size, FromSnapshot: a.Snapshot, Environment: a.Environment}
		if a.ClaudeSignin { // the server requires the claude agent with it
			o.ClaudeSignin, o.Agents = true, []string{"claude"}
		}
		if err := sandboxCreateEnv(&o, a, os.LookupEnv); err != nil {
			return 1, err
		}
		if a.SSHKey != "" {
			b, err := os.ReadFile(a.SSHKey)
			if err != nil {
				return 1, err
			}
			if strings.Contains(string(b), "PRIVATE KEY") {
				return 1, errors.New("--ssh-key must be a PUBLIC key file (.pub)")
			}
			o.SSHPublicKey = strings.TrimSpace(string(b))
		}
		var kp hosted.KeyPair
		if a.SSH {
			k, err := hosted.NewKeyPair()
			if err != nil {
				return 1, err
			}
			kp, o.SSHPublicKey = k, k.Public
		}
		sb, err := c.SandboxCreate(ctx, o)
		if errors.Is(err, hosted.ErrStillBooting) {
			err = nil // the server is still starting it: wait on its state below
		}
		if err != nil {
			return 1, err
		}
		if sb, err = waitSandboxUp(ctx, c, sb, stderr); err != nil {
			return 1, err
		}
		if sb.State != "running" {
			return 1, nil // waitSandboxUp said why on stderr
		}
		if a.SSH {
			if sb.SSH == nil {
				return 1, errors.New("the server returned no ssh endpoint for the sandbox")
			}
			run := hosted.Run{ID: sb.ID, WorkspaceID: c.WorkspaceID, Name: sb.Name, State: sb.State, Host: sb.SSH.Host, Port: sb.SSH.Port, HostKey: sb.SSH.HostKey}
			if _, err := sandboxStore().SaveAs(run, kp, sb.SSH.User); err != nil {
				return 1, fmt.Errorf("sandbox %s was created but its ssh key could not be saved: %w", sb.ID, err)
			}
		}
		openURL := ""
		var up bool
		if sb, up = waitWorkSession(ctx, c, sb, stderr); up {
			openURL = sandboxOpenURL(c, sb.ID)
		}
		if a.JSON {
			b, _ := json.Marshal(struct {
				hosted.Sandbox
				OpenURL string `json:"open_url"`
			}{sb, openURL})
			fmt.Fprintln(stdout, string(b))
		} else {
			printSandbox(stdout, sb, false)
			if openURL != "" {
				fmt.Fprintf(stdout, "Open it from your phone: the rysh app or rysh.ai, My sessions (signed in as you).\nLink: %s\n", openURL)
			}
		}
		if a.ClaudeSignin && !a.JSON {
			fmt.Fprint(stderr, claudeSigninSteps(sb.ID, a.SSH || a.SSHKey != ""))
		}
	case "list":
		l, err := c.SandboxListDeleted(ctx, a.IncludeDeleted)
		if err != nil {
			return 1, err
		}
		for _, sb := range l {
			printSandbox(stdout, sb, a.JSON)
			if !a.JSON && sb.State == "suspended" {
				fmt.Fprintln(stderr, asleepLine(sb.ID))
			}
		}
	case "get", "stop", "resume", "delete":
		f := map[string]func(context.Context, string) (hosted.Sandbox, error){
			"get": c.SandboxGet, "stop": c.SandboxStop, "delete": c.SandboxDelete,
			"resume": func(ctx context.Context, id string) (hosted.Sandbox, error) {
				o := hosted.SandboxResumeOptions{Environment: a.Environment, EnvironmentVersion: a.Version}
				var err error
				if o.Env, o.Secrets, err = sandboxEnvSecrets(a, os.LookupEnv); err != nil {
					return hosted.Sandbox{}, err
				}
				return c.SandboxResumeWith(ctx, id, o)
			},
		}[a.Sub]
		sb, err := f(ctx, a.ID)
		if err != nil {
			return 1, err
		}
		if a.Sub == "resume" {
			if sb, err = waitSandboxUp(ctx, c, sb, stderr); err != nil {
				return 1, err
			}
			if sb.State != "running" {
				return 1, nil
			}
			sb, _ = waitWorkSession(ctx, c, sb, stderr)
		}
		printSandbox(stdout, sb, a.JSON)
		if a.Sub == "get" && !a.JSON && sb.State == "suspended" {
			fmt.Fprintln(stderr, asleepLine(sb.ID))
		}
	case "open":
		return sandboxOpen(ctx, c, a, stdout, stderr)
	case "exec":
		r := hosted.SandboxExecRequest{Argv: a.Argv, Cwd: a.Cwd, TimeoutSeconds: a.Timeout}
		if a.Stdin {
			b, err := io.ReadAll(io.LimitReader(stdin, 1<<20+1))
			if err != nil || len(b) > 1<<20 {
				return 1, errors.New("exec: stdin is unreadable or over 1 MiB")
			}
			r.Stdin = string(b)
		}
		res, err := c.SandboxExec(ctx, a.ID, r)
		if err != nil {
			return 1, err
		}
		fmt.Fprint(stdout, res.Stdout)
		fmt.Fprint(stderr, res.Stderr)
		if res.Truncated {
			fmt.Fprintln(stderr, "rysh sandbox exec: output truncated at 1 MiB")
		}
		return res.ExitCode, nil
	case "cp":
		up, id, remote, local, _ := cpDirection(a.Src, a.Dst)
		if up {
			b, err := os.ReadFile(local)
			if err != nil {
				return 1, err
			}
			return boolCode(c.SandboxPutFile(ctx, id, remote, b))
		}
		b, err := c.SandboxGetFile(ctx, id, remote)
		if err != nil {
			return 1, err
		}
		return boolCode(os.WriteFile(local, b, 0o600))
	case "prompt":
		p, err := pane()
		if err != nil {
			return 1, err
		}
		res, err := c.SandboxPrompt(ctx, a.ID, p, a.Text, a.Wait)
		if err != nil {
			return 1, err
		}
		fmt.Fprintln(stdout, res.Output)
		if res.Status != "done" {
			fmt.Fprintf(stderr, "rysh sandbox prompt: %s %s\n", res.Status, res.Detail)
			return 1, nil
		}
	case "steer", "interrupt":
		ps, err := c.SandboxPanes(ctx, a.ID)
		if err != nil {
			return 1, err
		}
		p, err := agentPane(ps, a.Pane)
		if err != nil {
			return 1, err
		}
		if a.Sub == "steer" {
			err = c.SandboxSteer(ctx, a.ID, p.ID, a.Text)
		} else {
			err = c.SandboxInterrupt(ctx, a.ID, p.ID)
		}
		if err != nil {
			return 1, err
		}
		prog := progBase(p.Program)
		if prog == "" {
			prog = "unknown program"
		}
		fmt.Fprintf(stdout, "%s: sent to %s (pane %s)\n", a.Sub, prog, p.ID)
	case "ssh":
		_, p, err := sandboxStore().Load(a.ID)
		if err != nil {
			return 1, fmt.Errorf("no saved ssh key for sandbox %s (create it with --ssh): %w", a.ID, err)
		}
		argv := []string{"ssh", "-F", p.SSHConfig, hosted.Alias(a.ID)}
		if len(a.Argv) > 0 {
			argv = append(append(argv, "--"), a.Argv...)
		}
		return sandboxRunSSH(argv)
	case "share", "unshare", "shares":
		return sandboxShareDo(ctx, c, a, stdout, stderr)
	case "port":
		switch a.PortOp {
		case "ls":
			ps, err := c.SandboxPorts(ctx, a.ID)
			if err != nil {
				return 1, err
			}
			for _, p := range ps {
				state := "private"
				if p.Public {
					state = "public"
				}
				fmt.Fprintf(stdout, "%d\t%s\n", p.Port, state)
			}
		case "public":
			if _, err := c.SandboxSetPortPublic(ctx, a.ID, a.Port, a.Public); err != nil {
				return 1, err
			}
		case "url":
			u, err := c.SandboxPortURL(ctx, a.ID, a.Port)
			if err != nil {
				return 1, err
			}
			fmt.Fprintln(stdout, u.URL)
			fmt.Fprintf(stderr, "rysh sandbox port: the url works until %s\n", u.ExpiresAt.Local().Format("15:04"))
		}
	case "ai":
		blocked, err := c.SandboxSetAIAccess(ctx, a.ID, a.AIOp == "block")
		if err != nil {
			return 1, err
		}
		state := "allowed"
		if blocked {
			state = "blocked"
		}
		fmt.Fprintf(stdout, "%s\tai access %s\n", a.ID, state)
	case "desktop":
		mode := "watch"
		if a.Control {
			mode = "control"
		}
		u, err := c.SandboxDesktopURL(ctx, a.ID, mode)
		if err != nil {
			return 1, err
		}
		fmt.Fprintln(stdout, u)
		fmt.Fprintln(stderr, "rysh sandbox desktop: open it in a browser; the link works once and expires")
	case "fork":
		forks, err := c.SandboxFork(ctx, a.ID, a.Count, "")
		if err != nil {
			return 1, err
		}
		for _, sb := range forks {
			printSandbox(stdout, sb, a.JSON)
		}
	case "env":
		switch a.EnvOp {
		case "ls":
			l, err := c.SandboxEnvironments(ctx)
			if err != nil {
				return 1, err
			}
			for _, e := range l {
				fmt.Fprintf(stdout, "%s  v%d  %d var(s), %d secret name(s)\n", e.Name, e.Version, len(e.Vars), len(e.Secrets))
			}
		case "get":
			e, err := c.SandboxEnvironment(ctx, a.Name, a.Version)
			if err != nil {
				return 1, err
			}
			b, _ := json.MarshalIndent(e, "", "  ")
			fmt.Fprintln(stdout, string(b))
		case "put":
			body, err := os.ReadFile(a.Src)
			if err != nil {
				return 1, err
			}
			e, err := c.SandboxEnvironmentPut(ctx, a.Name, body)
			if err != nil {
				return 1, err
			}
			fmt.Fprintf(stdout, "%s  v%d saved\n", e.Name, e.Version)
		case "rm":
			return boolCode(c.SandboxEnvironmentDelete(ctx, a.Name))
		}
	case "snapshot":
		switch a.SnapOp {
		case "create":
			sn, err := c.SandboxSnapshot(ctx, a.ID, a.Name)
			if err != nil {
				return 1, err
			}
			fmt.Fprintf(stdout, "%s  %s  (from %s)\n", sn.ID, sn.Name, sn.SourceSandboxID)
		case "ls":
			l, err := c.SandboxSnapshots(ctx)
			if err != nil {
				return 1, err
			}
			for _, sn := range l {
				fmt.Fprintf(stdout, "%s  %s  (from %s)\n", sn.ID, sn.Name, sn.SourceSandboxID)
			}
		case "rm":
			return boolCode(c.SandboxDeleteSnapshot(ctx, a.Snapshot))
		}
	case "screenshot":
		png, err := c.SandboxScreenshot(ctx, a.ID)
		if err != nil {
			return 1, err
		}
		return boolCode(os.WriteFile(a.Dst, png, 0o600))
	case "events":
		// The server ends a stream every 5 min with "reconnect" (or just
		// closes it): open a new one, as hosted/runci.go does, until ctx ends
		// or an "end" event says the sandbox has no more to tell.
		for ctx.Err() == nil {
			sawEnd := false
			err := c.SandboxEvents(ctx, a.ID, func(e hosted.Event) error {
				switch e.Name {
				case "reconnect":
					return nil
				case "end":
					sawEnd = true
				}
				fmt.Fprintf(stdout, "%s %s\n", e.Name, e.Data)
				return nil
			})
			if ctx.Err() != nil {
				break
			}
			if err != nil {
				return 1, err
			}
			if sawEnd {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(sandboxEventsPause):
			}
		}
	}
	return 0, nil
}

// AGT (out/agt-design.md): steer and interrupt act on an agent CLI, never on a
// shell, where steer's text would run as a command. The pane's program
// (hosted Pane.Program) decides; a server too old to send one is let through
// and the receipt says the program is unknown. Without --pane, the first pane
// that is not a shell is taken.
var sandboxShells = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "fish": true, "dash": true, "ksh": true,
	"tcsh": true, "csh": true, "nu": true, "pwsh": true, "login": true,
}

func progBase(program string) string {
	if strings.TrimSpace(program) == "" {
		return ""
	}
	return strings.TrimPrefix(filepath.Base(strings.TrimSpace(program)), "-")
}

func agentPane(ps []hosted.Pane, want string) (hosted.Pane, error) {
	for _, p := range ps {
		if want != "" && p.ID != want {
			continue
		}
		if prog := progBase(p.Program); sandboxShells[prog] {
			if want == "" {
				continue
			}
			return hosted.Pane{}, fmt.Errorf("pane %s runs %s, not an agent; nothing was sent (use rysh sandbox exec for shell commands)", p.ID, prog)
		}
		return p, nil
	}
	if want != "" {
		return hosted.Pane{}, fmt.Errorf("the sandbox has no pane %s", want)
	}
	return hosted.Pane{}, errors.New("the sandbox has no agent pane yet")
}

// sandboxStore keeps each sandbox's ssh key and pinned host key
// (RYSH_SANDBOX_DIR, default ~/.rysh/sandboxes).
func sandboxStore() hosted.Store {
	if d := os.Getenv("RYSH_SANDBOX_DIR"); d != "" {
		return hosted.Store{Dir: d}
	}
	home, _ := os.UserHomeDir()
	return hosted.Store{Dir: filepath.Join(home, ".rysh", "sandboxes")}
}

// sandboxRunSSH runs ssh with the terminal attached (tests replace it).
var sandboxRunSSH = execSSH

func execSSH(argv []string) (int, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func boolCode(err error) (int, error) {
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// sandboxCreateEnv fills a create's variables, secrets and egress. A secret's
// value comes from the environment variable of the same name (never argv, so
// it stays out of shell history and process lists); unset is an error.
func sandboxCreateEnv(o *hosted.SandboxCreateOptions, a sandboxArgs, lookup func(string) (string, bool)) error {
	var err error
	if o.Env, o.Secrets, err = sandboxEnvSecrets(a, lookup); err != nil {
		return err
	}
	if len(a.Allow) > 0 {
		o.Egress = &hosted.SandboxEgress{Mode: "allowlist"}
		for _, s := range a.Allow {
			r, _ := parseAllow(s) // checked at parse
			o.Egress.Rules = append(o.Egress.Rules, r)
		}
	}
	return nil
}

// sandboxEnvSecrets reads --env and --secret (create and resume). A secret's
// value comes from the environment variable of its name, never from argv.
func sandboxEnvSecrets(a sandboxArgs, lookup func(string) (string, bool)) (map[string]string, []hosted.SandboxSecret, error) {
	var env map[string]string
	var secrets []hosted.SandboxSecret
	for _, kv := range a.EnvVars {
		k, v, _ := strings.Cut(kv, "=")
		if env == nil {
			env = map[string]string{}
		}
		env[k] = v
	}
	for _, s := range a.SecretNames {
		name, path, _ := strings.Cut(s, ":")
		v, ok := lookup(name)
		if !ok {
			return nil, nil, fmt.Errorf("--secret %s: the environment variable %s is not set (rysh reads the value from it)", name, name)
		}
		secrets = append(secrets, hosted.SandboxSecret{Name: name, Value: v, Path: path})
	}
	return env, secrets, nil
}

// claudeSigninSteps is what create prints (stderr) for a --claude-signin
// sandbox (C1-SUB). The customer signs in with claude's own /login inside the
// sandbox; rysh never takes the credential, so there is nothing to pass here.
func claudeSigninSteps(id string, ssh bool) string {
	route := "  1. rysh sandbox ssh " + id + "   (ssh is end to end: the sign-in goes straight to the sandbox)\n"
	if !ssh {
		route = "  1. open the sandbox's terminal in the web app (this sandbox has no ssh key; create with --ssh to sign in over ssh)\n"
	}
	return "claude sign-in: in guest. Sign in to Claude Code inside the sandbox yourself:\n" + route +
		"  2. run claude, then /login, and finish Anthropic's sign-in there\n" +
		"rysh never reads, copies or stores the sign-in. Sign in before you share anything from the sandbox.\n"
}
