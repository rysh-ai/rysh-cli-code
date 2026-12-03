// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// N3-CX part 1 (out/n3/N3-CX-design.md): `exec-clean --agent opencode
// --opencode-server <handoff> -- opencode …` starts opencode's private server
// the way opencode's own --standalone does (anomalyco/opencode
// packages/cli/src/services/standalone.ts):
//
//	opencode serve --stdio --hostname 127.0.0.1 --port 0
//
// in this pane's environment (so its tools and model calls see the pane's
// PATH, proxy base URLs and identity), the password by env only, the first
// stdout line {"url":…}, and EOF on its stdin ends it (the ownership lease).
// The write end of that stdin is left open across the exec, so the TUI holds
// the lease: the server ends with it. The daemon learns the address and
// password from a one-use 0600 handoff file in its own 0700 directory, which
// it removes when it reads it. The TUI is exec'd with --server <url> and
// OPENCODE_PASSWORD; nothing secret is in argv or on the typed line.

// openCodeServerTimeout bounds the wait for the {url} line.
var openCodeServerTimeout = 15 * time.Second

// keepAcrossExecFn is keepAcrossExec (a test seam).
var keepAcrossExecFn = keepAcrossExec

// openCodeLeases are the lease write ends this process holds (after the exec
// the TUI holds them); tests close them.
var openCodeLeases struct {
	sync.Mutex
	f []*os.File
}

func closeOpenCodeLeases() {
	openCodeLeases.Lock()
	defer openCodeLeases.Unlock()
	for _, f := range openCodeLeases.f {
		_ = f.Close()
	}
	openCodeLeases.f = nil
}

// startOpenCodeForTUI starts the private server and returns the TUI's argv
// (--server <url> after the binary) and env (OPENCODE_PASSWORD set once).
func startOpenCodeForTUI(bin string, args, env []string, handoff string) ([]string, []string, error) {
	dir := filepath.Dir(handoff)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return nil, nil, errors.New("the handoff directory is not private")
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, nil, err
	}
	pw := base64.RawURLEncoding.EncodeToString(b)

	// stdout and stderr go to a private file, read for the first line and
	// unlinked; a pipe would close at the exec and break a later write.
	outPath := handoff + ".out"
	_ = os.Remove(outPath)
	out, err := os.OpenFile(outPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, nil, errors.New("cannot create the server output file")
	}
	defer func() { _ = out.Close(); _ = os.Remove(outPath) }()
	leaseR, leaseW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(bin, "serve", "--stdio", "--hostname", "127.0.0.1", "--port", "0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = leaseR, out, out
	cmd.Env = withOpenCodePassword(env, pw)
	if err := cmd.Start(); err != nil {
		_ = leaseR.Close()
		_ = leaseW.Close()
		return nil, nil, errors.New("opencode serve did not start")
	}
	_ = leaseR.Close()
	fail := func(why string) ([]string, []string, error) {
		_ = leaseW.Close() // EOF: the server ends
		return nil, nil, errors.New(why)
	}
	line, err := firstLine(outPath, openCodeServerTimeout)
	if err != nil {
		return fail("opencode serve did not print its address")
	}
	var hello struct {
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(line), &hello) != nil || hello.URL == "" {
		return fail("opencode serve did not print a {url} line")
	}
	u := strings.TrimRight(hello.URL, "/")
	if !loopbackHTTP(u) {
		return fail("opencode serve is not on a loopback http address")
	}
	// OC-2: the lease passes first. The daemon must never learn of a server
	// the TUI will not hold (always so on Windows): it would adopt one that
	// is ending, and later steer to a port another process may take.
	if err := keepAcrossExecFn(leaseW); err != nil {
		return fail("cannot pass the server lease to opencode")
	}
	if err := writeHandoff(handoff, u, pw); err != nil {
		return fail("cannot write the handoff for rysh")
	}
	openCodeLeases.Lock()
	openCodeLeases.f = append(openCodeLeases.f, leaseW)
	openCodeLeases.Unlock()
	tui := append([]string{args[0], "--server", u}, args[1:]...)
	return tui, withOpenCodePassword(env, pw), nil
}

// firstLine polls path for its first complete line.
func firstLine(path string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for {
		if f, err := os.Open(path); err == nil {
			l, rerr := bufio.NewReader(f).ReadString('\n')
			_ = f.Close()
			if rerr == nil {
				return strings.TrimSpace(l), nil
			}
		}
		if time.Now().After(deadline) {
			return "", errors.New("timeout")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// loopbackHTTP accepts only http://<loopback ip>:<port>: no name, no userinfo.
func loopbackHTTP(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Port() == "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// writeHandoff writes {url,password} 0600 under a temporary name and renames
// it into place, so the daemon never reads half a file.
func writeHandoff(path, u, pw string) error {
	b, err := json.Marshal(map[string]string{"url": u, "password": pw})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}
