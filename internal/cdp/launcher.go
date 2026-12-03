// SPDX-License-Identifier: Apache-2.0

// Package cdp is a minimal Chrome DevTools Protocol client used by rysh's
// headless web mode: it launches a Chromium with --remote-debugging-port,
// attaches over the browser-level WebSocket (flat session mode), and executes
// browser_action requests (see actions.go) without needing the desktop app.
//
// Deliberately dependency-free beyond gorilla/websocket (already a rysh-cli
// dependency): rysh needs a dozen CDP methods, not a full protocol binding.
package cdp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// FindChromium locates a Chromium/Chrome binary: RYSH_CHROMIUM_PATH first,
// then PATH candidates, then platform install locations. Returns "" when
// nothing is found.
func FindChromium() string {
	if p := strings.TrimSpace(os.Getenv("RYSH_CHROMIUM_PATH")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "chrome", "brave-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "darwin":
		candidates = []string{
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	case "linux":
		candidates = []string{
			"/usr/bin/chromium", "/usr/bin/chromium-browser",
			"/usr/bin/google-chrome", "/usr/bin/google-chrome-stable",
			"/snap/bin/chromium",
		}
	}
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// LaunchOptions configures a browser launch.
type LaunchOptions struct {
	BinPath     string // Chromium binary ("" → FindChromium)
	UserDataDir string // profile directory (required — this is where auth persists)
	Headless    bool   // --headless=new when true; headed for interactive login
	URL         string // initial URL ("" → about:blank)
	// WaitTimeout bounds the wait for Chromium's "DevTools listening on"
	// line (0 → 20s). Cold starts on loaded machines — CI runners under
	// -race, several browsers launching at once — can exceed the default;
	// callers that can afford to wait longer pass a larger bound. The
	// caller's ctx still cancels earlier if it expires first.
	WaitTimeout time.Duration
	// OnStart, when set, is called with Chromium's pid as soon as it has
	// started. Tests only (LT-TO2: a test that times out asks whether the
	// process ever ran); nil in production.
	OnStart func(pid int)
	// OnDevToolsPort, when set, is called with the DevTools port as soon as
	// it is known, before the first page loads (design 120 S3b: the egress
	// proxy must know it to keep it out of the pane-port exception).
	OnDevToolsPort func(port int)
	// OnTimeout, when set, is called with Chromium's pid when the wait for
	// its DevTools line runs out (or ctx ends), just before it is killed.
	// Tests only (LT-TO5: the test takes its evidence while the child is
	// still alive); nil in production.
	OnTimeout func(pid int)
	// ProxyPort, when set, starts the browser behind the pane's egress proxy
	// on 127.0.0.1:ProxyPort (design 120 S3).
	ProxyPort int
}

// devtoolsWaitTimeout resolves the effective wait bound for the DevTools
// endpoint line. Split out for testing.
func devtoolsWaitTimeout(o LaunchOptions) time.Duration {
	if o.WaitTimeout > 0 {
		return o.WaitTimeout
	}
	return 20 * time.Second
}

// launchArgs builds the Chromium command line. Split out for testing.
func launchArgs(o LaunchOptions) []string {
	args := []string{
		"--remote-debugging-port=0", // Chromium picks a free port; parsed from stderr
		"--user-data-dir=" + o.UserDataDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-sync",
		"--disable-features=Translate,MediaRouter",
		"--window-size=1280,900",
		// No --remote-allow-origins (design 120 B-2): connect() dials without
		// an Origin header, so the loopback DevTools endpoint needs no
		// allow-list, and an upgrade that carries any Origin is refused.
	}
	if isThrowawayProfile(o.UserDataDir) {
		// A fresh profile asks the macOS keychain for a "Chrome Safe Storage"
		// key. From a pane that cannot reach the login keychain, that shows the
		// "A keychain cannot be found" dialog, once per test launch. A profile
		// in the temp dir is deleted afterwards, so it has nothing to protect.
		// Saved profiles keep the real keychain: their cookies were encrypted
		// with that key, and switching would log the user out.
		args = append(args, "--use-mock-keychain", "--password-store=basic")
	}
	if o.ProxyPort > 0 {
		// Design 120 S3: every request and WebRTC path through the pane's
		// egress proxy. <-loopback> drops Chromium's implicit loopback
		// bypass, so localhost goes through the proxy's own check too.
		args = append(args,
			fmt.Sprintf("--proxy-server=http://127.0.0.1:%d", o.ProxyPort),
			"--proxy-bypass-list=<-loopback>",
			"--disable-quic",
			"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
			"--dns-prefetch-disable",
		)
	}
	if o.Headless {
		args = append(args, "--headless=new", "--disable-gpu", "--hide-scrollbars", "--mute-audio")
		// Container/CI survival flags. Headless-only: a headed launch is a real
		// desktop session where both problems are absent, and where silently
		// dropping the sandbox would be indefensible. See sandbox.go.
		sbxArgs, _ := sandboxArgs(probeSandboxEnv())
		args = append(args, sbxArgs...)
	}
	// Always start at about:blank and navigate afterwards; see Launch. Passing
	// the target URL here instead is what made every CDP-injected key repeat
	// forever (F-46).
	return append(args, "about:blank")
}

// isThrowawayProfile reports whether dir sits inside the system temp dir
// (os.TempDir, symlinks resolved: on macOS /var is /private/var).
func isThrowawayProfile(dir string) bool {
	if dir == "" {
		return false
	}
	resolve := func(p string) string {
		abs, err := filepath.Abs(p)
		if err != nil {
			return ""
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			return r
		}
		// The profile dir may not exist yet: resolve its parent instead.
		if r, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
			return filepath.Join(r, filepath.Base(abs))
		}
		return abs
	}
	tmp, d := resolve(os.TempDir()), resolve(dir)
	if tmp == "" || d == "" {
		return false
	}
	rel, err := filepath.Rel(tmp, d)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// Launch starts Chromium and connects to its DevTools WebSocket. The caller
// owns the returned Browser and must Close it (which kills the process).
func Launch(ctx context.Context, o LaunchOptions) (*Browser, error) {
	bin := o.BinPath
	if bin == "" {
		bin = FindChromium()
	}
	if bin == "" {
		return nil, fmt.Errorf("no Chromium/Chrome binary found — install one or set RYSH_CHROMIUM_PATH")
	}
	if o.UserDataDir == "" {
		return nil, fmt.Errorf("UserDataDir is required (browser auth persists there)")
	}
	if err := os.MkdirAll(o.UserDataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create user data dir: %w", err)
	}
	if o.Headless {
		// Logged here rather than in launchArgs so it fires once per launch,
		// not once per call of a pure helper.
		if _, reason := sandboxArgs(probeSandboxEnv()); reason != "" {
			warnSandboxDisabled(reason)
		}
	}

	// SingletonLock race guard: a headless relaunch on the same profile
	// (##web headless on / ##auto web run --headless while an executor is
	// already up) races the previous Chromium's asynchronous shutdown — and
	// Chromium refuses to start on a locked user-data-dir. Wait for the
	// previous owner (identified by our pidfile) to exit, reaping it if its
	// shutdown wedges past the grace window. Also covers launching onto a
	// profile still held by an orphan from a crashed daemon.
	if o.Headless {
		waitProfileFree(ctx, o.UserDataDir, 8*time.Second)
	}

	cmd := exec.Command(bin, launchArgs(o)...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", filepath.Base(bin), err)
	}
	if o.OnStart != nil {
		o.OnStart(cmd.Process.Pid)
	}

	// Chromium prints "DevTools listening on ws://127.0.0.1:PORT/devtools/browser/UUID"
	// to stderr once the debugging endpoint is up.
	wsCh := make(chan string, 1)
	// gone closes when stderr reaches EOF before the DevTools line: Chromium
	// (and every helper holding its stderr) has exited, so waiting out the
	// full timeout would only hide the failure.
	gone := make(chan struct{})
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if idx := strings.Index(line, "DevTools listening on "); idx >= 0 {
				select {
				case wsCh <- strings.TrimSpace(line[idx+len("DevTools listening on "):]):
				default:
				}
				// Drain the remainder so Chromium never blocks on a full stderr pipe.
				for scanner.Scan() {
				}
				return
			}
		}
		close(gone)
	}()

	var wsURL string
	select {
	case wsURL = <-wsCh:
	case <-gone:
		killAndReap(cmd)
		return nil, fmt.Errorf("chromium exited before its DevTools endpoint came up (%s)", filepath.Base(bin))
	case <-time.After(devtoolsWaitTimeout(o)):
		onTimeout(o, cmd)
		killAndReap(cmd)
		return nil, fmt.Errorf("timed out waiting for Chromium DevTools endpoint (%v)", devtoolsWaitTimeout(o))
	case <-ctx.Done():
		onTimeout(o, cmd)
		killAndReap(cmd)
		return nil, ctx.Err()
	}

	b, err := connect(ctx, wsURL, cmd)
	if err != nil {
		_ = cmd.Process.Kill()
		return nil, err
	}
	b.devToolsPort = wsPort(wsURL)
	if o.OnDevToolsPort != nil {
		o.OnDevToolsPort(b.devToolsPort) // before the first page loads
	}
	if err := b.attachFirstPage(); err != nil {
		b.Close()
		return nil, err
	}
	// Design 120 B-1: the scheme intercept and download denial are on before
	// the first page loads; a browser without them is not handed out.
	if err := b.guardNavigation(); err != nil {
		b.Close()
		return nil, err
	}
	// Navigate AFTER attaching rather than passing the URL on the command line.
	//
	// F-46: a Chromium started with a URL argument auto-repeats every key that
	// CDP injects — one Input.dispatchKeyEvent pair produced an unbounded
	// ~400/second stream of keydown/keypress with no matching keyUp, forever,
	// while nothing further was dispatched. Measured on the same binary, same
	// flags, same page and the same dispatch code: launched AT a file:// URL,
	// 1241 events two seconds after ONE press; launched at about:blank and then
	// navigated, 3. The repeats carry code "NumpadDecimal" rather than the key
	// that was sent, which is how a stuck key was mistaken for a bad event
	// shape. Navigating here is also strictly better for observability — the
	// session is attached before the page loads, so nothing that happens during
	// load is missed.
	if o.URL != "" && o.URL != "about:blank" {
		if _, _, err := b.Do("navigate", json.RawMessage(`{"url":`+jsStr(o.URL)+`}`)); err != nil {
			b.Close()
			return nil, fmt.Errorf("navigate to %s: %w", o.URL, err)
		}
	}
	// Headless launches record their PID so SweepOrphanedHeadless can reap a
	// Chromium that outlives a force-killed daemon. Headed (login) launches
	// deliberately never write one — a sweep must not kill the user's window.
	if o.Headless {
		b.pidFileDir = o.UserDataDir
		writeHeadlessPidFile(o.UserDataDir, cmd.Process.Pid)
	}
	return b, nil
}

