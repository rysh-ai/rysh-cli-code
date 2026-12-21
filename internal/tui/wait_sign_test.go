// SPDX-License-Identifier: Apache-2.0

package tui

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

var waitNow = time.Date(2026, 12, 2, 1, 40, 0, 0, time.UTC)

func waitMeta(sign string, ago time.Duration, extra ...string) map[string]string {
	m := map[string]string{
		domain.PaneMetaWaitSign:  sign,
		domain.PaneMetaWaitSince: strconv.FormatInt(waitNow.Add(-ago).UnixMilli(), 10),
	}
	for i := 0; i+1 < len(extra); i += 2 {
		m[extra[i]] = extra[i+1]
	}
	return m
}

func TestWaitTitleLabelShellRevolvesWithElapsedMinutes(t *testing.T) {
	var got []string
	for f := 0; f < 5; f++ {
		l, c, blink, ok := waitTitleLabel(waitMeta("shell", 4*time.Minute+10*time.Second), waitNow, f)
		if !ok || blink || c != waitShellColor {
			t.Fatalf("frame %d: ok=%v blink=%v colour=%v", f, ok, blink, c)
		}
		got = append(got, l)
	}
	want := []string{`| 4m`, `/ 4m`, `- 4m`, `\ 4m`, `| 4m`}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("frames %q, want %q", got, want)
	}
}

func TestWaitTitleLabelShellWithETAShowsMinutesLeft(t *testing.T) {
	meta := waitMeta("shell", 2*time.Minute, domain.PaneMetaWaitETA, strconv.Itoa(int((6*time.Minute + 30*time.Second).Milliseconds())))
	if l, _, _, _ := waitTitleLabel(meta, waitNow, 1); l != "/ ~5m" {
		t.Fatalf("got %q, want %q (6m30 ETA, 2m gone, rounded up)", l, "/ ~5m")
	}
	// Past its ETA: elapsed again, no tilde.
	meta = waitMeta("shell", 9*time.Minute, domain.PaneMetaWaitETA, strconv.Itoa(int((6 * time.Minute).Milliseconds())))
	if l, _, _, _ := waitTitleLabel(meta, waitNow, 1); l != "/ 9m" {
		t.Fatalf("got %q, want %q", l, "/ 9m")
	}
}

func TestWaitTitleLabelAskAllowReply(t *testing.T) {
	cases := []struct {
		sign  string
		want  string
		color any
		blink bool
	}{
		{"ask", "? Ask 3m", waitAskColor, true},
		{"allow", "! Allow 3m", waitAllowColor, true},
		{"reply", "? Reply", waitAskColor, false},
	}
	for _, c := range cases {
		l, col, blink, ok := waitTitleLabel(waitMeta(c.sign, 3*time.Minute+5*time.Second), waitNow, 0)
		if !ok || l != c.want || col != c.color || blink != c.blink {
			t.Fatalf("%s: got %q %v blink=%v ok=%v, want %q %v blink=%v", c.sign, l, col, blink, ok, c.want, c.color, c.blink)
		}
	}
}

func TestWaitTitleLabelNoSign(t *testing.T) {
	for _, meta := range []map[string]string{nil, {}, {domain.PaneMetaWaitSign: "bogus"}} {
		if _, _, _, ok := waitTitleLabel(meta, waitNow, 0); ok {
			t.Fatalf("meta %v: want no sign", meta)
		}
	}
}

func TestPaneBorderTitleShowsTheWaitSignInsteadOfShell(t *testing.T) {
	m := Model{waitNow: func() time.Time { return waitNow }, waitFrame: 1}
	p := domain.PaneSnapshot{ID: "p1", Title: "abc", Meta: waitMeta("shell", time.Minute)}
	if got := m.paneBorderTitle(p); !strings.Contains(got, "| / 1m") || strings.Contains(got, "Shell") {
		t.Fatalf("title %q, want the revolving sign in place of Shell", got)
	}
	p.Meta = nil
	if got := m.paneBorderTitle(p); !strings.Contains(got, "| Shell..") {
		t.Fatalf("title %q, want Shell as today", got)
	}
}

