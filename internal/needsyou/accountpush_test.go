// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// PWA row (0.2.21; rysh-server docs/pwa-push-api.md, agreed by web,
// server-core and cli-core 11-14): C1. A needs-you moment also goes to the
// signed-in user's own phone through rysh.ai (S3), carrying this daemon's
// server-minted id; the server answers with a notify_id that names this one
// wait, and a reply (C2) is applied only against it.

const testDaemonID = "0123456789abcdef0123456789abcdef"

func notifyServer(t *testing.T, notifyID string) (*httptest.Server, *[]map[string]any, *[]string) {
	t.Helper()
	var bodies []map[string]any
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		paths = append(paths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"notify_id":"` + notifyID + `","sent":1,"gone":0}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies, &paths
}

func TestAccountPushSendsTheMintedDaemonIDAndOpensAWait(t *testing.T) {
	srv, bodies, paths := notifyServer(t, "n-111")
	waits := NewWaits()
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "fake-pwa-key", WorkspaceID: "ws1"}, testDaemonID, waits)
	if err := s.Send(context.Background(), Alert{PaneID: "pane-a", Reason: "approval"}); err != nil {
		t.Fatal(err)
	}
	if len(*bodies) != 1 || (*paths)[0] != "POST /api/workspaces/ws1/push/web/notify Bearer fake-pwa-key" {
		t.Fatalf("%v", *paths)
	}
	b := (*bodies)[0]
	if b["kind"] != "needs_you" || b["pane_id"] != "pane-a" || b["daemon_id"] != testDaemonID {
		t.Fatalf("body %v", b)
	}
	if len(b) != 3 {
		t.Fatalf("only kind, pane_id, daemon_id (and approval_id when set) are sent: %v", b)
	}
	if got := waits.Current("pane-a"); got != "n-111" {
		t.Fatalf("open wait %q", got)
	}
}

func TestAccountPushDoneOpensNoWait(t *testing.T) {
	srv, bodies, _ := notifyServer(t, "n-222")
	waits := NewWaits()
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, waits)
	if err := s.Send(context.Background(), Alert{Event: EventDone, PaneID: "pane-a"}); err != nil {
		t.Fatal(err)
	}
	if (*bodies)[0]["kind"] != "done" || waits.Current("pane-a") != "" {
		t.Fatalf("%v %q", (*bodies)[0], waits.Current("pane-a"))
	}
}

// A daemon without a server-minted id sends nothing (the server binds the id
// to the key; a session-name fallback would be refused).
func TestAccountPushNeedsAMintedID(t *testing.T) {
	srv, bodies, _ := notifyServer(t, "n")
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, "my-session", NewWaits())
	if err := s.Send(context.Background(), Alert{PaneID: "pane-a"}); err == nil || len(*bodies) != 0 {
		t.Fatalf("err %v posts %d", err, len(*bodies))
	}
}

// A newer wait replaces the older one; a reply then needs the new id.
func TestWaitsKeepOnlyThePanesCurrentWait(t *testing.T) {
	w := NewWaits()
	w.Open("p", "n-1")
	w.Open("p", "n-2")
	if w.Current("p") != "n-2" {
		t.Fatal(w.Current("p"))
	}
	if !w.Take("p", "n-2") || w.Current("p") != "" {
		t.Fatal("taking the current wait closes it")
	}
	if w.Take("p", "n-2") || w.Take("p", "n-1") {
		t.Fatal("a closed or older wait cannot be taken")
	}
}

