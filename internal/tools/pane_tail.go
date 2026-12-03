// SPDX-License-Identifier: Apache-2.0

package tools

// pane_tail — N3a (sprint 0.2.18 row U1), built to security-lead's conditions
// at the 0.2.17 freeze (e20-v0217-s0-verdict.md): a humanoid may relay the
// tail of the ONE pane its owner pinned the chat to, so the owner reads the
// pane's answer in the chat instead of in rysh.
//
//   - only the granted pane: the tool has no pane parameter; it reads what
//     granted() returns for the running turn, and refuses when that is empty
//     (no pin, pane_tail off for this humanoid, or not the owner's DM: the
//     humanoid decides the grant, humanoid_pane_tail.go);
//   - bounded: paneTailDefaultLines lines, at most paneTailMaxLines and
//     paneTailMaxBytes;
//   - redacted: the session's registered secret values and every SecretNAT
//     built-in detector match are replaced, then any line memory's credential
//     check still flags is withheld whole. Redaction runs on whole lines
//     BEFORE the byte cap, so a cut cannot split a secret past the detectors;
//   - audited: every relay is first written to the durable audit (counts,
//     never content); no audit, or a failed write, refuses the relay
//     (security-lead ledger 242).
//
// pane_inspect stays off humanoids (security-lead ledger 113 C1): it reads any
// pane and its title and last command.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/rysh-ai/rysh-cli-shared/secretnat"

	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	paneTailDefaultLines = 20
	paneTailMaxLines     = 40
	paneTailMaxBytes     = 4 << 10
	// paneTailReadBytes bounds what is redacted at all: the end of the
	// output, generously above what can be relayed.
	paneTailReadBytes = 64 << 10
	// minKnownSecretLen matches memory's: a very short registered value would
	// redact ordinary words.
	paneTailMinKnownLen = 8
)

// PaneTailAudit is one relay, as the humanoid records it. It never carries
// pane content: only which pane and how much.
type PaneTailAudit struct {
	PaneID    string `json:"pane_id"`
	Lines     int    `json:"lines"`
	Bytes     int    `json:"bytes"`
	Redacted  int    `json:"redacted"`
	Withheld  int    `json:"withheld"`
	Truncated bool   `json:"truncated"`
}

// PaneTailTool relays the redacted tail of the granted pane.
type PaneTailTool struct {
	granted func() string
	fetch   func(context.Context, string) (string, error)
	known   func() []string
	audit   func(PaneTailAudit) error
}

// NewPaneTailTool reads pane output over NATS. granted returns the pane the
// running turn may read ("" = none); known returns the session's registered
// secret values (may be nil); audit is called once per relay.
func NewPaneTailTool(nc *nats.Conn, granted func() string, known func() []string, audit func(PaneTailAudit) error) *PaneTailTool {
	return newPaneTailTool(granted, natsPaneOutput(nc), known, audit)
}

func newPaneTailTool(granted func() string, fetch func(context.Context, string) (string, error),
	known func() []string, audit func(PaneTailAudit) error) *PaneTailTool {
	return &PaneTailTool{granted: granted, fetch: fetch, known: known, audit: audit}
}

func (t *PaneTailTool) Spec() ToolSpec {
	return ToolSpec{
		Name: "pane_tail",
		Description: fmt.Sprintf("Read the last lines of the pane the owner pinned this chat to, to tell the owner "+
			"what it answered. Only that pane; secrets are redacted. Default %d lines, at most %d.",
			paneTailDefaultLines, paneTailMaxLines),
		Parameters: json.RawMessage(fmt.Sprintf(`{
  "type": "object",
  "properties": {
    "lines": {"type": "integer", "description": "Lines from the end (default %d, max %d)"}
  },
  "additionalProperties": false
}`, paneTailDefaultLines, paneTailMaxLines)),
	}
}

// RequiresApproval is false: the owner's own /use pin is the consent, and the
// answer goes back to the owner's DM only.
func (t *PaneTailTool) RequiresApproval(json.RawMessage) bool { return false }

