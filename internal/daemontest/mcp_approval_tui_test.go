// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/rysh-ai/rysh-cli-code/internal/bus"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
	msgpkg "github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/tui"
)

// AW-L (design 067 T3-5b, security-lead ledger 1085/1087): an MCP write held
// by approval.always_gate and sent with wait_approval is answered by a human
// in the real TUI, against a real daemon and a real `rysh mcp serve` over
// stdio. y runs the write once; n runs nothing; in the smallest pane rysh
// opens the digest row is on screen; no answer times out and runs nothing
// (that case takes the full 120 s wait, so it runs only with
// RYSH_AWL_TIMEOUT=1). The approval pane does not take the focus by itself
// (a y typed into a shell must never approve), so the human focuses it with
// Ctrl+S then 1, leaves stack mode with ".", and answers.
func TestMCPApprovalWaitAnsweredInTheTUI(t *testing.T) {
	s := daemontest.Fresh(t)
	panes := splitPaneIDs(t, s)
	if len(panes) != 1 {
		t.Fatalf("a fresh session should have one pane, got %v", panes)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, ".rysh", "policy.yaml"),
		[]byte("approval:\n  always_gate: [\"mcp_send_input\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.MustSucceed(t, "##policy reload")

	ui := startAWLTUI(t, s)
	mcp := startAWLMCP(t, s)
	audit := filepath.Join(s.Dir, ".rysh", "sessions", s.Name, "mcp-audit.jsonl")
	out := t.TempDir()

	t.Run("y runs the write once", func(t *testing.T) {
		ui.send(tea.WindowSizeMsg{Width: 200, Height: 50})
		target := panes[0]
		input := "printf yes >> " + out + "/yes"
		args := awlArgs(t, target, input)
		reply := mcp.callAsync(t, "send_input", args)
		screen := ui.waitFor(t, "sha256=", 20*time.Second)
		t.Logf("screen with the approval pane (200x50):\n%s", screen)
		awlCheckDigest(t, screen, msgpkg.MCPGateDigest("send_input", target, args, input))
		ui.answer('y')
		r := awlReply(t, reply, 30*time.Second)
		if r.IsError {
			t.Fatalf("approved write refused: %s", r.Text)
		}
		awlWaitFile(t, filepath.Join(out, "yes"), "yes", 15*time.Second)
		ui.waitGone(t, "sha256=", 15*time.Second)
		if got := awlStatuses(t, audit); !strings.HasSuffix(got, "pending,approved") {
			t.Fatalf("audit statuses = %s, want ...pending,approved", got)
		}
	})

	t.Run("n in the smallest pane runs nothing and shows the digest", func(t *testing.T) {
		// 80x24 with the lane split twice below: three stacked-up panes in
		// one lane, each at rysh's pane height floor.
		ui.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		for i := 0; i < 2; i++ {
			ui.send(tea.KeyMsg{Type: tea.KeyCtrlP})
			time.Sleep(300 * time.Millisecond)
			ui.key('v')
			time.Sleep(3 * time.Second)
			ui.send(tea.KeyMsg{Type: tea.KeyEscape})
			time.Sleep(500 * time.Millisecond)
		}
		all := splitPaneIDs(t, s)
		if len(all) != 3 {
			t.Fatalf("two splits should give three panes, got %v", all)
		}
		target := all[len(all)-1] // the newest pane has the focus
		input := "printf no >> " + out + "/no"
		args := awlArgs(t, target, input)
		reply := mcp.callAsync(t, "send_input", args)
		screen := ui.waitFor(t, "sha256=", 20*time.Second)
		t.Logf("screen with the approval pane in the smallest pane (80x24, 3 panes in the lane):\n%s", screen)
		awlCheckDigest(t, screen, msgpkg.MCPGateDigest("send_input", target, args, input))
		ui.answer('n')
		r := awlReply(t, reply, 30*time.Second)
		if !r.IsError || !strings.Contains(r.Text, "denied") {
			t.Fatalf("denied write: isError=%v %q", r.IsError, r.Text)
		}
		time.Sleep(2 * time.Second)
		if _, err := os.Stat(filepath.Join(out, "no")); err == nil {
			t.Fatal("a denied write ran")
		}
		if got := awlStatuses(t, audit); !strings.HasSuffix(got, "pending,denied") {
			t.Fatalf("audit statuses = %s, want ...pending,denied", got)
		}
	})

	t.Run("no answer times out and runs nothing", func(t *testing.T) {
		if os.Getenv("RYSH_AWL_TIMEOUT") != "1" {
			t.Skip("takes the full 120 s wait; set RYSH_AWL_TIMEOUT=1")
		}
		ui.send(tea.WindowSizeMsg{Width: 200, Height: 50})
		target := panes[0]
		input := "printf late >> " + out + "/late"
		args := awlArgs(t, target, input)
		reply := mcp.callAsync(t, "send_input", args)
		ui.waitFor(t, "sha256=", 20*time.Second)
		r := awlReply(t, reply, 180*time.Second)
		if !r.IsError || !strings.Contains(r.Text, "no answer") {
			t.Fatalf("timed-out write: isError=%v %q", r.IsError, r.Text)
		}
		ui.waitGone(t, "sha256=", 15*time.Second)
		time.Sleep(2 * time.Second)
		if _, err := os.Stat(filepath.Join(out, "late")); err == nil {
			t.Fatal("a write nobody answered ran")
		}
		if got := awlStatuses(t, audit); !strings.HasSuffix(got, "pending,timeout") {
			t.Fatalf("audit statuses = %s, want ...pending,timeout", got)
		}
	})

	// NC-1 (security-lead ledger 1162): near the 1 KiB cap, in the smallest
	// pane, the text the MCP client wrote does not fit. The pane must say so
	// on screen, and the human must be able to reach its first rows: zoom
	// (Alt+P f) and Home show the shell line from its start.
	t.Run("near the cap the smallest pane marks the cut and the head is reachable", func(t *testing.T) {
		ui.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		time.Sleep(time.Second)
		all := splitPaneIDs(t, s)
		if len(all) != 3 {
			t.Fatalf("want the three panes of the earlier case, got %v", all)
		}
		target := all[len(all)-1]
		head := "printf cap >> " + out + "/cap # "
		pad := 990 - len(awlArgs(t, target, head)) // args just under the 1 KiB cap
		input := head + strings.Repeat("x", pad)
		args := awlArgs(t, target, input)
		if len(input) > 1000 || len(args) > 1000 {
			t.Fatalf("fixture over the cap: input %d, args %d bytes", len(input), len(args))
		}
		reply := mcp.callAsync(t, "send_input", args)
		screen := ui.waitFor(t, "y approve", 20*time.Second)
		t.Logf("screen at the cap in the smallest pane (80x24, 3 panes):\n%s", screen)
		if strings.Contains(screen, "shell:  printf cap") {
			t.Logf("the shell line's first row fits on screen as is")
		} else if !strings.Contains(screen, "more rows above") {
			t.Fatalf("the head of the write is off screen and nothing says so:\n%s", screen)
		}
		ui.send(tea.KeyMsg{Type: tea.KeyCtrlS})
		time.Sleep(300 * time.Millisecond)
		ui.key('1')
		time.Sleep(700 * time.Millisecond)
		ui.key('.')
		time.Sleep(300 * time.Millisecond)
		ui.send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}, Alt: true})
		time.Sleep(300 * time.Millisecond)
		ui.key('f')
		time.Sleep(time.Second)
		ui.send(tea.KeyMsg{Type: tea.KeyHome})
		top := ui.waitFor(t, `args:   {"input":"printf cap`, 10*time.Second)
		t.Logf("after Alt+P f and Home (the args row from its start):\n%s", top)
		var shell string
		for i := 0; i < 8 && shell == ""; i++ {
			if sc := ui.screen(); strings.Contains(sc, "shell:  printf cap") {
				shell = sc
				break
			}
			ui.send(tea.KeyMsg{Type: tea.KeyPgDown})
			time.Sleep(500 * time.Millisecond)
		}
		if shell == "" {
			t.Fatalf("PgDown from the top never showed the shell row from its start:\n%s", ui.screen())
		}
		t.Logf("after PgDown (the shell row from its start):\n%s", shell)
		ui.key('n')
		r := awlReply(t, reply, 30*time.Second)
		if !r.IsError || !strings.Contains(r.Text, "denied") {
			t.Fatalf("denied write at the cap: isError=%v %q", r.IsError, r.Text)
		}
		if _, err := os.Stat(filepath.Join(out, "cap")); err == nil {
			t.Fatal("a denied write ran")
		}
	})
}

