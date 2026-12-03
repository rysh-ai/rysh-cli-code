// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// usageHistoryRequestWorkspace is a workspace actor whose MsgUsageHistoryRequest
// reads a fixture through readUsageHistory, which waits on release.
func usageHistoryRequestWorkspace(t *testing.T, readErr error) (*WorkspaceActor, chan struct{}, *int) {
	t.Helper()
	ryshDir := filepath.Join(t.TempDir(), "project-x", ".rysh")
	w := &WorkspaceActor{cfg: config.Config{RyshDir: ryshDir}}
	release := make(chan struct{})
	reads := 0
	origRead, origOpts, origLedger := readUsageHistory, usageHistoryOptions, readLedgerDays
	t.Cleanup(func() { readUsageHistory, usageHistoryOptions, readLedgerDays = origRead, origOpts, origLedger })
	readLedgerDays = func(*msg.NATSPublisher, int) []usagehist.LedgerDay {
		return []usagehist.LedgerDay{
			{Day: "2026-11-21", Source: "agent", Harness: "rysh", In: 10, Out: 1, Calls: 1, CostMicroUSD: 5000, CostKnown: true},
			{Day: "2026-11-21", Source: "proxy", Harness: "claude", In: 1000, Out: 100, Calls: 1, CostMicroUSD: 22500, CostKnown: true},
		}
	}
	usageHistoryOptions = func() usagehist.Options { return usagehist.Options{} }
	readUsageHistory = func(o usagehist.Options) (usagehist.Scan, error) {
		reads++
		<-release
		if readErr != nil {
			return usagehist.Scan{}, readErr
		}
		return usagehist.Scan{From: "2026-11-16", To: "2026-11-22", Files: 2,
			SkippedFiles: []string{"/home/someone/.claude/projects/-home-someone-secret-project/abc.jsonl"},
			Rows: []usagehist.Row{
				{Day: "2026-11-21", Harness: "claude", Model: "claude-opus-4-8", Workspace: "/home/someone/work/alpha", In: 1000, Out: 100, Replies: 1, CostMicroUSD: 22500, CostKnown: true},
				{Day: "2026-11-22", Harness: "codex", Model: "gpt-5.5-codex", Workspace: "", In: 5, Out: 1, Replies: 1},
			}}, nil
	}
	return w, release, &reads
}

func askUsageHistory(t *testing.T, w *WorkspaceActor, days int) <-chan *msg.MsgUsageHistoryReply {
	t.Helper()
	got := make(chan *msg.MsgUsageHistoryReply, 1)
	done := make(chan struct{})
	go func() {
		w.handleUsageHistoryRequest(&msg.MsgUsageHistoryRequest{Days: days}, func(r *msg.MsgUsageHistoryReply) { got <- r })
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("MsgUsageHistoryRequest held the workspace mailbox while it read the records")
	}
	return got
}

func waitUsageReply(t *testing.T, got <-chan *msg.MsgUsageHistoryReply) *msg.MsgUsageHistoryReply {
	t.Helper()
	select {
	case r := <-got:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("no MsgUsageHistoryReply")
		return nil
	}
}

func TestUsageHistoryRequestAnswersTheJoinedRowsWithShortWorkspaces(t *testing.T) {
	w, release, _ := usageHistoryRequestWorkspace(t, nil)
	got := askUsageHistory(t, w, 7)
	close(release)
	r := waitUsageReply(t, got)
	if r.Error != "" {
		t.Fatalf("error = %q", r.Error)
	}
	var s usagehist.Scan
	if err := json.Unmarshal(r.Scan, &s); err != nil {
		t.Fatalf("scan: %v", err)
	}
	if s.From != "2026-11-16" || s.To != "2026-11-22" || s.Files != 2 {
		t.Errorf("window = %+v", s)
	}
	// Harness rows plus the ledger's own seat; the claude proxy row is the cross-check only.
	if len(s.Rows) != 3 || len(s.ProxySaw) != 1 {
		t.Fatalf("rows %d proxy_saw %d, want 3 and 1: %+v", len(s.Rows), len(s.ProxySaw), s)
	}
	ws := map[string]bool{}
	for _, row := range append(append([]usagehist.Row{}, s.Rows...), s.ProxySaw...) {
		ws[row.Workspace] = true
	}
	for _, want := range []string{"alpha", "project-x", ""} {
		if !ws[want] {
			t.Errorf("workspace %q missing from %v", want, ws)
		}
	}
	// A full path never leaves the daemon by this route (design 096 T-1): not a
	// workspace, not a skipped file, nowhere in the reply.
	if strings.Contains(string(r.Scan), "/home/someone") || strings.Contains(string(r.Scan), "secret-project") {
		t.Errorf("reply carries a full path: %s", r.Scan)
	}
	if len(s.SkippedFiles) != 1 || s.SkippedFiles[0] != "abc.jsonl" {
		t.Errorf("skipped files = %v, want the file name only", s.SkippedFiles)
	}
}

