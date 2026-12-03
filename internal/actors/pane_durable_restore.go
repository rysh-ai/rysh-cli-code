// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// pane_durable_restore.go — session-persist RC-1 (rr-order-193, 2026-11-12).
//
// A restoring pane reads two KV records: the big snapshot (`<id>`) and the
// durable-meta sidecar (`<id>.meta`). Both reads used to treat ANY error as
// "nothing stored". On the founder's v0.2.18 reload the restarting daemon was
// also bringing up the shared NATS server and ~66 panes at once on a loaded
// Mac; panes whose reads did not get an answer came back with no given-name
// and no meta — so no agent stamp and no claude — and their next write
// replaced the good stored record with the blank one, making the loss stick.
//
// The rule now: "not found" is absence; any other error is "unread". An
// unread record is retried in the background and is never overwritten until it
// has been read — the same rule ##cron has followed since its own boot-time
// read failure (cronScheduler.loaded).

const (
	// restoreReadAttempts/restoreReadBackoff bound the boot-time retry of one
	// read: 0, 200 ms, 400 ms. Short, because it runs on the restoring pane
	// group's mailbox; the background reload below covers longer outages.
	restoreReadAttempts = 3
	restoreReadBackoff  = 200 * time.Millisecond

	// durableReloadEvery/durableReloadRetries bound the background reload of
	// an unread pane: every 5 s for 10 minutes. A store that is still silent
	// after that is broken, and the pane stays unwritten for the life of the
	// daemon rather than destroy what the store may still hold.
	durableReloadEvery   = 5 * time.Second
	durableReloadRetries = 120
)

// kvAbsent reports whether a KV read error means nothing is stored under the
// key, as opposed to the store not answering.
func kvAbsent(err error) bool {
	return errors.Is(err, nats.ErrKeyNotFound) || errors.Is(err, nats.ErrKeyDeleted)
}

// restoreRead reads one key for a restoring pane. It retries a read that
// failed for any reason but absence; a nil entry with a kvAbsent error means
// nothing is stored.
func restoreRead(kv nats.KeyValue, key string) (nats.KeyValueEntry, error) {
	return restoreReadN(kv, key, restoreReadAttempts)
}

// workspaceReadAttempts is restoreReadN's patience for the workspace layout:
// 0.2+0.4+0.8+1.6+3.2 s of backoff. It is read once, at start, and losing it
// costs every tab.
const workspaceReadAttempts = 6

// restoreReadN is restoreRead with an explicit number of attempts.
func restoreReadN(kv nats.KeyValue, key string, attempts int) (nats.KeyValueEntry, error) {
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			time.Sleep(restoreReadBackoff << (attempt - 1))
		}
		var entry nats.KeyValueEntry
		if entry, err = kv.Get(key); err == nil || kvAbsent(err) {
			return entry, err
		}
	}
	return nil, err
}

// paneDurableReloadMsg re-enters the pane's mailbox to retry reading the
// records restore could not. In-process only, like panePersistTickMsg.
type paneDurableReloadMsg struct{ left int }

// noteUnreadMetaEdit remembers a meta change made while the sidecar is unread,
// so the reload can put it on top of what was stored. "" deletes, as in setMeta.
func (p *PaneActor) noteUnreadMetaEdit(key, value string) {
	if !p.metaUnread.Load() {
		return
	}
	if p.unreadMetaEdits == nil {
		p.unreadMetaEdits = map[string]string{}
	}
	p.unreadMetaEdits[key] = value
}

// noteUnreadNameEdit is noteUnreadMetaEdit for the given-name.
func (p *PaneActor) noteUnreadNameEdit(name string) {
	if !p.metaUnread.Load() {
		return
	}
	p.unreadNameEdit = &name
}

// scheduleDurableReload arms the next background read of an unread pane.
func (p *PaneActor) scheduleDurableReload(ctx actor.Context, left int) {
	if left <= 0 {
		return
	}
	self, system := ctx.Self(), ctx.ActorSystem()
	if self == nil || system == nil {
		return
	}
	time.AfterFunc(durableReloadEvery, func() {
		system.Root.Send(self, &paneDurableReloadMsg{left: left})
	})
}

// handleDurableReload retries the unread records once and re-arms itself until
// both are read or the retries run out.
func (p *PaneActor) handleDurableReload(ctx actor.Context, m *paneDurableReloadMsg) {
	if p.removed.Load() || (!p.snapUnread.Load() && !p.metaUnread.Load()) {
		return
	}
	if p.reloadDurable() {
		return
	}
	if m.left > 1 {
		p.scheduleDurableReload(ctx, m.left-1)
		return
	}
	slog.Warn("pane: stored state still unreadable — this pane will not be persisted until the daemon restarts, so what is stored is kept",
		"pane", p.id)
}