// onTimeout tells the OnTimeout hook the pid of a browser about to be killed.
func onTimeout(o LaunchOptions, cmd *exec.Cmd) {
	if o.OnTimeout != nil {
		o.OnTimeout(cmd.Process.Pid)
	}
}

// killAndReap kills a browser that never came up and reaps it, so a failed
// launch leaves no zombie and its profile is free for a retry.
func killAndReap(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
}

// LaunchInteractive starts a HEADED Chromium on the profile directory without
// attaching CDP — the interactive-login helper (`##web headless login`). The
// process is detached; the user logs in and closes the window, and the auth
// lands in the profile dir for subsequent headless runs.
func LaunchInteractive(userDataDir, url string) (int, error) {
	bin := FindChromium()
	if bin == "" {
		return 0, fmt.Errorf("no Chromium/Chrome binary found — install one or set RYSH_CHROMIUM_PATH")
	}
	if err := os.MkdirAll(userDataDir, 0o755); err != nil {
		return 0, err
	}
	if url == "" {
		url = "about:blank"
	}
	cmd := exec.Command(bin,
		"--user-data-dir="+userDataDir,
		"--no-first-run", "--no-default-browser-check", "--disable-sync",
		"--window-size=1280,900", url)
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid := cmd.Process.Pid
	go func() { _ = cmd.Wait() }() // reap; user closes the window when done
	return pid, nil
}
