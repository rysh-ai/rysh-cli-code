// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SC-C5b B1 (design out/surpass-c5-design.md; security-lead ledger 437, B
// accepted as designed): the server asks on this daemon's own literal subject
// ws.<ws>.pane_view.<daemon_id> for a read-only view of a pane, with the
// pane's current wait (notify_id) or its own open approval (request_id). The
// daemon answers only while that wait or approval is open now: at most 60
// lines of 200 runes, ANSI and control characters stripped, through the
// pane's secret redaction, at most once a second per pane. Nothing is ever
// typed into the pane on this path.

type viewRig struct {
	t       *testing.T
	local   *nats.Conn
	up      *nats.Conn
	mu      sync.Mutex
	now     time.Time
	screen  []string
	notify  map[string]string // pane -> current notify id
	approve map[string]string // pane -> open approval request id
	typed   int
	reads   int
}

func newViewRig(t *testing.T) *viewRig {
	r := &viewRig{t: t, local: newABLATestNATS(t), up: newABLATestNATS(t),
		now:     time.Date(2026, 11, 19, 20, 0, 0, 0, time.UTC),
		screen:  []string{"$ make deploy", "\x1b[31mDelete 3 files?\x1b[0m [y/n]"},
		notify:  map[string]string{"pane-a": "n-1"},
		approve: map[string]string{"pane-b": "r-1"}}
	// Any input to any pane would land here; the view path must send none.
	for _, verb := range []string{"rawinput", "input"} {
		sub, err := r.local.Subscribe(msg.T("pane", "*", verb), func(*nats.Msg) {
			r.mu.Lock()
			r.typed++
			r.mu.Unlock()
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	_ = r.local.Flush()
	v := &paneViewer{
		waitingNotify: func(pane, id string) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return id != "" && r.notify[pane] == id
		},
		waitingApproval: func(pane, id string) bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return id != "" && r.approve[pane] == id
		},
		screen: func(pane string) ([]string, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.reads++
			return append([]string(nil), r.screen...), nil
		},
		redact: func(s string) string { return strings.ReplaceAll(s, "sk-fake-c5b", "<redacted>") },
		now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.now
		},
	}
	run, err := startPaneViewRunner(r.up, "ws1", pwaDaemon, v)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(run.Stop)
	return r
}