// reloadDurable makes one attempt to read the unread records and merge them
// into the live pane. It reports whether nothing is left unread.
func (p *PaneActor) reloadDurable() bool {
	if p.kvStore == nil {
		p.snapUnread.Store(false)
		p.metaUnread.Store(false)
		return true
	}
	var stored *domain.PaneSnapshot
	if p.snapUnread.Load() || p.metaUnread.Load() {
		entry, err := p.kvStore.Get(p.id)
		switch {
		case err == nil:
			var s domain.PaneSnapshot
			if json.Unmarshal(entry.Value(), &s) == nil {
				stored = &s
			}
		case !kvAbsent(err):
			return false
		}
	}
	if p.metaUnread.Load() {
		entry, err := p.kvStore.Get(p.id + paneMetaKVSuffix)
		var base paneMetaKV
		switch {
		case err == nil:
			if json.Unmarshal(entry.Value(), &base) != nil && stored != nil {
				base = paneMetaKV{GivenName: stored.GivenName, Meta: stored.Meta}
			}
		case kvAbsent(err):
			// A pane persisted before the sidecar existed keeps its identity in
			// the big snapshot only.
			if stored != nil {
				base = paneMetaKV{GivenName: stored.GivenName, Meta: withoutAttentionMeta(stored.Meta)}
			}
		default:
			return false
		}
		p.applyReloadedIdentity(base)
	}
	if p.snapUnread.Load() {
		if stored != nil {
			p.mergeReloadedSnapshot(*stored)
		}
		p.snapUnread.Store(false)
		p.kvDirty = true
		p.kvBuffersDirty = true
		p.flushKV()
	}
	slog.Info("pane: stored state read after a failed restore read; merged and persisted", "pane", p.id)
	// The resume sweep skipped this pane at boot: it had no agent stamp yet.
	if p.pub != nil && strings.TrimSpace(p.meta[metaAgentNative]) != "" {
		_ = p.pub.Send(msg.T("ws", "inbox"), &msg.MsgResumeNativeAgents{Retries: nativeResumeRetries})
	}
	return true
}

// applyReloadedIdentity puts the stored name and meta under the edits made
// while they were unread, then persists the result.
func (p *PaneActor) applyReloadedIdentity(base paneMetaKV) {
	meta := make(map[string]string, len(base.Meta)+len(p.unreadMetaEdits))
	for k, v := range base.Meta {
		meta[k] = v
	}
	for k, v := range p.unreadMetaEdits {
		if v == "" {
			delete(meta, k)
		} else {
			meta[k] = v
		}
	}
	name := base.GivenName
	if p.unreadNameEdit != nil {
		name = *p.unreadNameEdit
	}
	if len(meta) == 0 {
		meta = nil
	}
	p.givenName = name
	p.meta = meta
	p.unreadMetaEdits = nil
	p.unreadNameEdit = nil
	p.noteMetaChanged()
	p.metaUnread.Store(false)
	p.persistDurableMeta()
}

// mergeReloadedSnapshot folds a big snapshot read late into a pane that is
// already live: stored text and history go BEFORE what the pane has produced
// since, and settings the blank pane only holds by default take the stored
// value. Identity (name, meta) is not touched here — applyReloadedIdentity
// owns it. The provider override is not re-installed: it is wired in Started,
// which has passed; the next restart picks it up from the record this
// persists.
func (p *PaneActor) mergeReloadedSnapshot(s domain.PaneSnapshot) {
	p.output.Set(s.Output + p.output.String())
	p.shellOutput.Set(s.ShellOutput + p.shellOutput.String())
	p.aiOutput.Set(s.AIOutput + p.aiOutput.String())
	p.ryshOutput.Set(s.RyshOutput + p.ryshOutput.String())
	p.chatOutput.Set(s.ChatOutput + p.chatOutput.String())
	p.externalOutput.Set(s.ExternalOutput + p.externalOutput.String())
	limit := p.historyLimit()
	p.mergedHistory = lastNHistory(append(append([]string{}, s.MergedHistory...), p.mergedHistory...), limit)
	p.shellHistory = lastNHistory(append(append([]string{}, s.ShellHistory...), p.shellHistory...), limit)
	p.promptHistory = lastNHistory(append(append([]string{}, s.PromptHistory...), p.promptHistory...), limit)
	p.ryshHistory = lastNHistory(append(append([]string{}, s.RyshHistory...), p.ryshHistory...), limit)
	p.chatHistory = lastNHistory(append(append([]string{}, s.ChatHistory...), p.chatHistory...), limit)
	p.externalHistory = lastNHistory(append(append([]string{}, s.ExternalHistory...), p.externalHistory...), limit)
	if len(p.conversations) == 0 || allConversationsEmpty(p.conversations) {
		p.restoreConversations(s)
	}
	// A pane the human took off screen stays off it (see RestoreState).
	if s.Hidden {
		p.hidden = true
	}
	if s.PreferredMode != "" && p.preferredMode == "" {
		p.preferredMode = s.PreferredMode
	}
	if p.lastCommand == "" {
		p.lastCommand = s.LastCommand
	}
}

func allConversationsEmpty(c map[msg.ConversationType][]*msg.ConversationMessage) bool {
	for _, v := range c {
		if len(v) > 0 {
			return false
		}
	}
	return true
}
