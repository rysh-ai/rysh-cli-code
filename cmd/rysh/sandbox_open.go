// SPDX-License-Identifier: Apache-2.0

package main

// SM-1 (design 149 §4): a sandbox's `work` rysh session, used from the phone
// through the server's FL-3 web view. The client only prints and opens a link
// built from the two ids; the page asks for the browser's own rysh.ai sign-in.
// Nothing here carries a key or a token.

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"os/exec"
	"runtime"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// sandboxOpenURL is the FL-3 page for sandbox id on the server c talks to:
// its scheme and host (never a user part), /fleet/, and the two ids. Only an
// https server, or an http one on a loopback host (a local dev server), gets
// a link; any other address gives "" (5b62aedb 16683).
func sandboxOpenURL(c *hosted.Client, id string) string {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return ""
		}
	default:
		return ""
	}
	return u.Scheme + "://" + u.Host + "/fleet/?ws=" + url.QueryEscape(c.WorkspaceID) + "&sandbox=" + url.QueryEscape(id)
}

// asleepLine is the one line for a suspended sandbox (C-5). The server gives
// no sleep times, so the line names none.
func asleepLine(id string) string {
	return fmt.Sprintf("sandbox %s is asleep; wake it with %s sandbox open %s --wake, or Wake in the phone app", id, progname.Name(), id)
}

// waitWorkSession waits, only when the server serves the sandbox's web view
// (web_relay), until its work session answers (work_session "up"; absent is
// not ready), at most sandboxSessionWaitMax. It reports whether the session
// is up; when it is not, it has said so on stderr: the sandbox is still usable.
func waitWorkSession(ctx context.Context, c *hosted.Client, sb hosted.Sandbox, stderr io.Writer) (hosted.Sandbox, bool) {
	start := time.Now()
	for sb.WebRelay {
		if sb.WorkSession == "up" {
			return sb, true
		}
		if time.Since(start) >= sandboxSessionWaitMax {
			break
		}
		select {
		case <-ctx.Done():
			return sb, false
		case <-time.After(sandboxPollEvery):
		}
		next, err := c.SandboxGet(ctx, sb.ID)
		if err != nil {
			break
		}
		sb = next
	}
	if sb.WebRelay {
		fmt.Fprintf(stderr, "sandbox %s: the sandbox is running but its rysh session is not answering yet; try %s sandbox open %s in a minute\n",
			sb.ID, progname.Name(), sb.ID)
	}
	return sb, false
}

// sandboxOpen is `sandbox open <id> [--wake] [--no-open]` (C-2): print the
// link and open it in the local browser. An asleep sandbox is refused with
// exit 3 unless --wake, which resumes it first (the resume route's own rules).
func sandboxOpen(ctx context.Context, c *hosted.Client, a sandboxArgs, stdout, stderr io.Writer) (int, error) {
	sb, err := c.SandboxGet(ctx, a.ID)
	if err != nil {
		return 1, err
	}
	if sb.State == "suspended" {
		if !a.Wake {
			fmt.Fprintln(stderr, asleepLine(sb.ID))
			return 3, nil
		}
		if sb, err = c.SandboxResumeWith(ctx, sb.ID, hosted.SandboxResumeOptions{}); err != nil {
			return 1, err
		}
		if sb, err = waitSandboxUp(ctx, c, sb, stderr); err != nil {
			return 1, err
		}
	}
	if sb.State != "running" {
		return 1, fmt.Errorf("sandbox %s is %s", sb.ID, sb.State)
	}
	if !sb.WebRelay {
		return 1, fmt.Errorf("sandbox %s: the server does not offer its web view to you, so it cannot be opened from the phone", sb.ID)
	}
	sb, ok := waitWorkSession(ctx, c, sb, stderr)
	if !ok {
		return 0, nil
	}
	link := sandboxOpenURL(c, sb.ID)
	if link == "" {
		return 1, fmt.Errorf("sandbox %s: no link can be made from the server address", sb.ID)
	}
	fmt.Fprintf(stdout, "Open it from your phone: the rysh app or rysh.ai, My sessions (signed in as you).\nLink: %s\n", link)
	if !a.NoOpen {
		if err := sandboxOpener(link); err != nil {
			fmt.Fprintf(stderr, "could not open a browser (%v); open the link above\n", err)
		}
	}
	return 0, nil
}

// sandboxOpenArgv is the argv that opens link in the browser on goos. The
// link is always one element: on windows `cmd /c start` would split it at
// '&', so it goes to the URL protocol handler directly (5b62aedb 16683).
func sandboxOpenArgv(goos, link string) []string {
	switch goos {
	case "darwin":
		return []string{"open", link}
	case "windows":
		return []string{"rundll32", "url.dll,FileProtocolHandler", link}
	default:
		return []string{"xdg-open", link}
	}
}

// openInBrowser starts the platform opener on link without a shell and
// without waiting for the browser.
func openInBrowser(link string) error {
	argv := sandboxOpenArgv(runtime.GOOS, link)
	cmd := exec.Command(argv[0], argv[1:]...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