func (r *viewRig) ask(body string) map[string]any {
	r.t.Helper()
	subject, _ := paneViewSubject("ws1", pwaDaemon)
	m, err := r.up.Request(subject, []byte(body), 2*time.Second)
	if err != nil {
		r.t.Fatalf("no answer: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(m.Data, &out); err != nil {
		r.t.Fatalf("answer %s: %v", m.Data, err)
	}
	return out
}

func (r *viewRig) tick(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func viewLines(t *testing.T, a map[string]any) []string {
	t.Helper()
	raw, ok := a["lines"].([]any)
	if !ok {
		t.Fatalf("no lines in %v", a)
	}
	out := make([]string, len(raw))
	for i, l := range raw {
		out[i], _ = l.(string)
	}
	return out
}

func TestPaneViewAnswersOnlyTheOpenWait(t *testing.T) {
	r := newViewRig(t)
	a := r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`)
	if a["pane_id"] != "pane-a" || a["waiting"] != true || a["error"] != nil {
		t.Fatalf("view of the open wait: %v", a)
	}
	if _, ok := a["ts"].(float64); !ok {
		t.Fatalf("no ts: %v", a)
	}
	if got := strings.Join(viewLines(t, a), "|"); got != "$ make deploy|Delete 3 files? [y/n]" {
		t.Fatalf("lines %q", got)
	}
	r.tick(2 * time.Second)
	if a := r.ask(`{"pane_id":"pane-b","request_id":"r-1"}`); a["waiting"] != true {
		t.Fatalf("view of the open approval: %v", a)
	}

	for name, body := range map[string]string{
		"another wait":        `{"pane_id":"pane-a","notify_id":"n-0"}`,
		"another pane's wait": `{"pane_id":"pane-b","notify_id":"n-1"}`,
		"another approval":    `{"pane_id":"pane-b","request_id":"r-9"}`,
		"approval of another": `{"pane_id":"pane-a","request_id":"r-1"}`,
		"no wait named":       `{"pane_id":"pane-a"}`,
		"both named":          `{"pane_id":"pane-a","notify_id":"n-1","request_id":"r-1"}`,
		"no pane":             `{"notify_id":"n-1"}`,
		"not json":            `pane-a`,
	} {
		r.tick(2 * time.Second)
		if a := r.ask(body); a["error"] != "not_waiting" || a["lines"] != nil {
			t.Errorf("%s: %v", name, a)
		}
	}

	// The wait is answered: a late request is not_waiting.
	r.mu.Lock()
	delete(r.notify, "pane-a")
	r.mu.Unlock()
	r.tick(2 * time.Second)
	if a := r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`); a["error"] != "not_waiting" {
		t.Fatalf("late request: %v", a)
	}
	r.mu.Lock()
	typed := r.typed
	r.mu.Unlock()
	if typed != 0 {
		t.Fatalf("the view path typed into a pane %d time(s)", typed)
	}
}

func TestPaneViewStripsRedactsAndCaps(t *testing.T) {
	r := newViewRig(t)
	long := strings.Repeat("é", 250)
	screen := []string{"key sk-fake-c5b here", "bell\x07 c1\u009b31m osc\x1b]0;title\x07 del\x7f", long}
	for i := 0; i < 80; i++ {
		screen = append(screen, "row")
	}
	screen = append(screen, "", "   ")
	r.mu.Lock()
	r.screen = screen
	r.mu.Unlock()
	lines := viewLines(t, r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`))
	if len(lines) != paneViewMaxLines {
		t.Fatalf("%d lines, want %d", len(lines), paneViewMaxLines)
	}
	for _, l := range lines {
		if n := len([]rune(l)); n > paneViewMaxCols {
			t.Fatalf("a line of %d runes", n)
		}
		for _, c := range l {
			if c < 0x20 || (c >= 0x7f && c <= 0x9f) {
				t.Fatalf("control character %U in %q", c, l)
			}
		}
	}
	if lines[len(lines)-1] != "row" {
		t.Fatalf("trailing blank rows kept: %q", lines[len(lines)-1])
	}

	r.mu.Lock()
	r.screen = screen[:3]
	r.mu.Unlock()
	r.tick(2 * time.Second)
	lines = viewLines(t, r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`))
	if strings.Contains(strings.Join(lines, "\n"), "sk-fake-c5b") || lines[0] != "key <redacted> here" {
		t.Fatalf("not redacted: %q", lines[0])
	}
	if strings.ContainsAny(lines[1], "\x07\x1b\x7f\u009b") || strings.Contains(lines[1], "title") {
		t.Fatalf("escape left: %q", lines[1])
	}
	if n := len([]rune(lines[2])); n != paneViewMaxCols {
		t.Fatalf("long line %d runes, want %d", n, paneViewMaxCols)
	}
}

func TestPaneViewOncePerSecondPerPane(t *testing.T) {
	r := newViewRig(t)
	if a := r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`); a["waiting"] != true {
		t.Fatalf("first: %v", a)
	}
	if a := r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`); a["error"] != "rate_limited" {
		t.Fatalf("second within a second: %v", a)
	}
	if a := r.ask(`{"pane_id":"pane-b","request_id":"r-1"}`); a["waiting"] != true {
		t.Fatalf("another pane is its own budget: %v", a)
	}
	r.tick(time.Second)
	if a := r.ask(`{"pane_id":"pane-a","notify_id":"n-1"}`); a["waiting"] != true {
		t.Fatalf("after a second: %v", a)
	}
	r.mu.Lock()
	reads := r.reads
	r.mu.Unlock()
	if reads != 3 {
		t.Fatalf("screen read %d times, want 3 (a limited request reads nothing)", reads)
	}
}

func TestPaneViewSubjectIsOneLiteral(t *testing.T) {
	if s, ok := paneViewSubject("ws1", pwaDaemon); !ok || s != "ws.ws1.pane_view."+pwaDaemon {
		t.Fatalf("subject %q %v", s, ok)
	}
	for _, c := range [][2]string{{"ws1", "*"}, {"ws1", ">"}, {"*", pwaDaemon}, {"ws.1", pwaDaemon}, {"ws1", "my-session"}, {"", pwaDaemon}} {
		if _, ok := paneViewSubject(c[0], c[1]); ok {
			t.Errorf("accepted %q %q", c[0], c[1])
		}
	}
	if _, err := startPaneViewRunner(newABLATestNATS(t), "ws1", ">", &paneViewer{}); err == nil {
		t.Fatal("a runner started on a wildcard subject")
	}
}