func (t *PaneTailTool) Execute(ctx context.Context, params json.RawMessage) (*ToolOutput, error) {
	pane := ""
	if t.granted != nil {
		pane = t.granted()
	}
	if pane == "" {
		return ErrOutput(ErrKindPermissionDenied,
			"pane_tail reads only the pane the owner pinned this chat to (/use), when pane_tail is on for this humanoid; none applies now"), nil
	}
	if t.audit == nil {
		return ErrOutput(ErrKindInternal, "pane_tail did not relay the pane: no audit is configured"), nil
	}
	lines, errMsg := paneTailLines(params)
	if errMsg != "" {
		return ErrOutput(ErrKindValidation, errMsg), nil
	}
	out, err := t.fetch(ctx, pane)
	if err != nil {
		return ErrOutputf(ErrKindTransient, "the pinned pane did not answer: %v", err), nil
	}

	var known []string
	if t.known != nil {
		known = t.known()
	}
	tail, cut := lastLines(out, lines)
	if len(tail) > paneTailReadBytes {
		tail, cut = tail[len(tail)-paneTailReadBytes:], true
	}
	clean, redacted, withheld := redactForChat(tail, known)
	if len(clean) > paneTailMaxBytes {
		clean, cut = clean[len(clean)-paneTailMaxBytes:], true
	}
	rec := PaneTailAudit{PaneID: pane, Lines: lines, Bytes: len(clean), Redacted: redacted, Withheld: withheld, Truncated: cut}
	// Fail closed (security-lead ledger 242): no durable audit record, no relay.
	if err := t.audit(rec); err != nil {
		return ErrOutputf(ErrKindInternal, "pane_tail did not relay the pane: its audit record could not be written (%v)", err), nil
	}
	head := fmt.Sprintf("last %d line(s) of the pinned pane", lines)
	if redacted+withheld > 0 {
		head += fmt.Sprintf(" (%d secret(s) redacted, %d line(s) withheld)", redacted, withheld)
	}
	return &ToolOutput{Content: head + ":\n" + clean}, nil
}

// paneTailLines reads {"lines": n}; any other field is refused, so the model
// cannot name a pane.
func paneTailLines(params json.RawMessage) (int, string) {
	var p struct {
		Lines int `json:"lines"`
	}
	if len(bytes.TrimSpace(params)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(params))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&p); err != nil {
			return 0, "pane_tail takes only {\"lines\": n}; it always reads the pinned pane"
		}
	}
	switch {
	case p.Lines <= 0:
		return paneTailDefaultLines, ""
	case p.Lines > paneTailMaxLines:
		return paneTailMaxLines, ""
	}
	return p.Lines, ""
}

var paneTailDetectors = func() *secretnat.Registry {
	r, err := secretnat.NewDefaultRegistry(nil, nil)
	if err != nil {
		panic(err) // built-ins only; cannot fail
	}
	return r
}()

// redactForChat replaces registered secret values and SecretNAT matches with
// markers, then withholds any line the credential check still flags. It
// returns the text and how many values were redacted and lines withheld.
func redactForChat(text string, known []string) (string, int, int) {
	redacted := 0
	// Longest first, so a value that contains another is replaced whole.
	ks := append([]string(nil), known...)
	sort.Slice(ks, func(i, j int) bool { return len(ks[i]) > len(ks[j]) })
	for _, v := range ks {
		if len(v) < paneTailMinKnownLen {
			continue
		}
		if n := strings.Count(text, v); n > 0 {
			redacted += n
			text = strings.ReplaceAll(text, v, "[redacted:known-secret]")
		}
	}
	if ms := paneTailDetectors.DetectAll(text); len(ms) > 0 {
		var b strings.Builder
		last := 0
		for _, m := range ms { // sorted, non-overlapping
			b.WriteString(text[last:m.Start])
			b.WriteString("[redacted:" + m.Type + "]")
			last = m.End
		}
		b.WriteString(text[last:])
		text = b.String()
		redacted += len(ms)
	}
	withheld := 0
	lines := strings.SplitAfter(text, "\n")
	for i, l := range lines {
		body := strings.TrimSuffix(l, "\n")
		if body == "" {
			continue
		}
		if rule, bad := memory.CredentialShaped(body, known); bad {
			withheld++
			lines[i] = "[line withheld: " + rule + "]" + l[len(body):]
		}
	}
	return strings.Join(lines, ""), redacted, withheld
}

// natsPaneOutput reads a pane's current output from its snapshot, as
// pane_inspect does.
func natsPaneOutput(nc *nats.Conn) func(context.Context, string) (string, error) {
	return func(ctx context.Context, pane string) (string, error) {
		if nc == nil {
			return "", fmt.Errorf("NATS connection not available")
		}
		data, err := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagGetPaneSnapshot, Payload: []byte("{}")})
		if err != nil {
			return "", err
		}
		rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		reply, err := nc.RequestWithContext(rctx, msg.T("pane", pane, "snapshot"), data)
		if err != nil {
			return "", err
		}
		var env msg.NATSEnvelope
		if err := json.Unmarshal(reply.Data, &env); err != nil {
			return "", fmt.Errorf("invalid response from pane: %w", err)
		}
		var snap msg.MsgPaneSnapshotReply
		if err := json.Unmarshal(env.Payload, &snap); err != nil {
			return "", fmt.Errorf("invalid snapshot from pane: %w", err)
		}
		return snap.Snapshot.Output, nil
	}
}

// RedactSecrets is redactForChat's text: registered secret values and
// SecretNAT matches as markers, lines the credential check flags withheld.
// T1b sends a team approval's summary through it.
func RedactSecrets(text string, known []string) string {
	out, _, _ := redactForChat(text, known)
	return out
}
