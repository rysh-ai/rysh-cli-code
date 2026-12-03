// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type castFrames struct {
	mu  sync.Mutex
	got []string
}

func (c *castFrames) add(data string, w, h float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, data)
}

func (c *castFrames) list() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.got...)
}

func (c *castFrames) wait(t *testing.T, n int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got := c.list(); len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("got frames %v, want %d", c.list(), n)
	return nil
}

func (f *fakeDevTools) eventOn(t *testing.T, sessionID, method, params string) {
	t.Helper()
	<-f.ready
	out, _ := json.Marshal(cdpFrame{Method: method, Params: json.RawMessage(params), SessionID: sessionID})
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.conn.WriteMessage(websocket.TextMessage, out); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeDevTools) sessionsOf(method string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sessions[method]...)
}

func frameEvent(data string, castSession int) string {
	b, _ := json.Marshal(map[string]any{"data": data, "sessionId": castSession, "metadata": map[string]any{"deviceWidth": 800, "deviceHeight": 600}})
	return string(b)
}

// Design 120 S1: while a pane is watched its frames come from
// Page.startScreencast — JPEG, quality 60, at most 1280 px wide, every frame
// acked — and stop when asked.
func TestScreencastStartsAcksAndStops(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	b.sessionID = "s1"
	var frames castFrames
	stop, err := b.StartScreencast(frames.add)
	if err != nil {
		t.Fatalf("StartScreencast: %v", err)
	}
	start := f.waitFor(t, "Page.startScreencast", 1)[0]
	var p struct {
		Format   string `json:"format"`
		Quality  int    `json:"quality"`
		MaxWidth int    `json:"maxWidth"`
	}
	if json.Unmarshal(start, &p) != nil || p.Format != "jpeg" || p.Quality != 60 || p.MaxWidth != 1280 {
		t.Fatalf("startScreencast params %s", start)
	}
	if s := f.sessionsOf("Page.startScreencast"); s[0] != "s1" {
		t.Fatalf("screencast started on session %q, want the active tab s1", s[0])
	}

	f.eventOn(t, "s1", "Page.screencastFrame", frameEvent("AAA", 7))
	if got := frames.wait(t, 1); got[0] != "AAA" {
		t.Fatalf("frames = %v", got)
	}
	ack := f.waitFor(t, "Page.screencastFrameAck", 1)[0]
	if string(ack) != `{"sessionId":7}` || f.sessionsOf("Page.screencastFrameAck")[0] != "s1" {
		t.Fatalf("ack %s on %v, want sessionId 7 on s1", ack, f.sessionsOf("Page.screencastFrameAck"))
	}

	stop()
	stop()
	f.waitFor(t, "Page.stopScreencast", 1)
	f.eventOn(t, "s1", "Page.screencastFrame", frameEvent("BBB", 8))
	f.waitFor(t, "Page.screencastFrameAck", 2) // still acked, so Chrome never stalls
	if got := frames.list(); len(got) != 1 {
		t.Fatalf("frames after stop = %v", got)
	}
	if _, err := b.StartScreencast(frames.add); err != nil {
		t.Fatalf("restart after stop: %v", err)
	}
}

// A tab switch moves the screencast to the new active tab; the old tab's
// frames are no longer delivered.
func TestScreencastFollowsTheActiveTab(t *testing.T) {
	f, url := newFakeDevTools(t)
	f.results = map[string]string{"Target.attachToTarget": `{"sessionId":"s2"}`}
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	b.sessionID = "s1"
	var frames castFrames
	stop, err := b.StartScreencast(frames.add)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := b.StartScreencast(frames.add); err == nil {
		t.Fatal("a second screencast on one browser was started")
	}
	if err := b.attach("t2"); err != nil {
		t.Fatal(err)
	}
	f.waitFor(t, "Page.startScreencast", 2)
	if s := f.sessionsOf("Page.startScreencast"); s[1] != "s2" {
		t.Fatalf("screencast restarted on %v, want s2", s)
	}
	f.eventOn(t, "s1", "Page.screencastFrame", frameEvent("OLD", 1))
	f.eventOn(t, "s2", "Page.screencastFrame", frameEvent("NEW", 2))
	frames.wait(t, 1)
	time.Sleep(100 * time.Millisecond)
	if got := frames.list(); len(got) != 1 || got[0] != "NEW" {
		t.Fatalf("frames = %v, want only the new tab's", got)
	}
}

func TestIntegration_Screencast(t *testing.T) {
	if FindChromium() == "" {
		t.Skip("no Chromium/Chrome binary available")
	}
	if testing.Short() {
		t.Skip("short mode")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<html><body><h1 id=n>0</h1><script>let i=0;setInterval(()=>{document.getElementById("n").textContent=++i},100)</script></body></html>`))
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	b, err := Launch(ctx, LaunchOptions{UserDataDir: t.TempDir(), Headless: true, URL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer b.Close()
	got := make(chan string, 64)
	stop, err := b.StartScreencast(func(data string, w, h float64) {
		select {
		case got <- data:
		default:
		}
	})
	if err != nil {
		t.Fatalf("StartScreencast: %v", err)
	}
	defer stop()
	for i := 0; i < 3; i++ {
		select {
		case d := <-got:
			raw, err := base64.StdEncoding.DecodeString(d)
			if err != nil || len(raw) < 3 || raw[0] != 0xFF || raw[1] != 0xD8 {
				t.Fatalf("frame %d is not a base64 JPEG (%d bytes, err %v)", i, len(raw), err)
			}
		case <-time.After(15 * time.Second):
			t.Fatalf("only %d screencast frames from an animating page", i)
		}
	}
}
