// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"fmt"
	"sync"
	"time"
)

const (
	// ReplyLimitPerHour caps progress and start notes on one ticket.
	ReplyLimitPerHour = 10
	// ReplyMinGap is the least time between two of them.
	ReplyMinGap = 60 * time.Second
)

// ReplyLimiter keeps progress and start notes on a ticket from flooding it.
// ##trigger done is never limited. The zero value is ready to use.
type ReplyLimiter struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

// Allow records a post on key (trigger + ticket) at now, or refuses it.
func (l *ReplyLimiter) Allow(key string, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string][]time.Time{}
	}
	var kept []time.Time
	for _, at := range l.sent[key] {
		if now.Sub(at) < time.Hour {
			kept = append(kept, at)
		}
	}
	if n := len(kept); n > 0 && now.Sub(kept[n-1]) < ReplyMinGap {
		l.sent[key] = kept
		return fmt.Errorf("reply limit: one progress note per %s on a ticket", ReplyMinGap)
	}
	if len(kept) >= ReplyLimitPerHour {
		l.sent[key] = kept
		return fmt.Errorf("reply limit: at most %d progress notes an hour on a ticket", ReplyLimitPerHour)
	}
	l.sent[key] = append(kept, now)
	return nil
}
