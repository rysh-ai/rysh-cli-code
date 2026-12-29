// SPDX-License-Identifier: Apache-2.0

package main

// `rysh sandbox signup` (rr-order-154 C13, cli half): an agent gets its own
// workspace and a sandbox-ci key, confirmed by a person.
//
//	rysh sandbox signup --email <addr> --agent-name <name> [--server <url>] [--no-wait] [--json]
//	rysh sandbox signup --poll <signup-id> [--json]
//
// The server mails <addr> a link; the person signs in with that address and
// clicks Confirm. Meanwhile this command polls at the server's interval. The
// key comes back once: it is written owner-only to
// <sandbox dir>/agent-signup/<workspace>.key and shown on stdout only with
// --json (where the agent reads it). The poll secret lives in
// <sandbox dir>/agent-signup/<signup-id>.json (owner-only) until the key is
// collected; it is never printed or put in argv.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/productlogin"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

const signupUsage = `usage: rysh sandbox signup --email <addr> --agent-name <name> [--server <url>] [--no-wait] [--json]
       rysh sandbox signup --poll <signup-id> [--json]`

type signupArgs struct {
	Email, AgentName, Server, Poll string
	NoWait, JSON                   bool
}

var signupIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func parseSignupArgs(args []string) (signupArgs, error) {
	usage := errors.New(progname.Rewrite(signupUsage))
	var a signupArgs
	rest := args
	rest, a.Email = extractStringFlag(rest, "--email")
	rest, a.AgentName = extractStringFlag(rest, "--agent-name")
	rest, a.Server = extractStringFlag(rest, "--server")
	rest, a.Poll = extractStringFlag(rest, "--poll")
	rest, a.NoWait = extractBoolFlag(rest, "--no-wait")
	rest, a.JSON = extractBoolFlag(rest, "--json")
	if len(rest) != 0 {
		return a, usage
	}
	if a.Poll != "" {
		if a.Email != "" || a.AgentName != "" || a.Server != "" || !signupIDRe.MatchString(a.Poll) {
			return a, usage
		}
		return a, nil
	}
	if a.Email == "" || a.AgentName == "" {
		return a, usage
	}
	return a, nil
}

