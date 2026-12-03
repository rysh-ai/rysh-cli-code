// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// costHistoryWorkspace is a workspace actor whose ##cost history reads a
// fixture through readUsageHistory, which waits on release.
func costHistoryWorkspace(t *testing.T) (*WorkspaceActor, <-chan string, chan struct{}) {
	t.Helper()
	nc := startInProcessNATS(t)
	w := &WorkspaceActor{pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()), cfg: config.Config{RyshDir: t.TempDir()}}
	release := make(chan struct{})
	origRead, origOpts, origLedger, origBudgets := readUsageHistory, usageHistoryOptions, readLedgerDays, readBudgets
	t.Cleanup(func() {
		readUsageHistory, usageHistoryOptions, readLedgerDays, readBudgets = origRead, origOpts, origLedger, origBudgets
	})
	readLedgerDays = func(*msg.NATSPublisher, int) []usagehist.LedgerDay { return nil }
	readBudgets = func(*msg.NATSPublisher) []msg.UsageCeiling { return nil }
	usageHistoryOptions = func() usagehist.Options { return usagehist.Options{} }
	readUsageHistory = func(o usagehist.Options) (usagehist.Scan, error) {
		<-release
		return usagehist.Scan{From: "2026-11-16", To: "2026-11-22", Rows: []usagehist.Row{
			{Day: "2026-11-21", Harness: "claude", Model: "claude-opus-4-8", Workspace: "/w/alpha", In: 1000, Out: 100, Replies: 1, CostMicroUSD: 22500, CostKnown: true},
		}}, nil
	}
	got := make(chan string, 4)
	sub, err := nc.Subscribe(msg.T("pane", "pA", "output", string(msg.ConvRysh)), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		_ = json.Unmarshal(m.Data, &env)
		var app msg.MsgConversationAppend
		_ = json.Unmarshal(env.Payload, &app)
		if app.Message != nil {
			got <- app.Message.Content
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return w, got, release
}

func TestCostHistoryAnswersAtOnceAndPostsTheTableToThePane(t *testing.T) {
	w, got, release := costHistoryWorkspace(t)
	var out strings.Builder
	done := make(chan struct{})
	go func() { w.handleCostCommand(&out, "pA", []string{"history", "7"}); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("##cost history held the workspace mailbox while it read the records")
	}
	if !strings.Contains(out.String(), "background") {
		t.Errorf("immediate answer = %q, want it to say the table follows", out.String())
	}
	close(release)
	select {
	case text := <-got:
		for _, want := range []string{"claude-opus-4-8", "list-price equivalent", "reported by your machine"} {
			if !strings.Contains(text, want) {
				t.Errorf("pane table lacks %q:\n%s", want, text)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the table never reached the pane")
	}
}

func TestCostHistoryCSVGoesToReportsAndNeverOverwrites(t *testing.T) {
	w, got, release := costHistoryWorkspace(t)
	close(release)
	var out strings.Builder
	w.handleCostCommand(&out, "pA", []string{"history", "30", "csv"})
	var text string
	select {
	case text = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no CSV result reached the pane")
	}
	files, _ := filepath.Glob(filepath.Join(w.cfg.RyshDir, "reports", "usage-history-30d-*.csv"))
	if len(files) != 1 {
		t.Fatalf("csv files = %v (pane said %q)", files, text)
	}
	if !strings.Contains(text, files[0]) {
		t.Errorf("pane result %q does not name %s", text, files[0])
	}
	data, _ := os.ReadFile(files[0])
	if !strings.HasPrefix(string(data), "day,harness,model,workspace,") || strings.Contains(string(data), "/w/alpha") {
		t.Fatalf("csv = %q", data)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(files[0]); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
		}
	}
}

func TestCostHistoryRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{{"history", "14"}, {"history", "by", "member"}, {"history", "nope"}, {"history", "by"}} {
		if _, _, _, _, err := parseCostHistoryArgs(args[1:]); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	days, hours, by, csv, err := parseCostHistoryArgs([]string{"90", "by", "day", "csv"})
	if err != nil || days != 90 || hours != 0 || by != "day" || !csv {
		t.Fatalf("parse = (%d %d %q %v %v)", days, hours, by, csv, err)
	}
	days, hours, by, csv, err = parseCostHistoryArgs(nil)
	if err != nil || days != 30 || hours != 0 || by != "model" || csv {
		t.Fatalf("defaults = (%d %d %q %v %v)", days, hours, by, csv, err)
	}
	// T3-6: 24h is the rolling last 24 hours.
	_, hours, _, _, err = parseCostHistoryArgs([]string{"24h"})
	if err != nil || hours != 24 {
		t.Fatalf("24h = (%d %v)", hours, err)
	}
}
