// SPDX-License-Identifier: Apache-2.0

package actors

// humanoid_pane_tail_audit.go — the durable pane_tail audit (N3a, security-lead
// ledger 242). Every relay is one record in a per-session JetStream stream in
// the proxy audit's form (proxy_audit_actor.go): file-backed, a NATSEnvelope
// per record, 90 days / 100k records. Append-only: the stream denies deletes
// and purges. Metadata only (msg.MsgPaneTailAudit), never pane content.
// Append returns only after JetStream has stored the record; any error is
// returned, and the tool then refuses the relay (fail closed).

import (
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

const (
	paneTailAuditMaxMsgs   = 100_000
	paneTailAuditRetention = 90 * 24 * time.Hour
	paneTailAuditWait      = 3 * time.Second
)

// paneTailAuditStream is the session's audit stream name.
func paneTailAuditStream(session string) string {
	return "rysh-pane-tail-audit-" + sanitizeStreamName(session)
}

// paneTailAuditLog writes and reads the session's pane_tail audit stream. Safe
// for use from the executor's goroutine.
type paneTailAuditLog struct {
	nc      *nats.Conn
	stream  string
	subject string

	mu    sync.Mutex
	ready bool // the stream is known to exist
}

func newPaneTailAuditLog(nc *nats.Conn, session string) *paneTailAuditLog {
	return &paneTailAuditLog{nc: nc, stream: paneTailAuditStream(session), subject: msg.T("humanoid", "pane_tail", "audit")}
}

// open returns a JetStream context with the stream in place, creating the
// stream on first use.
func (l *paneTailAuditLog) open() (nats.JetStreamContext, error) {
	if l == nil || l.nc == nil {
		return nil, fmt.Errorf("pane_tail audit: no message bus")
	}
	js, err := l.nc.JetStream(nats.MaxWait(paneTailAuditWait))
	if err != nil {
		return nil, fmt.Errorf("pane_tail audit: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ready {
		if _, err := js.StreamInfo(l.stream); err != nil {
			if _, err := js.AddStream(&nats.StreamConfig{
				Name:       l.stream,
				Subjects:   []string{l.subject},
				Storage:    nats.FileStorage,
				Retention:  nats.LimitsPolicy,
				Discard:    nats.DiscardOld,
				MaxMsgs:    paneTailAuditMaxMsgs,
				MaxAge:     paneTailAuditRetention,
				DenyDelete: true,
				DenyPurge:  true,
			}); err != nil {
				return nil, fmt.Errorf("pane_tail audit stream: %w", err)
			}
		}
		l.ready = true
	}
	return js, nil
}

// Append stores one relay's record and returns once JetStream has it.
func (l *paneTailAuditLog) Append(humanoid, channel string, a tools.PaneTailAudit) error {
	js, err := l.open()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(msg.MsgPaneTailAudit{
		Humanoid: humanoid, Channel: channel, PaneID: a.PaneID, Lines: a.Lines, Bytes: a.Bytes,
		Redacted: a.Redacted, Withheld: a.Withheld, Truncated: a.Truncated, Time: time.Now().UTC(),
	})
	if err != nil {
		return err
	}
	data, err := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagPaneTailAudit, Payload: payload})
	if err != nil {
		return err
	}
	if _, err := js.Publish(l.subject, data); err != nil {
		return fmt.Errorf("pane_tail audit write: %w", err)
	}
	return nil
}

// Records returns up to limit most recent records, oldest first.
func (l *paneTailAuditLog) Records(limit int) ([]msg.MsgPaneTailAudit, error) {
	js, err := l.open()
	if err != nil {
		return nil, err
	}
	info, err := js.StreamInfo(l.stream)
	if err != nil {
		return nil, err
	}
	last, first := info.State.LastSeq, info.State.FirstSeq
	if last == 0 || limit <= 0 {
		return nil, nil
	}
	start := first
	if last >= uint64(limit) && last-uint64(limit)+1 > start {
		start = last - uint64(limit) + 1
	}
	var out []msg.MsgPaneTailAudit
	for seq := start; seq <= last; seq++ {
		m, err := js.GetMsg(l.stream, seq)
		if err != nil {
			continue
		}
		var env msg.NATSEnvelope
		var rec msg.MsgPaneTailAudit
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagPaneTailAudit || json.Unmarshal(env.Payload, &rec) != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, nil
}
