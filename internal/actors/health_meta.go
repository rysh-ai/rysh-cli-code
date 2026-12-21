// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/waitsign"
)

// health_meta.go — AGENT-HEALTH live keys (domain.PaneMetaHealth*): the wait
// watcher's parser also keeps whether a turn is open, when the transcript last
// moved and the turn's tool-call hashes; live snapshots carry them for the
// needs-you notifier (needsyou.HealthSamplesFromTabs). Never persisted, never
// transcript text.

// paneHealthMsg carries the watcher's health keys onto the pane's mailbox.
type paneHealthMsg struct{ m map[string]string }

// applyHealth records the keys and repaints on a change.
func (p *PaneActor) applyHealth(m map[string]string) {
	if maps.Equal(m, p.health) {
		return
	}
	p.health = m
	p.notifyLayoutDirty()
}

// sendHealth posts m onto the mailbox.
func (p *PaneActor) sendHealth(m map[string]string) {
	if f, ok := p.healthSend.Load().(func(map[string]string)); ok && f != nil {
		f(m)
	}
}

// healthMeta is h as live keys: the turn flag, the last line time to the
// minute (a busy pane changes it at most once a minute), and the calls only
// while a repeat forms (the trailing run of equal hashes, two or more), so a
// pane doing varied work does not repaint the layout on every tool call.
func healthMeta(h waitsign.Health) map[string]string {
	if h.LastAt.IsZero() {
		return nil
	}
	out := map[string]string{domain.PaneMetaHealthLast: strconv.FormatInt(h.LastAt.Truncate(time.Minute).UnixMilli(), 10)}
	if h.TurnOpen {
		out[domain.PaneMetaHealthTurn] = "open"
	}
	if n := len(h.Calls); n >= 2 {
		i := n - 1
		for i > 0 && h.Calls[i-1] == h.Calls[n-1] {
			i--
		}
		if run := h.Calls[i:]; len(run) >= 2 {
			out[domain.PaneMetaHealthCalls] = strings.Join(run, ",")
		}
	}
	return out
}
