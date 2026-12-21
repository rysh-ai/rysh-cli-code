// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"reflect"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/waitsign"
)

// Live keys: the turn flag, the last line time to the minute (so a busy pane
// repaints the layout at most once a minute for it), and the calls only while
// a repeat is forming (the trailing run of equal hashes, two or more).
func TestHealthMeta(t *testing.T) {
	t0 := time.UnixMilli(1764637200000) // a whole minute
	got := healthMeta(waitsign.Health{TurnOpen: true, LastAt: t0.Add(37 * time.Second),
		Calls: []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "bbbbbbbbbbbbbbbb", "bbbbbbbbbbbbbbbb"}})
	want := map[string]string{
		domain.PaneMetaHealthTurn:  "open",
		domain.PaneMetaHealthLast:  "1764637200000",
		domain.PaneMetaHealthCalls: "bbbbbbbbbbbbbbbb,bbbbbbbbbbbbbbbb,bbbbbbbbbbbbbbbb",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := healthMeta(waitsign.Health{LastAt: t0, Calls: []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"}}); !reflect.DeepEqual(got,
		map[string]string{domain.PaneMetaHealthLast: "1764637200000"}) {
		t.Fatalf("closed turn, no repeat: got %v", got)
	}
	if got := healthMeta(waitsign.Health{}); len(got) != 0 {
		t.Fatalf("no transcript: got %v, want nothing", got)
	}
}

func TestRestoredMetaDropsHealthKeys(t *testing.T) {
	meta := map[string]string{domain.PaneMetaHealthTurn: "open", domain.PaneMetaHealthLast: "1", domain.PaneMetaHealthCalls: "x", "keep": "1"}
	if got := withoutAttentionMeta(meta); !reflect.DeepEqual(got, map[string]string{"keep": "1"}) {
		t.Fatalf("got %v, want only keep", got)
	}
}

// The health keys are in the live snapshot meta and never in the persisted one.
func TestHealthKeysAreLiveOnly(t *testing.T) {
	p := &PaneActor{meta: map[string]string{"keep": "1"}}
	p.health = map[string]string{domain.PaneMetaHealthTurn: "open", domain.PaneMetaHealthLast: "1764637200000"}
	if got := p.snapshotMeta(false)[domain.PaneMetaHealthLast]; got != "1764637200000" {
		t.Fatalf("live snapshot health.last = %q, want it", got)
	}
	if got, ok := p.snapshotMeta(true)[domain.PaneMetaHealthTurn]; ok {
		t.Fatalf("persisted snapshot carries health.turn = %q", got)
	}
}
