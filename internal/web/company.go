// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/company"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Company Connect (design 037): the desktop app paints the bound AI-native
// company from the same snapshot the terminal renders. The daemon's
// CompanyActor pushes it on company.snapshot and answers company.query; this
// file is the bridge to the /ws protocol — `company_snapshot` out,
// `company_query`, `company_refresh` and (CC2-1) `company_write` in. See
// docs/ws-protocol.md §2.10 and §3.13.

const companyQueryTimeout = 3 * time.Second

// companyWriteTimeoutFor bounds one company_write of kind end to end: the
// follower reads the key's permissions and makes one write within
// company.WriteBudget; this waits 5 s longer. A receipt upload gets 70 s
// (CC2-3 A1), every other write 20 s.
func companyWriteTimeoutFor(kind string) time.Duration {
	if kind == "receipt" {
		return 70 * time.Second
	}
	return 20 * time.Second
}

func companySnapshotFrame(snap msg.CompanySnapshot) ([]byte, error) {
	return json.Marshal(map[string]interface{}{
		"type": "company_snapshot",
		"data": map[string]interface{}{
			"snapshot": snap,
		},
	})
}

// subscribeCompanyEvents forwards every snapshot the follower publishes to all
// clients. A session not bound to a company publishes nothing here.
func (s *Server) subscribeCompanyEvents() {
	if sub, err := s.nc.Subscribe(msg.CompanySnapshotSubject(), func(natMsg *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(natMsg.Data, &env) != nil {
			return
		}
		decoded, err := s.codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		r, ok := decoded.(*msg.MsgCompanySnapshot)
		if !ok {
			return
		}
		data, err := companySnapshotFrame(r.Snapshot)
		if err != nil {
			return
		}
		s.hub.sendAll(data)
	}); err != nil {
		s.logger.Error("failed to subscribe to company snapshot", "err", err)
	} else {
		s.companySnapSub = sub
	}
}

// handleCompanyQuery answers company_query for the ORIGINATING client only —
// a window that just opened the company view must not wait for the next poll.
// A session with no follower never replies; the request times out quietly and
// the view keeps saying it is waiting, which is the truth.
func (s *Server) handleCompanyQuery(c *wsClient) {
	pub := s.pub
	go func() {
		res, err := pub.Request(msg.CompanyQuerySubject(), &msg.MsgCompanyQuery{}, companyQueryTimeout)
		if err != nil {
			return
		}
		r, ok := res.(*msg.MsgCompanySnapshot)
		if !ok {
			return
		}
		data, err := companySnapshotFrame(r.Snapshot)
		if err != nil {
			return
		}
		s.hub.sendWhere(data, func(x *wsClient) bool { return x == c })
	}()
}

// handleCompanyWrite answers one company_write (CC2-1: the desktop app's
// Enquiries and Orders controls) to the asking client only, with its
// request_id echoed. It changes the company's records, so like the review
// writes it needs control mode, and it shares their per-client in-flight cap.
// The follower checks the request and the key's own grant before it sends
// anything (company.Write).
func (s *Server) handleCompanyWrite(c *wsClient, data json.RawMessage) {
	const action = "company_write"
	var req struct {
		RequestID string                  `json:"request_id"`
		Kind      string                  `json:"kind"`
		ID        string                  `json:"id"`
		Status    string                  `json:"status"`
		OwnerNote *string                 `json:"owner_note"`
		Entry     *msg.CompanyLedgerEntry `json:"entry"`
		FileName  string                  `json:"file_name"`
		DataB64   string                  `json:"data_b64"`
	}
	if json.Unmarshal(data, &req) != nil || req.RequestID == "" {
		return // unanswerable, as with clipboard_copy
	}
	send := func(reply map[string]any) {
		reply["request_id"] = req.RequestID
		if out, err := json.Marshal(map[string]any{"type": action, "data": reply}); err == nil {
			c.trySend(out) // dropped if the client is too slow or gone
		}
	}
	if !s.ControlEnabled() {
		s.logger.Warn("web: company write rejected — control mode disabled")
		send(map[string]any{"error": "read_only", "message": "company changes need control mode; this view is read-only"})
		return
	}
	if !s.reviewAcquire(c) {
		send(map[string]any{"error": "busy", "message": "too many requests in flight; retry when one answers"})
		return
	}
	fn := s.companyWrite
	if fn == nil {
		pub := s.pub
		fn = func(m msg.MsgCompanyWrite) (msg.MsgCompanyWriteResult, error) {
			res, err := pub.Request(msg.CompanyWriteSubject(), &m, companyWriteTimeoutFor(m.Kind))
			if err != nil {
				return msg.MsgCompanyWriteResult{}, err
			}
			r, ok := res.(*msg.MsgCompanyWriteResult)
			if !ok {
				return msg.MsgCompanyWriteResult{}, fmt.Errorf("unexpected reply %T", res)
			}
			return *r, nil
		}
	}
	var file []byte
	// security-lead N-b: never decode more than a largest receipt can encode to.
	if len(req.DataB64) > base64.StdEncoding.EncodedLen(company.ReceiptMaxBytes) {
		s.reviewRelease(c)
		send(map[string]any{"error": "bad_request", "message": "the file must be at most 5 MB"})
		return
	}
	if req.DataB64 != "" {
		d, err := base64.StdEncoding.DecodeString(req.DataB64)
		if err != nil {
			s.reviewRelease(c)
			send(map[string]any{"error": "bad_request", "message": "data_b64 is not base64"})
			return
		}
		file = d
	}
	go func() {
		defer s.reviewRelease(c)
		res, err := fn(msg.MsgCompanyWrite{Kind: req.Kind, ID: req.ID, Status: req.Status, OwnerNote: req.OwnerNote,
			Entry: req.Entry, FileName: req.FileName, Data: file, IdempotencyKey: req.RequestID})
		reply := map[string]any{}
		switch {
		case err != nil:
			reply["error"], reply["message"] = "unavailable", "this session has no company follower, or it did not answer"
		case res.Error != "":
			reply["error"], reply["message"] = res.Error, res.Message
			if res.Permission != "" {
				reply["permission"] = res.Permission
			}
		default:
			reply["ok"] = true
			reply["permission"] = res.Permission
			if len(res.Result) > 0 {
				reply["result"] = res.Result
			}
			if !res.ExpiresAt.IsZero() {
				reply["expires_at"] = res.ExpiresAt.UTC().Format(time.RFC3339)
			}
		}
		send(reply)
	}()
}
