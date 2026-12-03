// SPDX-License-Identifier: Apache-2.0

package needsyou

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// W5 (rysh W-G1): the push sink. The browser's push subscriptions live on this machine only
// (<rysh dir>/push-subscriptions.json, 0600); per alert the sink asks the rysh server to deliver to each
// (POST /api/workspaces/<ws>/push/web/send with the workspace key), sending the event kind and the pane id
// only, and forgets a subscription the push service called gone.

var subA = Subscription{Endpoint: "https://fcm.googleapis.com/fcm/send/a", P256DH: "BKEYA", Auth: "AUTHA"}
var subB = Subscription{Endpoint: "https://updates.push.services.mozilla.com/wpush/v2/b", P256DH: "BKEYB", Auth: "AUTHB"}

func TestSubscriptionStoreAddRemoveAndMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "push-subscriptions.json")
	st := NewSubscriptionStore(path)
	if subs, err := st.Load(); err != nil || len(subs) != 0 {
		t.Fatalf("empty store: %v %v", subs, err)
	}
	if err := st.Add(subA); err != nil {
		t.Fatal(err)
	}
	if err := st.Add(subA); err != nil { // same endpoint: replaced, not doubled
		t.Fatal(err)
	}
	if err := st.Add(subB); err != nil {
		t.Fatal(err)
	}
	subs, _ := st.Load()
	if len(subs) != 2 {
		t.Fatalf("subs = %v", subs)
	}
	fi, err := os.Stat(path)
	if err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Fatalf("mode %v, %v: the file holds push keys, owner only", fi.Mode().Perm(), err)
	}
	if runtime.GOOS == "windows" {
		if err := privfile.Check(path); err != nil {
			t.Errorf("push subscription file not owner-only: %v", err)
		}
	}
	if err := st.Remove(subA.Endpoint); err != nil {
		t.Fatal(err)
	}
	subs, _ = st.Load()
	if len(subs) != 1 || subs[0].Endpoint != subB.Endpoint {
		t.Fatalf("after remove: %v", subs)
	}
}

func TestSubscriptionStoreRefusesNonPushEndpoints(t *testing.T) {
	st := NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json"))
	for _, bad := range []Subscription{
		{Endpoint: "http://fcm.googleapis.com/x", P256DH: "B", Auth: "A"},
		{Endpoint: "https://evil.example/x", P256DH: "B", Auth: "A"},
		{Endpoint: "https://fcm.googleapis.com/x"},
	} {
		if err := st.Add(bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestSubscriptionStoreCapsAtTen(t *testing.T) {
	st := NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json"))
	for i := 0; i < 12; i++ {
		s := subA
		s.Endpoint = subA.Endpoint + string(rune('a'+i))
		if err := st.Add(s); err != nil {
			t.Fatal(err)
		}
	}
	subs, _ := st.Load()
	if len(subs) != 10 || subs[9].Endpoint != subA.Endpoint+"l" {
		t.Fatalf("kept %d, newest last %q: the oldest go first", len(subs), subs[len(subs)-1].Endpoint)
	}
}

func TestPushSinkSendsIdsOnlyAndForgetsGone(t *testing.T) {
	type call struct {
		path, authz string
		body        map[string]any
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		json.Unmarshal(raw, &b)
		calls = append(calls, call{r.URL.Path, r.Header.Get("Authorization"), b})
		sub := b["subscription"].(map[string]any)
		outcome := "ok"
		if sub["endpoint"] == subB.Endpoint {
			outcome = "gone"
		}
		json.NewEncoder(w).Encode(map[string]string{"outcome": outcome})
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "s.json")
	st := NewSubscriptionStore(path)
	st.Add(subA)
	st.Add(subB)
	sink := NewPushSink(st, PushConn{URL: srv.URL, APIKey: "rysh_testkey", WorkspaceID: "ws-1"})
	if sink.Name() != "push" {
		t.Fatalf("name %q", sink.Name())
	}
	if err := sink.Send(context.Background(), testAlert); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	for _, c := range calls {
		if c.path != "/api/workspaces/ws-1/push/web/send" || c.authz != "Bearer rysh_testkey" {
			t.Fatalf("call %s %q", c.path, c.authz)
		}
		if c.body["kind"] != "needs_you" || c.body["pane_id"] != testAlert.PaneID {
			t.Fatalf("body %v", c.body)
		}
		// Nothing but the subscription, the kind and the pane id: no pane name, reason, host or session.
		raw, _ := json.Marshal(c.body)
		for _, leak := range []string{testAlert.PaneName, testAlert.Host, testAlert.Reason, `"work"`} {
			if strings.Contains(string(raw), leak) {
				t.Fatalf("body carries %q: %s", leak, raw)
			}
		}
	}
	subs, _ := st.Load()
	if len(subs) != 1 || subs[0].Endpoint != subA.Endpoint {
		t.Fatalf("gone subscription kept: %v", subs)
	}
}

func TestPushSinkDoneKindAndErrors(t *testing.T) {
	var kinds []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		kinds = append(kinds, b["kind"].(string))
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	st := NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json"))
	st.Add(subA)
	sink := NewPushSink(st, PushConn{URL: srv.URL, APIKey: "rysh_testkey", WorkspaceID: "ws-1"})
	done := testAlert
	done.Event = EventDone
	err := sink.Send(context.Background(), done)
	if err == nil {
		t.Fatal("a 500 must be an error")
	}
	if strings.Contains(err.Error(), "rysh_testkey") || strings.Contains(err.Error(), subA.Endpoint) {
		t.Fatalf("error leaks the key or the endpoint: %v", err)
	}
	if len(kinds) != 1 || kinds[0] != "done" {
		t.Fatalf("kinds %v", kinds)
	}
	if subs, _ := st.Load(); len(subs) != 1 {
		t.Fatal("a failed send must keep the subscription")
	}
}

func TestPushSinkNoSubscriptionsIsQuiet(t *testing.T) {
	st := NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json"))
	sink := NewPushSink(st, PushConn{URL: "https://rysh.ai", APIKey: "k", WorkspaceID: "ws"})
	if err := sink.Send(context.Background(), testAlert); err != nil {
		t.Fatalf("no browser subscribed yet is not an error: %v", err)
	}
}

// The web UI's bridge (internal/web PushBridge): the server's VAPID key through the workspace key, and the
// local store for subscribe/unsubscribe.
func TestPushBridgeKeyAndStore(t *testing.T) {
	var path, authz string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, authz = r.URL.Path, r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(map[string]string{"public_key": "BPUB"})
	}))
	defer srv.Close()
	dir := t.TempDir()
	b := NewPushBridge(NewSubscriptionStore(SubscriptionsPath(dir)), PushConn{URL: srv.URL, APIKey: "rysh_k", WorkspaceID: "ws-1"})
	key, err := b.PublicKey(context.Background())
	if err != nil || key != "BPUB" || path != "/api/workspaces/ws-1/push/web/key" || authz != "Bearer rysh_k" {
		t.Fatalf("key %q err %v path %q authz %q", key, err, path, authz)
	}
	if err := b.Subscribe(subA.Endpoint, subA.P256DH, subA.Auth); err != nil {
		t.Fatal(err)
	}
	if err := b.Subscribe("https://evil.example/x", "B", "A"); err == nil {
		t.Fatal("non-push endpoint accepted")
	}
	subs, _ := NewSubscriptionStore(SubscriptionsPath(dir)).Load()
	if len(subs) != 1 {
		t.Fatalf("subs %v", subs)
	}
	if err := b.Unsubscribe(subA.Endpoint); err != nil {
		t.Fatal(err)
	}
}

func TestPushBridgeKeyErrorHidesTheKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer srv.Close()
	b := NewPushBridge(NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json")), PushConn{URL: srv.URL, APIKey: "rysh_secret", WorkspaceID: "ws"})
	_, err := b.PublicKey(context.Background())
	if err == nil || strings.Contains(err.Error(), "rysh_secret") {
		t.Fatalf("err = %v", err)
	}
}

// cli-core review (the WT-3 class): a cloned repo can ship its .rysh, so the subscriptions never live there.
// They are user state, one file per project under the user's own .rysh; a file planted in <rysh dir> is never
// read, so never sent to.
func TestSubscriptionsAreUserStateNotProjectFiles(t *testing.T) {
	project := filepath.Join(t.TempDir(), "repo", ".rysh")
	p := SubscriptionsPath(project)
	if p == "" || strings.HasPrefix(p, project) {
		t.Fatalf("SubscriptionsPath(%q) = %q: inside the project", project, p)
	}
	if SubscriptionsPath(project) != p || SubscriptionsPath(filepath.Join(t.TempDir(), "other", ".rysh")) == p {
		t.Fatal("one file per project, stable")
	}
	os.MkdirAll(project, 0o700)
	planted, _ := json.Marshal([]Subscription{subA})
	os.WriteFile(filepath.Join(project, "push-subscriptions.json"), planted, 0o600)
	subs, err := NewSubscriptionStore(p).Load()
	if err != nil || len(subs) != 0 {
		t.Fatalf("planted project file read: %v %v", subs, err)
	}
}

// qa 11-17 (G1b): `notify test` said "push: sent" with no subscription; Probe
// says what really happened.
func TestProbeSaysNoSubscriptionsAndCounts(t *testing.T) {
	st := NewSubscriptionStore(filepath.Join(t.TempDir(), "s.json"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		outcome := "ok"
		if b["subscription"].(map[string]any)["endpoint"] == subB.Endpoint {
			outcome = "gone"
		}
		json.NewEncoder(w).Encode(map[string]string{"outcome": outcome})
	}))
	defer srv.Close()
	sink := NewPushSink(st, PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws"})
	if line, ok := Probe(context.Background(), sink, testAlert); line != "no subscriptions" || !ok {
		t.Fatalf("no subscription: %q %v", line, ok)
	}
	st.Add(subA)
	st.Add(subB)
	if line, ok := Probe(context.Background(), sink, testAlert); line != "sent 1, gone 1, failed 0" || !ok {
		t.Fatalf("two subscriptions: %q %v", line, ok)
	}
	var buf strings.Builder
	deliver(context.Background(), slog.New(slog.NewTextHandler(&buf, nil)), NewPushSink(NewSubscriptionStore(filepath.Join(t.TempDir(), "e.json")), PushConn{URL: srv.URL, APIKey: "k", WorkspaceID: "ws"}), testAlert)
	if buf.Len() != 0 {
		t.Fatalf("no subscription is quiet in the daemon: %q", buf.String())
	}
}

// A configured sink that cannot run says so once (off, why), then is quiet.
func TestOffSinkSaysWhyOnce(t *testing.T) {
	s := NewOffSink("account-push", "no daemon id: register daemon: HTTP 401")
	if s.Name() != "account-push" {
		t.Fatal(s.Name())
	}
	if line, ok := Probe(context.Background(), s, testAlert); line != "off (no daemon id: register daemon: HTTP 401)" || ok {
		t.Fatalf("%q %v", line, ok)
	}
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, nil))
	s2 := NewOffSink("account-push", "no daemon id: x")
	deliver(context.Background(), log, s2, testAlert)
	deliver(context.Background(), log, s2, testAlert)
	if n := strings.Count(buf.String(), "\n"); n != 1 || !strings.Contains(buf.String(), "off (no daemon id: x)") {
		t.Fatalf("want one warn line: %q", buf.String())
	}
}
