// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/ownports"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
)

// PREVIEW a (sprint 0.2.26): ##preview [port] opens the pane's dev-server
// port in that pane's own browser (web mode at http://127.0.0.1:<port>), so
// the browser's egress proxy, which lets a pane browser reach only the
// loopback ports its own pane listens on, lets the page through. One port:
// open it. Several: list them and open none. None: say so. A port the pane
// does not own, or one of the session's own listeners: refuse.

const previewPane = "cccc3333-0000-4000-8000-00000000c0de"

// previewFixture is a workspace whose pane listeners come from ls, with the
// messages sent to the pane's inbox and browser request subjects recorded.
func previewFixture(t *testing.T, ls []paneports.Listener) (*WorkspaceActor, func() []string) {
	t.Helper()
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	w := &WorkspaceActor{cfg: config.Config{RyshDir: t.TempDir(), WorkingDirectory: t.TempDir()}, sessionName: "s1", pub: pub}
	w.previewListeners = func(paneID string) ([]paneports.Listener, error) {
		if paneID != previewPane {
			t.Errorf("listeners asked for pane %q, want %q", paneID, previewPane)
		}
		return ls, nil
	}
	var mu sync.Mutex
	var got []string
	for _, subj := range []string{msg.T("pane", previewPane, "inbox"), msg.T("pane", previewPane, "browser", "request")} {
		sub, err := nc.Subscribe(subj, func(m *nats.Msg) {
			var env struct {
				TypeTag string          `json:"t"`
				Payload json.RawMessage `json:"p"`
			}
			if json.Unmarshal(m.Data, &env) != nil {
				return
			}
			mu.Lock()
			got = append(got, env.TypeTag+" "+string(env.Payload))
			mu.Unlock()
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = sub.Unsubscribe() })
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	sent := func() []string {
		_ = nc.Flush()
		time.Sleep(100 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got...)
	}
	return w, sent
}

func runPreview(w *WorkspaceActor, args ...string) (string, error) {
	var out strings.Builder
	w.handlePreview(&out, previewPane, args)
	return out.String(), w.takeRyshFailure()
}

func opened(sent []string) []string {
	var urls []string
	for _, s := range sent {
		if strings.HasPrefix(s, "MsgPaneEnableMode ") {
			var m msg.MsgPaneEnableMode
			if json.Unmarshal([]byte(strings.TrimPrefix(s, "MsgPaneEnableMode ")), &m) == nil && m.Mode == "web" {
				urls = append(urls, m.WebURL)
			}
		}
	}
	return urls
}

func TestPreviewOpensBrowserPaneOnPanePort(t *testing.T) {
	w, sent := previewFixture(t, []paneports.Listener{
		{Port: 5173, Addr: "127.0.0.1", Pane: previewPane, PID: 4242, Command: "node"},
		{Port: 6006, Addr: "*", Pane: "dddd4444-other-pane", PID: 4343, Command: "node"},
	})
	out, err := runPreview(w)
	if err != nil {
		t.Fatalf("##preview with one pane port failed: %v\n%s", err, out)
	}
	if got := opened(sent()); len(got) != 1 || got[0] != "http://127.0.0.1:5173" {
		t.Fatalf("##preview opened %v, want web mode at http://127.0.0.1:5173 in this pane\n%s", got, out)
	}
	if !strings.Contains(out, "http://127.0.0.1:5173") {
		t.Fatalf("##preview must name what it opened:\n%s", out)
	}

	// An explicit port the pane owns opens too.
	w, sent = previewFixture(t, []paneports.Listener{
		{Port: 3000, Addr: "*", Pane: previewPane, PID: 1, Command: "node"},
		{Port: 8000, Addr: "::1", Pane: previewPane, PID: 2, Command: "python3"},
	})
	if out, err := runPreview(w, "8000"); err != nil {
		t.Fatalf("##preview 8000 failed: %v\n%s", err, out)
	}
	if got := opened(sent()); len(got) != 1 || got[0] != "http://127.0.0.1:8000" {
		t.Fatalf("##preview 8000 opened %v", got)
	}
}

// Several ports: list them, open none, never guess.
func TestPreviewSeveralPortsListsAndOpensNone(t *testing.T) {
	w, sent := previewFixture(t, []paneports.Listener{
		{Port: 3000, Addr: "*", Pane: previewPane, PID: 1, Command: "node"},
		{Port: 5173, Addr: "127.0.0.1", Pane: previewPane, PID: 2, Command: "vite"},
	})
	out, _ := runPreview(w)
	if got := opened(sent()); len(got) != 0 {
		t.Fatalf("##preview with two ports opened %v; it must list and open none\n%s", got, out)
	}
	for _, want := range []string{"3000", "5173", "##preview <port>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("##preview with two ports must list them and say ##preview <port>; missing %q:\n%s", want, out)
		}
	}

	// None: say so, open nothing.
	w, sent = previewFixture(t, nil)
	out, _ = runPreview(w)
	if got := opened(sent()); len(got) != 0 || !strings.Contains(out, "no port") {
		t.Fatalf("##preview with no pane port: opened %v, output:\n%s", got, out)
	}
}