// signupState is the pending sign-up kept between --no-wait and --poll.
type signupState struct {
	Server     string    `json:"server"`
	SignupID   string    `json:"signup_id"`
	PollSecret string    `json:"poll_secret"`
	Interval   int       `json:"interval"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func signupDir() string { return filepath.Join(sandboxStore().Dir, "agent-signup") }

// writeOwnerOnly replaces path atomically with mode 0600.
func writeOwnerOnly(path string, data []byte) error {
	if err := privfile.MkdirAllOwnerOnly(filepath.Dir(path)); err != nil {
		return err
	}
	return privfile.WriteFile(path, data)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func runSandboxSignup(cfg config.Config, args []string) (int, error) {
	a, err := parseSignupArgs(args)
	if err != nil {
		return 1, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	loginDir, err := productLoginDir()
	if err != nil {
		loginDir = ""
	}
	return sandboxSignup(ctx, a, cfg.Upstream.URL, loginDir, nil, sleepCtx, os.Stdout, os.Stderr)
}

// sandboxSignup runs one sign-up (or resumes one with --poll). defaultServer
// is upstream.url; loginDir is this binary's per-user sign-in ("" leaves it
// alone); sleep waits between polls (tests replace it).
func sandboxSignup(ctx context.Context, a signupArgs, defaultServer, loginDir string, hc *http.Client, sleep func(context.Context, time.Duration) error, stdout, stderr io.Writer) (int, error) {
	var st signupState
	statePath := ""
	if a.Poll != "" {
		statePath = filepath.Join(signupDir(), a.Poll+".json")
		b, err := os.ReadFile(statePath)
		if err != nil {
			return 1, fmt.Errorf("no pending sign-up %s on this machine", a.Poll)
		}
		if err := json.Unmarshal(b, &st); err != nil || st.PollSecret == "" || st.Server == "" {
			return 1, fmt.Errorf("the pending sign-up file %s is damaged", statePath)
		}
	} else {
		server := a.Server
		if server == "" {
			server = defaultServer
		}
		if server == "" && loginDir != "" {
			if l, err := productlogin.Load(loginDir); err == nil {
				server = l.URL
			}
		}
		if server == "" {
			return 1, errors.New(progname.Rewrite("sandbox signup: no server (pass --server <url>, or run rysh login first)"))
		}
		p, err := hosted.AgentSignup(ctx, hc, server, a.Email, a.AgentName)
		if err != nil {
			return 1, fmt.Errorf("sandbox signup: %w", err)
		}
		st = signupState{Server: server, SignupID: p.SignupID, PollSecret: p.PollSecret, Interval: p.Interval, ExpiresAt: p.ExpiresAt}
		statePath = filepath.Join(signupDir(), p.SignupID+".json")
		if !signupIDRe.MatchString(p.SignupID) {
			return 1, errors.New("sandbox signup: the server sent an unusable sign-up id")
		}
		b, _ := json.Marshal(st)
		if err := writeOwnerOnly(statePath, b); err != nil {
			return 1, fmt.Errorf("sandbox signup: save the pending sign-up: %w", err)
		}
		fmt.Fprintf(stderr, "A confirmation link was mailed to %s. The person must open it, signed in with that address, and click Confirm", a.Email)
		if !p.ExpiresAt.IsZero() {
			fmt.Fprintf(stderr, " before %s", p.ExpiresAt.Local().Format("15:04 MST"))
		}
		fmt.Fprintln(stderr, ".")
		if a.NoWait {
			if a.JSON {
				b, _ := json.Marshal(map[string]any{"status": "pending", "signup_id": st.SignupID, "expires_at": st.ExpiresAt})
				fmt.Fprintln(stdout, string(b))
			} else {
				fmt.Fprintf(stdout, "pending: collect the key later with %s sandbox signup --poll %s\n", progname.Name(), st.SignupID)
			}
			return 0, nil
		}
	}
	interval := time.Duration(st.Interval) * time.Second
	if interval < 5*time.Second {
		interval = 5 * time.Second
	}
	for first := true; ; first = false {
		if !first || a.Poll == "" {
			if err := sleep(ctx, interval); err != nil {
				return 1, fmt.Errorf("sandbox signup: stopped; resume with %s sandbox signup --poll %s", progname.Name(), st.SignupID)
			}
		}
		s, err := hosted.PollAgentSignup(ctx, hc, st.Server, st.SignupID, st.PollSecret)
		switch {
		case errors.Is(err, hosted.ErrSignupSlowDown):
			interval += 5 * time.Second
			continue
		case errors.Is(err, hosted.ErrSignupExpired), errors.Is(err, hosted.ErrSignupNotFound):
			_ = os.Remove(statePath)
			return 1, fmt.Errorf("sandbox signup: %w", err)
		case err != nil:
			return 1, fmt.Errorf("sandbox signup: %w", err)
		}
		switch s.Status {
		case "pending":
			if a.NoWait {
				fmt.Fprintln(stdout, "pending: not confirmed yet")
				return 0, nil
			}
			continue
		case "delivered":
			_ = os.Remove(statePath)
			return 1, errors.New("sandbox signup: the key was already delivered (it is shown once); the workspace owner can make a new one")
		case "complete":
			return signupComplete(s, st, statePath, loginDir, a.JSON, stdout)
		default:
			return 1, fmt.Errorf("sandbox signup: unexpected status %q", s.Status)
		}
	}
}

// signupComplete saves the key and, when this computer has no sign-in yet
// under loginDir, makes the new workspace its sign-in (as rysh login would),
// so rysh sandbox works at once. An existing sign-in is never replaced.
func signupComplete(s hosted.AgentSignupStatus, st signupState, statePath, loginDir string, asJSON bool, stdout io.Writer) (int, error) {
	if s.APIKey == "" || !signupIDRe.MatchString(s.WorkspaceID) {
		return 1, errors.New("sandbox signup: the server marked the sign-up complete without a usable key")
	}
	keyPath := filepath.Join(signupDir(), s.WorkspaceID+".key")
	if err := writeOwnerOnly(keyPath, []byte(s.APIKey+"\n")); err != nil {
		// The key is shown once: keep it on stdout rather than lose it.
		fmt.Fprintf(stdout, "could not save the key (%v); it is shown once, here:\n%s\n", err, s.APIKey)
		return 1, errors.New("sandbox signup: save the key")
	}
	_ = os.Remove(statePath)
	signedIn, kept := false, false
	var saveErr error
	if loginDir != "" {
		switch _, err := productlogin.Load(loginDir); {
		case errors.Is(err, productlogin.ErrNone):
			saveErr = productlogin.Save(loginDir, productlogin.Login{URL: st.Server, WorkspaceID: s.WorkspaceID, APIKey: s.APIKey})
			signedIn = saveErr == nil
		default:
			kept = true
		}
	}
	if asJSON {
		m := map[string]any{
			"status": "complete", "server": st.Server, "workspace_id": s.WorkspaceID, "key_preset": s.KeyPreset,
			"api_key": s.APIKey, "key_file": keyPath, "trial_unit_seconds": s.TrialUnitSeconds,
		}
		if signedIn {
			m["login_dir"] = loginDir
		}
		b, _ := json.Marshal(m)
		fmt.Fprintln(stdout, string(b))
		return 0, nil
	}
	fmt.Fprintf(stdout, "workspace %s (%s key)\n", s.WorkspaceID, s.KeyPreset)
	fmt.Fprintf(stdout, "key saved to %s (owner-only; it is shown once and not printed here)\n", keyPath)
	if s.TrialUnitSeconds > 0 {
		fmt.Fprintf(stdout, "trial credit: %d unit-seconds\n", s.TrialUnitSeconds)
	}
	// The paths are filled in after the rewrite, so a "rysh" in a path stays.
	switch {
	case signedIn:
		fmt.Fprintf(stdout, progname.Rewrite("signed in: saved as this computer's sign-in in %s (owner-only), so rysh sandbox works from any directory\n"), loginDir)
	case kept:
		fmt.Fprintf(stdout, "this computer already has a sign-in (%s); it is kept as it is\n", loginDir)
	case saveErr != nil:
		fmt.Fprintf(stdout, "could not save it as this computer's sign-in (%v)\n", saveErr)
	}
	return 0, nil
}
