// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/provider"
)

// seatUsageProvider wraps a planner or judge seat (G14) so each call's tokens
// go to the usage ledger as a record of the run's pane with that seat. Task
// stays empty: the ledger labels it from the pane, exactly as it labels the
// worker's own records, so a task's cost by seat adds up.
func seatUsageProvider(pub *msg.NATSPublisher, execID, seat string, p provider.Provider) provider.Provider {
	if pub == nil || p == nil {
		return p
	}
	return provider.WithUsage(p, func(u provider.UsageReport) {
		_ = pub.SendUsageRecord(&msg.MsgUsageRecord{
			PaneID: execID, Seat: seat, Provider: u.Provider, Model: u.Model, Source: msg.UsageSourceAgent,
			InTokens: u.InTokens, OutTokens: u.OutTokens, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite,
			TS: time.Now(),
		})
	})
}
