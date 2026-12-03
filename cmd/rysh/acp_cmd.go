// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/acp"
)

// runACPMain is `rysh acp [--] <command> [args…]` (T3-1): rysh's own ACP
// client (internal/acp) running one agent process in this pane. ##acp types it
// behind exec-clean --agent acp, so the agent inherits a scrubbed environment.
// Like exec-clean it loads no config, finds no daemon and writes no log.
//
// The agent gets its own process group, so Ctrl-C reaches rysh — which turns
// it into session/cancel — and not the agent. Its stderr is kept (the last
// acpStderrTail bytes) and shown, cleaned, only when the session fails.
func runACPMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: rysh acp [--] <agent command> [args…]   e.g. rysh acp kiro-cli acp")
		return 2
	}
	path, err := exec.LookPath(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "rysh acp: %s: %v\n", args[0], err)
		return 127
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "rysh acp: no working directory: %v\n", err)
		return 1
	}
	cmd := exec.Command(path, args[1:]...)
	cmd.Dir = cwd
	agentIn, err := cmd.StdinPipe()
	if err != nil {
		fmt.Fprintf(stderr, "rysh acp: %v\n", err)
		return 1
	}
	agentOut, err := cmd.StdoutPipe()
	if err != nil {
		fmt.Fprintf(stderr, "rysh acp: %v\n", err)
		return 1
	}
	tail := &tailBuffer{max: acpStderrTail}
	cmd.Stderr = tail
	acpOwnProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "rysh acp: %s: %v\n", args[0], err)
		return 1
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	user := make(chan string)
	go func() {
		defer close(user)
		sc := bufio.NewScanner(stdin)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			user <- sc.Text()
		}
	}()
	intr, stopIntr := acpInterrupts()
	defer stopIntr()

	runErr := acp.Run(context.Background(), acp.Config{
		AgentIn: agentIn, AgentOut: agentOut, User: user, Interrupt: intr,
		Out: stdout, Cwd: cwd, ClientVersion: version,
	})
	// Run closed the agent's stdin: give it a moment to leave, then stop the
	// one process this command started.
	var waitErr error
	select {
	case waitErr = <-waited:
	case <-time.After(3 * time.Second):
		_ = cmd.Process.Kill()
		waitErr = <-waited
	}
	if runErr != nil {
		fmt.Fprintf(stderr, "rysh acp: %s\n", acp.Clean(runErr.Error()))
		if t := tail.String(); t != "" {
			fmt.Fprintf(stderr, "rysh acp: the agent's last stderr:\n%s\n", acp.Clean(t))
		}
		if waitErr != nil {
			fmt.Fprintf(stderr, "rysh acp: the agent ended: %v\n", waitErr)
		}
		return 1
	}
	return 0
}

const acpStderrTail = 8 << 10

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = append(t.b[:0], t.b[over:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