// The session's own listeners (web door, lan door, gateway, MCP: ownports)
// and ports the pane does not own are refused, named or detected.
func TestPreviewRefusesSessionOwnPort(t *testing.T) {
	own := freePort(t)
	unOwn := ownports.Register(own)
	t.Cleanup(unOwn)
	ls := []paneports.Listener{
		// A pane process that also holds a rysh listener (a nested rysh) is
		// still not a dev server to preview.
		{Port: own, Addr: "127.0.0.1", Pane: previewPane, PID: 7, Command: "rysh"},
		{Port: 6006, Addr: "*", Pane: "dddd4444-other-pane", PID: 8, Command: "node"},
		{Port: 9000, Addr: "192.168.1.20", Pane: previewPane, PID: 9, Command: "node"},
	}
	for _, c := range []struct {
		args []string
		why  string
	}{
		{[]string{strconv.Itoa(own)}, "rysh"},
		{[]string{"6006"}, "does not listen"},
		{[]string{"9000"}, "loopback"},
		{[]string{"notaport"}, "##preview"},
		{[]string{"70000"}, "##preview"},
	} {
		w, sent := previewFixture(t, ls)
		out, err := runPreview(w, c.args...)
		if err == nil || !strings.Contains(out, c.why) {
			t.Fatalf("##preview %v must be refused naming %q (err %v):\n%s", c.args, c.why, err, out)
		}
		if got := opened(sent()); len(got) != 0 {
			t.Fatalf("##preview %v opened %v", c.args, got)
		}
	}
	// Detection skips them too: the only previewable port here is none.
	w, sent := previewFixture(t, ls)
	out, _ := runPreview(w)
	if got := opened(sent()); len(got) != 0 {
		t.Fatalf("##preview opened %v although the pane owns only rysh's own and a non-loopback port:\n%s", got, out)
	}
}

// ledger 1296: a forward's one-time link carries the ticket that buys its
// cookie, so it never reaches pane output. ##preview opens no forward, and
// its output carries no forward link, ticket or cookie.
func TestPreviewLinkNeverInPaneOutput(t *testing.T) {
	w, sent := previewFixture(t, []paneports.Listener{
		{Port: 5173, Addr: "127.0.0.1", Pane: previewPane, PID: 4242, Command: "node"},
	})
	out, err := runPreview(w)
	if err != nil {
		t.Fatal(err)
	}
	all := out + strings.Join(sent(), "\n")
	for _, bad := range []string{"/.rysh-forward/", "ticket", "cookie", "token", "forward "} {
		if strings.Contains(strings.ToLower(all), bad) {
			t.Fatalf("##preview output or messages carry %q:\n%s", bad, all)
		}
	}
	for _, s := range sent() {
		if strings.Contains(s, "http") && !strings.Contains(s, "http://127.0.0.1:5173") {
			t.Fatalf("##preview sent a URL other than the pane port: %s", s)
		}
	}
}

// security-lead 15452 MED-1: a navigate goes to whatever browser serves the
// pane now, which may still be on the profile holding the user's sessions
// (the app rebind is async, a headless executor keeps its profile). So
// ##preview sends none: the enable names the preview profile with the URL,
// and the page loads only once the pane's browser is on that profile.
// LOW-1: cookies are per host, not per port, so each port gets its own
// profile (preview-<port>) and two dev servers never share a jar.
func TestPreviewNeverNavigatesTheLiveBrowser(t *testing.T) {
	w, sent := previewFixture(t, []paneports.Listener{
		{Port: 5173, Addr: "127.0.0.1", Pane: previewPane, PID: 4242, Command: "node"},
	})
	if out, err := runPreview(w); err != nil {
		t.Fatalf("##preview failed: %v\n%s", err, out)
	}
	got := sent()
	for _, s := range got {
		if strings.HasPrefix(s, "MsgBrowserActionRequest ") {
			t.Fatalf("##preview sent a browser action to the live browser: %s", s)
		}
	}
	var enabled int
	for _, s := range got {
		if strings.HasPrefix(s, "MsgPaneEnableMode ") {
			var m msg.MsgPaneEnableMode
			if json.Unmarshal([]byte(strings.TrimPrefix(s, "MsgPaneEnableMode ")), &m) != nil || m.WebProfile != "preview-5173" {
				t.Fatalf("the enable must name profile preview-5173: %s", s)
			}
			enabled++
		}
	}
	if enabled != 1 {
		t.Fatalf("want one web enable, got %d: %v", enabled, got)
	}
}