// S4's text rule, checked again on the daemon (C2): 1-500 chars, one line, no
// control character (C0 incl. tab/ESC/^C, DEL, C1).
func TestValidReplyText(t *testing.T) {
	for _, ok := range []string{"yes", "go on with the plan", strings.Repeat("a", 500), "ünïcödé ok"} {
		if !ValidReplyText(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 501), "a\nb", "a\rb", "a\tb", "\x1b[31m", "stop\x03", "x\x7f", "x\u0085", "x\u009b"} {
		if ValidReplyText(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A server without S3 yet (before 0.2.21) answers 404: the sink says so once,
// then stays quiet instead of failing every alert.
func TestAccountPushGoesQuietOnAServerWithoutTheRoute(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, NewWaits())
	if err := s.Send(context.Background(), Alert{PaneID: "p"}); err == nil {
		t.Fatal("the first 404 must be reported")
	}
	if err := s.Send(context.Background(), Alert{PaneID: "p"}); err != nil || n != 1 {
		t.Fatalf("after a 404 the sink must stay quiet: err %v posts %d", err, n)
	}
}

// web 02:48Z / docs/pwa-push-api.md S3: when the pane waits on an open T1b
// approval of this daemon, the notify carries its approval_id, so a tap
// opens the approve buttons instead of the reply box.
func TestAccountPushCarriesTheOpenApproval(t *testing.T) {
	srv, bodies, _ := notifyServer(t, "n-3")
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, NewWaits())
	s.ApprovalFor = func(pane string) string {
		if pane == "pane-a" {
			return "req-9"
		}
		return ""
	}
	for _, p := range []string{"pane-a", "pane-b"} {
		if err := s.Send(context.Background(), Alert{PaneID: p}); err != nil {
			t.Fatal(err)
		}
	}
	if (*bodies)[0]["approval_id"] != "req-9" {
		t.Fatalf("pane-a %v", (*bodies)[0])
	}
	if _, ok := (*bodies)[1]["approval_id"]; ok {
		t.Fatalf("pane-b has no open approval: %v", (*bodies)[1])
	}
}

// server-core / qa 11-17 (G1b): a 200 with sent 0 reached no phone, so it is
// not "alert sent"; and the line says how many devices took it (sent, gone,
// failed from the answer; failed is 0.2.21 server, absent before).
func TestAccountPushLogsTheDeviceCounts(t *testing.T) {
	for _, c := range []struct {
		answer string
		want   string
	}{
		{`{"notify_id":"n-1","sent":2,"gone":1}`, `msg="needs-you notifier: alert sent" sink=account-push event=needs_you pane=p reason="" sent=2 gone=1 failed=0`},
		{`{"notify_id":"n-1","sent":1,"gone":0,"failed":1}`, `sent=1 gone=0 failed=1`},
		{`{"notify_id":"n-1","sent":0,"gone":2,"failed":0}`, `msg="needs-you notifier: alert not delivered" sink=account-push pane=p err="account push: no phone took it (sent 0, gone 2, failed 0)"`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(c.answer))
		}))
		waits := NewWaits()
		s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, waits)
		var buf strings.Builder
		deliver(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)), s, Alert{PaneID: "p"})
		srv.Close()
		if !strings.Contains(buf.String(), c.want) {
			t.Errorf("%s: log %q, want %q", c.answer, buf.String(), c.want)
		}
		if strings.Contains(c.answer, `"sent":0`) && waits.Current("p") != "" {
			t.Errorf("sent 0 opened a wait no phone can answer")
		}
	}
}

// After the 404 the sink is quiet: no "alert sent" line for an alert that was
// never posted.
func TestAccountPushQuietLogsNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	t.Cleanup(srv.Close)
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, NewWaits())
	_ = s.Send(context.Background(), Alert{PaneID: "p"})
	var buf strings.Builder
	deliver(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)), s, Alert{PaneID: "p"})
	if buf.Len() != 0 {
		t.Fatalf("quiet sink logged %q", buf.String())
	}
}

func TestProbeAccountPushCounts(t *testing.T) {
	srv, _, _ := notifyServer(t, "n-9")
	s := NewAccountPushSink(PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws1"}, testDaemonID, NewWaits())
	if line, ok := Probe(context.Background(), s, Alert{PaneID: "p"}); line != "sent 1, gone 0, failed 0" || !ok {
		t.Fatalf("%q %v", line, ok)
	}
}