// awlScreen keeps the TUI's last rendered view; the headless program has no
// renderer, so the wrapper renders after every update.
type awlScreen struct {
	m    tea.Model
	mu   *sync.Mutex
	view *string
}

func (a awlScreen) Init() tea.Cmd { return a.m.Init() }

func (a awlScreen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m, cmd := a.m.Update(msg)
	a.m = m
	v := m.View()
	a.mu.Lock()
	*a.view = v
	a.mu.Unlock()
	return a, cmd
}

func (a awlScreen) View() string { return a.m.View() }

type awlTUI struct {
	p    *tea.Program
	mu   sync.Mutex
	view string
	w, h int
}

var awlANSI = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07]*\x07`)

func (u *awlTUI) send(m tea.Msg) {
	if ws, ok := m.(tea.WindowSizeMsg); ok {
		u.mu.Lock()
		u.w, u.h = ws.Width, ws.Height
		u.mu.Unlock()
	}
	u.p.Send(m)
}

func (u *awlTUI) key(r rune) { u.p.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}) }

// screen is what the terminal shows: Bubble Tea's renderer keeps the bottom
// height rows of a taller view and cuts every line at the width
// (standard_renderer.go, v1.3.4), so a check on it is a check on what the
// human sees, not on rows that fall off the screen.
func (u *awlTUI) screen() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	rows := strings.Split(awlANSI.ReplaceAllString(u.view, ""), "\n")
	if u.h > 0 && len(rows) > u.h {
		rows = rows[len(rows)-u.h:]
	}
	for i, r := range rows {
		if rs := []rune(r); u.w > 0 && len(rs) > u.w {
			rows[i] = string(rs[:u.w])
		}
	}
	return strings.Join(rows, "\n")
}

// answer focuses the approval pane on top of the focused stack the way a
// human does (Ctrl+S, 1, "."), then presses the answer key.
func (u *awlTUI) answer(r rune) {
	u.send(tea.KeyMsg{Type: tea.KeyCtrlS})
	time.Sleep(300 * time.Millisecond)
	u.key('1')
	time.Sleep(700 * time.Millisecond)
	u.key('.')
	time.Sleep(300 * time.Millisecond)
	u.key(r)
}

func (u *awlTUI) waitFor(t *testing.T, want string, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if sc := u.screen(); strings.Contains(sc, want) {
			return sc
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the TUI never showed %q within %s; screen:\n%s", want, d, u.screen())
	return ""
}

func (u *awlTUI) waitGone(t *testing.T, want string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if !strings.Contains(u.screen(), want) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the approval pane stayed on screen after %s:\n%s", d, u.screen())
}

func startAWLTUI(t *testing.T, s *daemontest.Session) *awlTUI {
	t.Helper()
	cfg := config.LoadFrom(s.Config)
	st, err := session.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Get(s.Name)
	if err != nil {
		t.Fatal(err)
	}
	msgpkg.SetSessionPrefix(s.Name) // as `rysh attach` does
	b, err := bus.New(bus.Config{
		Mode: "external", URL: fmt.Sprintf("nats://127.0.0.1:%d", rec.NATSPort),
		SessionName: s.Name, Attach: true,
	})
	if err != nil {
		t.Fatalf("connect to the test session: %v", err)
	}
	t.Cleanup(b.Close)
	cfg.SessionName = s.Name
	model, err := tui.NewModel(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), b)
	if err != nil {
		t.Fatalf("tui.NewModel: %v", err)
	}
	u := &awlTUI{}
	u.p = tea.NewProgram(awlScreen{m: model, mu: &u.mu, view: &u.view},
		tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer())
	done := make(chan struct{})
	go func() { _, _ = u.p.Run(); close(done) }()
	t.Cleanup(func() { u.p.Quit(); <-done })
	u.send(tea.WindowSizeMsg{Width: 200, Height: 50})
	time.Sleep(2 * time.Second)
	return u
}

type awlResult struct {
	IsError bool
	Text    string
}

type awlMCP struct {
	in   io.WriteCloser
	mu   sync.Mutex
	next int
	wait map[int]chan awlResult
}

// startAWLMCP runs `rysh mcp serve --allow-write` over stdio against the test
// session, with no RYSH_* pane or session variable from the test's own shell.
func startAWLMCP(t *testing.T, s *daemontest.Session) *awlMCP {
	t.Helper()
	cmd := exec.Command(s.Bin, "--config", s.Config, "mcp", "serve", "--session", s.Name, "--allow-write")
	cmd.Dir = s.Dir
	cmd.Env = awlEnv()
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	outp, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	c := &awlMCP{in: in, next: 1, wait: map[int]chan awlResult{}}
	go func() {
		sc := bufio.NewScanner(outp)
		sc.Buffer(make([]byte, 1<<20), 8<<20)
		for sc.Scan() {
			var r struct {
				ID     *int `json:"id"`
				Result struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
					IsError bool `json:"isError"`
				} `json:"result"`
				Error *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(sc.Bytes(), &r) != nil || r.ID == nil {
				continue
			}
			res := awlResult{IsError: r.Result.IsError}
			for _, ct := range r.Result.Content {
				res.Text += ct.Text
			}
			if r.Error != nil {
				res = awlResult{IsError: true, Text: r.Error.Message}
			}
			c.mu.Lock()
			ch := c.wait[*r.ID]
			delete(c.wait, *r.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- res
			}
		}
	}()
	init := c.send(t, "initialize", json.RawMessage(`{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"awl","version":"0"}}`))
	if r := awlReply(t, init, 20*time.Second); r.IsError {
		t.Fatalf("initialize: %s", r.Text)
	}
	if _, err := io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *awlMCP) send(t *testing.T, method string, params json.RawMessage) <-chan awlResult {
	t.Helper()
	c.mu.Lock()
	id := c.next
	c.next++
	ch := make(chan awlResult, 1)
	c.wait[id] = ch
	c.mu.Unlock()
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.in.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	return ch
}

// callAsync sends tools/call with args exactly as given: those bytes are what
// the approval's digest names.
func (c *awlMCP) callAsync(t *testing.T, tool string, args json.RawMessage) <-chan awlResult {
	t.Helper()
	params := json.RawMessage(`{"name":"` + tool + `","arguments":` + string(args) + `}`)
	return c.send(t, "tools/call", params)
}

func awlArgs(t *testing.T, pane, input string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(map[string]any{"pane": pane, "input": input, "wait_approval": true})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func awlReply(t *testing.T, ch <-chan awlResult, d time.Duration) awlResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(d):
		t.Fatalf("no MCP answer within %s", d)
		return awlResult{}
	}
}

// awlCheckDigest finds the digest the pane shows (it may wrap across rows of
// a narrow pane, between border characters) and checks it names this call.
func awlCheckDigest(t *testing.T, screen, want string) {
	t.Helper()
	i := strings.Index(screen, "sha256=")
	hex := regexp.MustCompile(`[^0-9a-f]`).ReplaceAllString(strings.ReplaceAll(screen[i+len("sha256="):], "│", ""), "")
	if !strings.HasPrefix(hex, strings.TrimPrefix(want, "sha256=")) {
		t.Fatalf("the pane shows digest %.64s..., the call is %s", hex, want)
	}
}

func awlWaitFile(t *testing.T, path, want string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if string(b) != want {
				t.Fatalf("%s = %q, want %q (ran once)", path, b, want)
			}
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatalf("the approved write never ran (%s missing after %s)", path, d)
}

func awlStatuses(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var st []string
	for _, ln := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e struct {
			Status string `json:"status"`
		}
		if json.Unmarshal([]byte(ln), &e) == nil && e.Status != "" {
			st = append(st, e.Status)
		}
	}
	return strings.Join(st, ",")
}
