// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/provider"
)

// G14 done-means: a plan: run's planner and judge calls land in the usage
// ledger as records of the run's pane with seat=planner|judge, so a task's
// cost by seat includes them (founder-tools 11-14: without this the plan:
// arm reads cheaper than it is).

type usageSeatFake struct{}

func (usageSeatFake) Name() string                                     { return "fake" }
func (usageSeatFake) Complete(context.Context, string) (string, error) { return "YES", nil }
func (usageSeatFake) CompleteUsage(context.Context, string) (string, provider.UsageReport, error) {
	return "YES", provider.UsageReport{Provider: "anthropic", Model: "claude-opus-5-5", InTokens: 100, OutTokens: 20, Known: true}, nil
}

func TestSeatProviderRecordsUsageWithTheSeat(t *testing.T) {
	nc := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	var mu sync.Mutex
	var got []msg.MsgUsageRecord
	sub, err := nc.Subscribe(msg.UsageSubject("pane1"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagUsageRecord {
			return
		}
		var rec msg.MsgUsageRecord
		if json.Unmarshal(env.Payload, &rec) == nil {
			mu.Lock()
			got = append(got, rec)
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	_ = nc.Flush()

	for _, seat := range []string{msg.SeatPlanner, msg.SeatJudge} {
		if out, err := seatUsageProvider(pub, "pane1", seat, usageSeatFake{}).Complete(context.Background(), "p"); err != nil || out != "YES" {
			t.Fatalf("%q %v", out, err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0].Seat != msg.SeatPlanner || got[1].Seat != msg.SeatJudge {
		t.Fatalf("records %+v", got)
	}
	for _, r := range got {
		if r.PaneID != "pane1" || r.InTokens != 100 || r.OutTokens != 20 || r.Model != "claude-opus-5-5" || r.Provider != "anthropic" || r.Source != msg.UsageSourceAgent || r.Task != "" {
			t.Errorf("record %+v (Task empty: the ledger labels it from the pane, like the worker's records)", r)
		}
	}
}
