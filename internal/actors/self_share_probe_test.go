// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/routeprobe"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// Design 119 SS-5 on the host (security-lead 1390 RK-1): a session share
// holds a fresh 32-byte route key in memory, a new one per share; it answers
// the server's .routekey with it and .probe with the tag over the session
// name and the nonce; it tells its workspace in-process (for the LAN probe);
// it drops the key when the share ends. A pane share has no key and answers
// neither.
func TestSessionShareAnswersRouteKeyAndProbe(t *testing.T) {
	u, nc, _ := selfShareActor(t, "session")
	u.sessionName = "laptop"
	sink := &eventSink{}
	u.selfShareNotify = sink.note
	u.armRouteProbe()
	got := sink.wait(t, 1)
	key := got[0].routeKey
	if got[0].shareID != "S" || len(key) != routeprobe.KeySize || bytes.Equal(key, make([]byte, routeprobe.KeySize)) {
		t.Fatalf("workspace got %+v, want S with a %d-byte key", got[0], routeprobe.KeySize)
	}
	u.subscribeRouteProbe()

	m, err := nc.Request("ws.W.share.S.routekey", []byte(`{}`), 2*time.Second)
	if err != nil {
		t.Fatalf(".routekey: %v", err)
	}
	var rk struct {
		RouteKey string `json:"route_key"`
	}
	_ = json.Unmarshal(m.Data, &rk)
	if rk.RouteKey != base64.RawURLEncoding.EncodeToString(key) {
		t.Errorf(".routekey answered %q, want the key the workspace got", m.Data)
	}

	nonce := []byte("0123456789abcdef")
	body, _ := json.Marshal(map[string]string{"n": base64.RawURLEncoding.EncodeToString(nonce)})
	m, err = nc.Request("ws.W.share.S.probe", body, 2*time.Second)
	if err != nil {
		t.Fatalf(".probe: %v", err)
	}
	var pr struct {
		Tag string `json:"tag"`
	}
	_ = json.Unmarshal(m.Data, &pr)
	if pr.Tag == "" || pr.Tag != routeprobe.Tag(key, "laptop", nonce) {
		t.Errorf(".probe answered %q, want the tag over laptop and the nonce", m.Data)
	}
	if _, err := nc.Request("ws.W.share.S.probe", []byte(`{"n":"short"}`), 300*time.Millisecond); err == nil {
		t.Error(".probe answered a bad nonce")
	}

	// A second share of the session gets another key.
	v, _, _ := selfShareActor(t, "session")
	vsink := &eventSink{}
	v.selfShareNotify = vsink.note
	v.armRouteProbe()
	if other := vsink.wait(t, 1)[0].routeKey; bytes.Equal(other, key) {
		t.Error("two session shares got the same route key")
	}

	// The share ends: the key is wiped and nothing answers.
	held := u.routeKey // the held bytes themselves (routeKeyNow is a copy)
	u.dropRouteProbe()
	if u.routeKeyNow() != nil || !bytes.Equal(held, make([]byte, len(held))) {
		t.Error("the route key outlived the share")
	}
	if _, err := nc.Request("ws.W.share.S.routekey", []byte(`{}`), 300*time.Millisecond); err == nil {
		t.Error(".routekey answered after the share ended")
	}
}

func TestPaneShareHasNoRouteKey(t *testing.T) {
	u, nc, _ := selfShareActor(t, "pane")
	sink := &eventSink{}
	u.selfShareNotify = sink.note
	u.armRouteProbe()
	u.subscribeRouteProbe()
	sink.wait(t, 0)
	if u.routeKeyNow() != nil {
		t.Fatal("a pane share holds a route key")
	}
	if _, err := nc.Request("ws.W.share.S.routekey", []byte(`{}`), 300*time.Millisecond); err == nil {
		t.Error("a pane share answered .routekey")
	}
}