// arrowModel is a workspace snapshot as the daemon sends it: stack positions
// are not filled in (only the drawn-pane helpers number a stack).
func arrowModel() Model {
	stack := func(n int, named map[int][2]string) domain.PaneGroupSnapshot {
		g := domain.PaneGroupSnapshot{}
		for i := 0; i < n; i++ {
			p := domain.PaneSnapshot{ID: fmt.Sprintf("ffffffff-%04d", i)}
			if v, ok := named[i]; ok {
				p.ID, p.GivenName = v[0], v[1]
			}
			g.Panes = append(g.Panes, p)
		}
		return g
	}
	tab := domain.TabSnapshot{ID: "t1", Lanes: []domain.LaneSnapshot{
		{ID: "l1", PaneGroups: []domain.PaneGroupSnapshot{stack(17, map[int][2]string{
			0: {"aaaaaaaa-1111", "release"}, 16: {"bbbbbbbb-2222", "security"}})}},
		{ID: "l2", PaneGroups: []domain.PaneGroupSnapshot{stack(5, map[int][2]string{
			3: {"cccccccc-3333", "rysh-roadmap"}})}},
	}}
	return Model{snapshot: domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{tab}}}
}

// Founder bug 2026-12-02 10:44Z: a message from rysh-roadmap, pane [4] of
// lane 1's stack, showed "<L1-1" on the receiver. The arrow names the pane by
// the number its title shows: its place among the stack's drawn panes.
func TestPaneArrowLabelUsesTheTitleNumber(t *testing.T) {
	lane1 := domain.PaneGroupSnapshot{Panes: []domain.PaneSnapshot{
		{ID: "11111111-0000", GivenName: "competitor-watchdog"},
		{ID: "22222222-0000", Hidden: true},
		{ID: "33333333-0000"}, {ID: "44444444-0000"},
		{ID: "d47759c9-0000", GivenName: "rysh-roadmap"},
	}}
	lane4 := domain.PaneGroupSnapshot{Panes: []domain.PaneSnapshot{
		{ID: "55555555-0000"}, {ID: "66666666-0000"}, {ID: "274d31af-0000", GivenName: "cli-core"}}}
	tab := domain.TabSnapshot{ID: "root", Lanes: []domain.LaneSnapshot{
		{ID: "l1", PaneGroups: []domain.PaneGroupSnapshot{lane1, {Panes: []domain.PaneSnapshot{{ID: "77777777-0000"}}}}},
		{ID: "l2"}, {ID: "l3"},
		{ID: "l4", PaneGroups: []domain.PaneGroupSnapshot{lane4}},
	}}
	m := Model{snapshot: domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{tab}}}
	if got := m.paneArrowLabel(domain.PaneSnapshot{Meta: map[string]string{domain.PaneMetaWaitFrom: "d47759c9"}}); got != "<L1-4" {
		t.Fatalf("receiver: got %q, want <L1-4 (the sender's [4/4] title number)", got)
	}
	if got := m.paneArrowLabel(domain.PaneSnapshot{Meta: map[string]string{domain.PaneMetaWaitTo: "274d31af"}}); got != ">L4-3" {
		t.Fatalf("sender: got %q, want >L4-3", got)
	}
	if got := m.paneArrowLabel(domain.PaneSnapshot{Meta: map[string]string{domain.PaneMetaWaitTo: "@cli-core,22222222"}}); got != ">L4-3+1" {
		t.Fatalf("by name: got %q, want >L4-3+1", got)
	}
	if got := m.paneArrowLabel(domain.PaneSnapshot{Meta: map[string]string{domain.PaneMetaWaitTo: "22222222"}}); got != "" {
		t.Fatalf("a hidden pane: got %q, want nothing (no title number to name)", got)
	}
}

func TestPaneArrowLabelResolvesLaneAndPane(t *testing.T) {
	m := arrowModel()
	p := domain.PaneSnapshot{ID: "me", Meta: map[string]string{
		domain.PaneMetaWaitTo:   "@security,aaaaaaaa,@nobody",
		domain.PaneMetaWaitFrom: "cccccccc",
	}}
	if got := m.paneArrowLabel(p); got != ">L1-17+2 <L2-4" {
		t.Fatalf("got %q, want %q", got, ">L1-17+2 <L2-4")
	}
	p.Meta = map[string]string{domain.PaneMetaWaitFrom: "cccccccc,bbbbbbbb"}
	if got := m.paneArrowLabel(p); got != "<L2-4+1" {
		t.Fatalf("got %q, want %q", got, "<L2-4+1")
	}
	p.Meta = map[string]string{domain.PaneMetaWaitTo: "@nobody"}
	if got := m.paneArrowLabel(p); got != "" {
		t.Fatalf("got %q, want nothing for an unknown pane", got)
	}
}

func TestPaneBorderTitleCarriesArrows(t *testing.T) {
	m := arrowModel()
	p := domain.PaneSnapshot{ID: "me", Title: "abc", Meta: map[string]string{domain.PaneMetaWaitTo: "@release"}}
	if got := m.paneBorderTitle(p); !strings.HasSuffix(got, " | >L1-1") {
		t.Fatalf("title %q, want it to end with the arrow", got)
	}
}