func TestUsageHistoryRequestTakesOnlyTheCLIWindows(t *testing.T) {
	w, release, reads := usageHistoryRequestWorkspace(t, nil)
	close(release)
	for _, days := range []int{0, 1, 14, 31, 91, -7} {
		r := waitUsageReply(t, askUsageHistory(t, w, days))
		if r.Error == "" || len(r.Scan) != 0 {
			t.Errorf("days %d: reply %+v, want a refusal", days, r)
		}
	}
	if *reads != 0 {
		t.Errorf("a refused window read the records %d times", *reads)
	}
}

func TestUsageHistoryRequestReadsOneScanAtATime(t *testing.T) {
	w, release, reads := usageHistoryRequestWorkspace(t, nil)
	first := askUsageHistory(t, w, 30)
	deadline := time.Now().Add(2 * time.Second)
	for !usageHistoryBusy.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	second := waitUsageReply(t, askUsageHistory(t, w, 7))
	if !strings.Contains(second.Error, "already") {
		t.Errorf("second request while reading: %+v", second)
	}
	close(release)
	if r := waitUsageReply(t, first); r.Error != "" {
		t.Errorf("first request: %q", r.Error)
	}
	if *reads != 1 {
		t.Errorf("reads = %d, want 1", *reads)
	}
	if r := waitUsageReply(t, askUsageHistory(t, w, 7)); r.Error != "" {
		t.Errorf("after the first finished: %q", r.Error)
	}
}

func TestUsageHistoryRequestSaysWhenTheReadFails(t *testing.T) {
	// UH-1 (security-lead ledger 560): the read error can name a full path;
	// the viewer gets a fixed message and the terminal command for the reason.
	w, release, _ := usageHistoryRequestWorkspace(t, errors.New("open /home/someone/.claude/projects/-home-someone-secret-project/abc.jsonl: permission denied"))
	got := askUsageHistory(t, w, 30)
	close(release)
	r := waitUsageReply(t, got)
	if r.Error == "" || len(r.Scan) != 0 {
		t.Fatalf("reply = %+v, want an error and no scan", r)
	}
	if strings.Contains(r.Error, "/home/someone") || strings.Contains(r.Error, "secret-project") || strings.Contains(r.Error, "permission denied") {
		t.Errorf("error passes the read error through: %q", r.Error)
	}
	if !strings.Contains(r.Error, "rysh usage history") {
		t.Errorf("error = %q, want it to name rysh usage history for the reason", r.Error)
	}
}

func TestUsageHistoryMessagesRoundTripTheCodec(t *testing.T) {
	reg := msg.DefaultCodecRegistry()
	for _, m := range []any{&msg.MsgUsageHistoryRequest{Days: 7}, &msg.MsgUsageHistoryReply{Scan: json.RawMessage(`{"from":"a"}`)}} {
		tag := reg.TagOf(m)
		if tag == "" {
			t.Fatalf("%T is not registered", m)
		}
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		back, err := reg.Decode(tag, data)
		if err != nil {
			t.Fatalf("decode %T: %v", m, err)
		}
		again, _ := json.Marshal(back)
		if string(again) != string(data) {
			t.Errorf("%T round trip: %s != %s", m, again, data)
		}
	}
}