// The workspace takes the key of its current session share only, and the
// key event leaves the relay controller alone.
func TestWorkspaceTakesTheCurrentShareRouteKey(t *testing.T) {
	w := &WorkspaceActor{selfShareID: "S", selfShareCtl: selfShareControl{controller: selfShareMe}}
	key := routeprobe.NewKey()
	w.handleSelfShareEvent(&selfShareEvent{shareID: "old", routeKey: routeprobe.NewKey()})
	if w.selfShareRouteKey != nil {
		t.Fatal("an older share's key was taken")
	}
	w.handleSelfShareEvent(&selfShareEvent{shareID: "S", routeKey: key})
	if !bytes.Equal(w.selfShareRouteKey, key) {
		t.Fatal("the current share's key was not taken")
	}
	if w.selfShareCtl.controller != selfShareMe {
		t.Error("the key event reset the relay controller")
	}
}

// security-lead-rysh-code 15201/15202 + security-lead 1392 FIX-1: every end of
// a session share actor (a read-only-key stop, actor stop) wipes its key and
// tells the workspace the share stopped, so its key, the web copy, the share
// id and any relay control clear: the public LAN probe then answers 404.
func TestReadOnlyKeyStopEndsTheSessionShareAndDisarmsTheLANProbe(t *testing.T) {
	w, rec := selfShareWorkspace(t)
	var out strings.Builder
	w.handleShareCommand(&out, "pane-1", []string{"session"})
	se := waitRegistry(t, rec, 1)[0].(*msg.MsgShareEntity)
	w.webServer = web.NewServer(0, w.sessionName, nil, nil, nil)

	u, _, _ := selfShareActor(t, "session")
	u.shareID = se.ShareID
	sink := &eventSink{}
	u.selfShareNotify = sink.note
	u.armRouteProbe()
	w.handleSelfShareEvent(&sink.wait(t, 1)[0])
	w.handleSelfShareEvent(&selfShareEvent{shareID: se.ShareID, controller: selfShareMe, surface: "web"})
	if !w.webServer.RouteProbeArmed() {
		t.Fatal("the LAN probe is not armed by the share's key")
	}

	u.stopForReadOnlyKey()
	if u.routeKeyNow() != nil {
		t.Fatal("the actor kept its key after the read-only-key stop")
	}
	evs := sink.wait(t, 2)
	if !evs[1].stopped || evs[1].shareID != se.ShareID {
		t.Fatalf("after a read-only-key stop the workspace got %+v, want the share stopped", evs[1])
	}
	w.handleSelfShareEvent(&evs[1])
	var snap domain.WorkspaceSnapshot
	w.snapshotRelay(&snap)
	if w.webServer.RouteProbeArmed() || w.selfShareRouteKey != nil || w.selfShareID != "" || snap.RelayControl != "" {
		t.Errorf("after a read-only-key stop: probe armed %v, key %v, share %q, notice %q; want all cleared",
			w.webServer.RouteProbeArmed(), w.selfShareRouteKey != nil, w.selfShareID, snap.RelayControl)
	}
}

// The actor's own end (actor.Stopping) tells the workspace too.
func TestSessionShareActorEndTellsTheWorkspace(t *testing.T) {
	u, _, _ := selfShareActor(t, "session")
	sink := &eventSink{}
	u.selfShareNotify = sink.note
	u.armRouteProbe()
	sink.wait(t, 1)
	u.endSelfShare("actor_stopped")
	evs := sink.wait(t, 2)
	if !evs[1].stopped || evs[1].shareID != "S" || u.routeKeyNow() != nil {
		t.Fatalf("actor end: event %+v, key kept %v; want stopped and no key", evs[1], u.routeKeyNow() != nil)
	}
	// A pane share has no session to end.
	p, _, _ := selfShareActor(t, "pane")
	psink := &eventSink{}
	p.selfShareNotify = psink.note
	p.endSelfShare("actor_stopped")
	psink.wait(t, 0)
}
