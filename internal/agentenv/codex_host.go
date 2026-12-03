// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package agentenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// codex_host.go — N3-CX Codex (out/n3/N3-CX-codex-steer-design.md, root
// a88a0fedd). `##codex --steerable` types, behind codex's static scrub:
//
//	rysh codex-host --handoff <rysh-dir>/codex/<pane>.json -- codex …
//
// codex-host starts a supervisor (`rysh codex-host --serve`) in its own
// process group, holding the read end of a lease pipe on its stdin; the
// supervisor starts `codex app-server --listen unix://<rysh-dir>/codex/<pane>.sock`
// as its own child. Once the socket is up, codex-host passes the lease's write
// end across the exec, writes a one-use 0600 handoff {socket} for the daemon,
// and execs the TUI as `codex --remote unix://<socket> …`. The TUI holds the
// lease: when it ends, the supervisor sees EOF and stops the app-server it
// started (its own child and process group, by recorded pid). The socket's
// directory is the daemon's 0700 directory: the unix listener has no
// documented auth, so the directory is the boundary.
//
// The environment is the caller's, unchanged: codex is not verified for
// exec-clean's pattern scrub (ORDER-64), so it keeps the typed line's static
// one. Any failure runs plain codex: messages then reach it on its next turn.

// codexSocketWait bounds the wait for the app-server's socket.
var codexSocketWait = 15 * time.Second

// codexStopWait is how long the supervisor waits after SIGTERM before SIGKILL.
const codexStopWait = 3 * time.Second

// maxCodexSocketPath stays under the unix socket path limit (104 on macOS).
const maxCodexSocketPath = 100

// startCodexSupervisorFn starts the supervisor and takes ownership of lease
// (the read end): a test seam.
var startCodexSupervisorFn = startCodexSupervisor

// codexLeases are the lease write ends this process holds (after the exec the
// TUI holds them); tests close them.
var codexLeases struct {
	sync.Mutex
	f []*os.File
}

func closeCodexLeases() {
	codexLeases.Lock()
	defer codexLeases.Unlock()
	for _, f := range codexLeases.f {
		_ = f.Close()
	}
	codexLeases.f = nil
}

// CodexHostMain implements `rysh codex-host --handoff FILE -- codex …` and the
// supervisor `rysh codex-host --serve --sock SOCKET -- codex`.
func CodexHostMain(args, environ []string, stderr io.Writer, execFn ExecFunc) int {
	handoff, sock, serve := "", "", false
	for len(args) > 0 && args[0] != "--" {
		switch {
		case args[0] == "--handoff" && len(args) > 1:
			handoff, args = args[1], args[2:]
		case args[0] == "--sock" && len(args) > 1:
			sock, args = args[1], args[2:]
		case args[0] == "--serve":
			serve, args = true, args[1:]
		default:
			fmt.Fprintln(stderr, "usage: rysh codex-host --handoff <file> -- codex [args…]")
			return 2
		}
	}
	if len(args) < 2 || (serve && sock == "") || (!serve && handoff == "") {
		fmt.Fprintln(stderr, "usage: rysh codex-host --handoff <file> -- codex [args…]")
		return 2
	}
	args = args[1:]
	if serve {
		if err := codexServe(args[0], sock, os.Stdin, environ); err != nil {
			return 1
		}
		return 0
	}
	path, err := lookPath(args[0], environ)
	if err != nil {
		fmt.Fprintf(stderr, "codex-host: %v\n", err)
		return 127
	}
	run := func(argv []string) int {
		if err := execFn(path, argv, environ); err != nil {
			fmt.Fprintf(stderr, "codex-host: exec %s: %v\n", argv[0], err)
			return 126
		}
		return 0 // only reached by a test double
	}
	argv, err := startCodexForTUI(path, args, environ, handoff)
	if err != nil {
		fmt.Fprintf(stderr, "rysh: mid-turn delivery is off for this codex (%v)\n", err)
		return run(args)
	}
	return run(argv)
}

// startCodexForTUI starts the supervised app-server and returns the TUI argv.
func startCodexForTUI(path string, args, env []string, handoff string) ([]string, error) {
	if !strings.HasSuffix(handoff, ".json") {
		return nil, errors.New("the handoff is not a .json file")
	}
	if !privateOwnedDir(filepath.Dir(handoff)) {
		return nil, errors.New("the handoff directory is not private")
	}
	sock := strings.TrimSuffix(handoff, ".json") + ".sock"
	if len(sock) > maxCodexSocketPath {
		return nil, errors.New("the socket path is too long")
	}
	_ = os.Remove(handoff) // never leave a stale one for the daemon
	if fi, err := os.Lstat(sock); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, errors.New("the socket path is taken by something else")
		}
		_ = os.Remove(sock) // a stale socket from an earlier run
	}
	leaseR, leaseW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	if err := startCodexSupervisorFn(path, sock, leaseR, env); err != nil {
		_ = leaseR.Close()
		_ = leaseW.Close()
		return nil, errors.New("the app-server supervisor did not start")
	}
	fail := func(why string) ([]string, error) {
		_ = leaseW.Close() // EOF: the supervisor stops the app-server
		return nil, errors.New(why)
	}
	if !waitSocket(sock, codexSocketWait) {
		return fail("codex app-server did not open its socket")
	}
	// The lease passes first: the daemon must never learn of a server the TUI
	// will not hold.
	if err := keepAcrossExecFn(leaseW); err != nil {
		return fail("cannot pass the server lease to codex")
	}
	if err := writeCodexHandoff(handoff, sock); err != nil {
		return fail("cannot write the handoff for rysh")
	}
	codexLeases.Lock()
	codexLeases.f = append(codexLeases.f, leaseW)
	codexLeases.Unlock()
	return append([]string{args[0], "--remote", "unix://" + sock}, args[1:]...), nil
}

// startCodexSupervisor runs `rysh codex-host --serve` in its own process
// group with the lease on its stdin; it closes this process's copy of lease.
func startCodexSupervisor(codex, sock string, lease *os.File, env []string) error {
	defer lease.Close()
	bin := Binary()
	if bin == "" {
		return errors.New("no rysh binary")
	}
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devnull.Close()
	cmd := exec.Command(bin, "codex-host", "--serve", "--sock", sock, "--", codex)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = lease, devnull, devnull
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// codexServe is the supervisor: it starts the app-server as its own child in
// its own process group, and stops that group when the lease ends.
func codexServe(codex, sock string, lease io.Reader, env []string) error {
	devnull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer devnull.Close()
	cmd := exec.Command(codex, "app-server", "--listen", "unix://"+sock)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, devnull, devnull
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	pid := cmd.Process.Pid // its own group: pgid == pid, the one we started
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, lease); close(ended) }()
	select {
	case <-exited:
	case <-ended:
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(codexStopWait):
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			<-exited
		}
	}
	if fi, err := os.Lstat(sock); err == nil && fi.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(sock)
	}
	return nil
}

// privateOwnedDir: a real directory, owned by this user, no group/other bits.
func privateOwnedDir(dir string) bool {
	fi, err := os.Lstat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}

func waitSocket(path string, timeout time.Duration) bool {
	for end := time.Now().Add(timeout); ; time.Sleep(25 * time.Millisecond) {
		if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// writeCodexHandoff writes {socket} 0600 under a temporary name and renames it
// into place, so the daemon never reads half a file.
func writeCodexHandoff(path, sock string) error {
	b, err := json.Marshal(map[string]string{"socket": sock})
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
