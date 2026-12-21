// SPDX-License-Identifier: Apache-2.0

package web

// Design 120 S3, web pane typing and take control:
//   - webpane_input kind=text types a viewer's text (a paste, a phone
//     keyboard, an IME word) at the page's caret through insert_text, under
//     the control lock, with every refusal visible;
//   - the control lock is held by the device (design 119), not by one socket,
//     so the frames name "user:<device id>" and a second tab of the same device
//     drives too;
//   - a controlling client that disconnects keeps control for the grace
//     (30 s), so a phone that drops and reconnects keeps typing; after the
//     grace with no socket of that holder left, control goes back to the agent.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
)

func TestWebPaneTextInputTypesUnderTheLock(t *testing.T) {
	_, port, rec := newWebPaneInputServer(t, "pane-1", 1280, 900)
	conn := dialWebPaneDriver(t, port, "pane-1")

	for _, tc := range []struct{ sent, want string }{
		{"héllo wörld", "héllo wörld"},
		{"line one\r\nline two\ttab", "line one\nline two\ttab"}, // a pasted CRLF types as one Enter
	} {
		sendWSCommand(t, conn, "webpane_input", map[string]any{"pane_id": "pane-1", "kind": "text", "text": tc.sent})
		call := rec.next(t)
		if call.action != "insert_text" {
			t.Fatalf("text input dispatched as %q, want insert_text", call.action)
		}
		var p struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(call.params, &p); err != nil {
			t.Fatalf("insert_text params: %v", err)
		}
		if p.Text != tc.want {
			t.Fatalf("insert_text text = %q, want %q", p.Text, tc.want)
		}
	}
}

func TestWebPaneTextInputFailuresAreVisible(t *testing.T) {
	cases := []struct {
		name    string
		text    string
		lock    bool
		wantErr string
	}{
		{"no text", "", true, "requires text"},
		{"too long", strings.Repeat("a", 4097), true, "limited to 4096 bytes"},
		{"control character", "ls\x1b[A", true, "control character"},
		{"without the lock", "hello", false, "take control"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, port, rec := newWebPaneInputServer(t, "pane-1", 1280, 900)
			var conn *websocket.Conn
			if tc.lock {
				conn = dialWebPaneDriver(t, port, "pane-1")
			} else {
				conn = dialWS(t, port, "")
			}
			sendWSCommand(t, conn, "webpane_input", map[string]any{"pane_id": "pane-1", "kind": "text", "text": tc.text})
			data := readWSType(t, conn, "webpane_error", 5*time.Second)
			if e, _ := data["error"].(string); !strings.Contains(e, tc.wantErr) {
				t.Fatalf("webpane_error = %q, want it to mention %q", e, tc.wantErr)
			}
			select {
			case c := <-rec.calls:
				t.Fatalf("a refused text input reached the browser as %s", c.action)
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}

// reachWebPane gives the reach fixture a fresh pane browser registry and a
// short control grace.
func reachWebPane(x *reachFixture, grace time.Duration) *browserpane.Registry {
	reg := browserpane.New()
	x.s.browserReg = reg
	x.s.webPaneControlGrace = grace
	return reg
}

func TestWebPaneControlHolderIsTheDevice(t *testing.T) {
	x := startReachServer(t)
	reg := reachWebPane(x, time.Second)
	a := x.approved(t, "view", "browser")
	b := x.approved(t, "view", "browser")

	a1, code, err := reachDial(t, x.shared, a.Token, nil)
	if err != nil {
		t.Fatalf("device a /ws = %d %v", code, err)
	}
	sendWSCommand(t, a1, "webpane_take_control", map[string]any{"pane_id": "p1"})
	want := "user:" + a.DeviceID
	waitPane(t, "device a to take control", func() bool { return reg.Controller("p1") == want })

	// A second tab of the same device holds the same lock.
	a2, code, err := reachDial(t, x.shared, a.Token, nil)
	if err != nil {
		t.Fatalf("device a second /ws = %d %v", code, err)
	}
	sendWSCommand(t, a2, "webpane_take_control", map[string]any{"pane_id": "p1"})
	if ctl := readWSType(t, a2, "webpane_control", 5*time.Second); ctl["yours"] != true || ctl["controller"] != want {
		t.Fatalf("webpane_control to device a's second tab = %v, want yours and %s", ctl, want)
	}

	// Another device is refused and changes nothing.
	b1, code, err := reachDial(t, x.shared, b.Token, nil)
	if err != nil {
		t.Fatalf("device b /ws = %d %v", code, err)
	}
	sendWSCommand(t, b1, "webpane_take_control", map[string]any{"pane_id": "p1"})
	time.Sleep(200 * time.Millisecond)
	if got := reg.Controller("p1"); got != want {
		t.Fatalf("controller = %q after device b tried to take it, want %q", got, want)
	}
}

func TestWebPaneControlOutlivesAShortDisconnect(t *testing.T) {
	x := startReachServer(t)
	reg := reachWebPane(x, 600*time.Millisecond)
	a := x.approved(t, "view", "browser")
	want := "user:" + a.DeviceID

	c1, code, err := reachDial(t, x.shared, a.Token, nil)
	if err != nil {
		t.Fatalf("/ws = %d %v", code, err)
	}
	sendWSCommand(t, c1, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "the device to take control", func() bool { return reg.Controller("p1") == want })

	c1.Close() // the phone drops off the network
	time.Sleep(150 * time.Millisecond)
	if got := reg.Controller("p1"); got != want {
		t.Fatalf("controller = %q right after a disconnect, want %q kept for the grace", got, want)
	}
	c2, code, err := reachDial(t, x.shared, a.Token, nil) // and comes back
	if err != nil {
		t.Fatalf("reconnect /ws = %d %v", code, err)
	}
	time.Sleep(900 * time.Millisecond) // past the grace
	if got := reg.Controller("p1"); got != want {
		t.Fatalf("controller = %q after the device came back within the grace, want %q", got, want)
	}

	c2.Close() // gone for good
	waitPane(t, "control to go back to the agent after the grace", func() bool { return reg.Controller("p1") == "agent" })
}

func TestWebPaneControlOfAnOwnerSocketEndsAfterTheGrace(t *testing.T) {
	reg := browserpane.New()
	s, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return &shareBrowser{}, nil })
	s.webPaneControlGrace = time.Second

	a := dialStreamWS(t, port)
	sendWSCommand(t, a, "webpane_take_control", map[string]any{"pane_id": "p1"})
	waitPane(t, "the owner socket to take control", func() bool { return reg.Controller("p1") != "agent" })
	a.Close()
	time.Sleep(150 * time.Millisecond)
	if reg.Controller("p1") == "agent" {
		t.Fatal("control went back to the agent at once; the grace keeps it")
	}
	waitPane(t, "control to go back to the agent after the grace", func() bool { return reg.Controller("p1") == "agent" })
}
