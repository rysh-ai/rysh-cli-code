// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/waitsign"
)

func TestWaitSignMeta(t *testing.T) {
	t0 := time.UnixMilli(1764637200000)
	got := waitSignMeta(waitsign.State{
		Sign: waitsign.Shell, Since: t0, ETA: 90 * time.Second,
		To:   []waitsign.Arrow{{Pane: "@release", At: t0}, {Pane: "2f0c1d9a", At: t0}},
		From: []waitsign.Arrow{{Pane: "d47759c9", At: t0}},
	})
	want := map[string]string{
		domain.PaneMetaWaitSign:  "shell",
		domain.PaneMetaWaitSince: "1764637200000",
		domain.PaneMetaWaitETA:   "90000",
		domain.PaneMetaWaitTo:    "@release,2f0c1d9a",
		domain.PaneMetaWaitFrom:  "d47759c9",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := waitSignMeta(waitsign.State{}); len(got) != 0 {
		t.Fatalf("no sign: got %v, want nothing", got)
	}
	if got := waitSignMeta(waitsign.State{Sign: waitsign.Reply, Since: t0}); !reflect.DeepEqual(got, map[string]string{
		domain.PaneMetaWaitSign: "reply", domain.PaneMetaWaitSince: "1764637200000"}) {
		t.Fatalf("reply: got %v", got)
	}
}

func TestRestoredMetaDropsWaitKeys(t *testing.T) {
	meta := map[string]string{domain.PaneMetaWaitSign: "shell", domain.PaneMetaWaitFrom: "x", "keep": "1"}
	if got := withoutAttentionMeta(meta); !reflect.DeepEqual(got, map[string]string{"keep": "1"}) {
		t.Fatalf("got %v, want only keep", got)
	}
}

// A pane whose claude waits on a command carries the wait keys in its live
// snapshot meta and never in the persisted one.
func TestWaitKeysAreLiveOnly(t *testing.T) {
	p := &PaneActor{meta: map[string]string{"keep": "1"}}
	p.wait = waitsign.State{Sign: waitsign.Ask, Since: time.UnixMilli(5)}
	if got := p.snapshotMeta(false)[domain.PaneMetaWaitSign]; got != "ask" {
		t.Fatalf("live snapshot wait.sign = %q, want ask", got)
	}
	if _, ok := p.snapshotMeta(true)[domain.PaneMetaWaitSign]; ok {
		t.Fatal("persisted snapshot carries wait.sign")
	}
}

// Arrow refs come from transcript text, so the meta keeps at most
// waitMaxRefs of them, newest first, and drops a ref longer than
// waitMaxRefLen (security-lead-rysh-code 15361 LOW-1).
func TestWaitSignMetaCapsArrowRefs(t *testing.T) {
	t0 := time.UnixMilli(1764637200000)
	var to []waitsign.Arrow
	for i := 0; i < 10; i++ {
		to = append(to, waitsign.Arrow{Pane: fmt.Sprintf("@p%d", i), At: t0})
	}
	long := "@" + strings.Repeat("x", 64)
	got := waitSignMeta(waitsign.State{To: to, From: []waitsign.Arrow{{Pane: long, At: t0}, {Pane: "d47759c9", At: t0}}})
	if want := "@p0,@p1,@p2,@p3,@p4,@p5,@p6,@p7"; got[domain.PaneMetaWaitTo] != want {
		t.Fatalf("wait.to = %q, want %q", got[domain.PaneMetaWaitTo], want)
	}
	if want := "d47759c9"; got[domain.PaneMetaWaitFrom] != want {
		t.Fatalf("wait.from = %q, want %q", got[domain.PaneMetaWaitFrom], want)
	}
}

// Design 123 Reset on visit (WAIT-SH-2): a visit clears the arrows, ? Reply,
// ? Ask and ! Allow from the title; the same wait does not come back, a new
// one does, and the running-command sign stays.
func TestVisitClearsTheTitleNotifications(t *testing.T) {
	t0 := time.UnixMilli(1764637200000)
	p := &PaneActor{meta: map[string]string{}, pub: msg.NewNATSPublisher(newABLATestNATS(t), msg.DefaultCodecRegistry())}
	p.wait = waitsign.State{Sign: waitsign.Reply, Since: t0,
		To: []waitsign.Arrow{{Pane: "@release", At: t0}}, From: []waitsign.Arrow{{Pane: "d47759c9", At: t0}}}
	p.noteVisit(t0.Add(time.Second))
	if got := waitSignMeta(p.waitShown()); len(got) != 0 {
		t.Fatalf("after the visit: got %v, want nothing", got)
	}
	p.applyWait(p.wait) // the same wait polled again
	if got := waitSignMeta(p.waitShown()); len(got) != 0 {
		t.Fatalf("the same wait came back: %v", got)
	}
	p.applyWait(waitsign.State{Sign: waitsign.Ask, Since: t0.Add(2 * time.Second)})
	if got := waitSignMeta(p.waitShown())[domain.PaneMetaWaitSign]; got != "ask" {
		t.Fatalf("a new question after the visit: wait.sign = %q, want ask", got)
	}

	p.applyWait(waitsign.State{Sign: waitsign.Shell, Since: t0})
	p.noteVisit(t0.Add(3 * time.Second))
	if got := waitSignMeta(p.waitShown())[domain.PaneMetaWaitSign]; got != "shell" {
		t.Fatalf("a running command after the visit: wait.sign = %q, want shell", got)
	}
	p.attn.prompt, p.attn.promptSince = true, t0.Add(time.Second).UnixMilli()
	if got := waitSignMeta(p.waitShown()); len(got) != 0 {
		t.Fatalf("a permission prompt seen at the visit: got %v, want nothing", got)
	}
	p.attn.promptSince = t0.Add(4 * time.Second).UnixMilli()
	if got := waitSignMeta(p.waitShown())[domain.PaneMetaWaitSign]; got != "allow" {
		t.Fatalf("a new permission prompt: wait.sign = %q, want allow", got)
	}
}

// The workspace sends MsgPaneVisited to the pane that got focus: when focus
// moved to it (keys, tab switch, click, web UI), or a click or the web UI
// focused it again by id. Nothing else is a visit.
func TestWorkspaceTellsTheFocusedPaneItWasVisited(t *testing.T) {
	nc := newABLATestNATS(t)
	codecs := msg.DefaultCodecRegistry()
	w := &WorkspaceActor{pub: msg.NewNATSPublisher(nc, codecs)}
	inbox := map[string]chan []byte{"pane-a": make(chan []byte, 4), "pane-b": make(chan []byte, 4)}
	for id, ch := range inbox {
		ch := ch
		sub, err := nc.Subscribe(msg.T("pane", id, "inbox"), func(m *nats.Msg) { ch <- m.Data })
		if err != nil {
			t.Fatalf("subscribe: %v", err)
		}
		defer sub.Unsubscribe()
	}
	visited := func(id string) bool {
		_ = nc.Flush()
		select {
		case d := <-inbox[id]:
			tag, _ := ansaDecode(t, codecs, d)
			return tag == msg.TagPaneVisited
		case <-time.After(300 * time.Millisecond):
			return false
		}
	}

	w.activePaneID = "pane-b"
	w.notePaneVisit("pane-a", &msg.MsgFocusPane{Direction: msg.DirRight})
	if !visited("pane-b") {
		t.Fatal("focus moved to pane-b: no visit sent")
	}
	w.notePaneVisit("pane-b", &msg.MsgFocusPaneByID{ID: "pane-b"})
	if !visited("pane-b") {
		t.Fatal("pane-b clicked again: no visit sent")
	}
	w.notePaneVisit("pane-b", &msg.MsgPaneSetMeta{Key: "k", Value: "v"})
	w.notePaneVisit("pane-b", &msg.MsgFocusPaneByID{ID: "pane-a"})
	w.activePaneID = ""
	w.notePaneVisit("pane-b", &msg.MsgFocusNextTab{})
	if visited("pane-a") || visited("pane-b") {
		t.Fatal("a visit was sent with no focus change")
	}
}
