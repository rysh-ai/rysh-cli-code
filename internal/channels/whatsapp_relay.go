// SPDX-License-Identifier: Apache-2.0

package channels

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// Relay mode runs the WhatsApp channel through rysh-server instead of talking to
// Meta directly.
//
// Direct mode requires this process to be reachable by Meta over public HTTPS,
// which is wrong for the common case: the humanoid runs on a laptop, behind NAT,
// intermittently connected. In relay mode the server owns the webhook and the
// platform credentials, and this session merely dials *out* to it — so nothing
// here needs a public address or an access token.
//
//	inbound   ws.{workspace}.whatsapp.{connection}.inbound   (server -> session)
//	outbound  ws.{workspace}.whatsapp.{connection}.outbound  (session -> server)
//	status    ws.{workspace}.whatsapp.{connection}.status    (server -> session)
//	replay    ws.{workspace}.whatsapp.{connection}.replay    (request/reply)
const (
	// relayQueueGroup makes inbound delivery exactly-one-of-N. Without it, two
	// sessions holding the same workspace key both receive every message and the
	// customer gets two replies. The subject ACL only inspects the subject token
	// of a SUB line, so the queue group passes through the proxy untouched.
	relayQueueGroup = "rysh-humanoid"

	// relayReplyWindow bounds how old a *replayed* message may be and still be
	// answered automatically. It covers the case replay exists for — a session
	// that was down for a while, a laptop lid closed over lunch — while stopping
	// a humanoid from answering history when it reconnects. Live messages are
	// never subject to it: if the platform just delivered one, it is current no
	// matter what its timestamp says.
	relayReplyWindow = 30 * time.Minute
)

// relayReplyTimeout caps how long one outbound request waits for the server's
// ack. A var, not a const, so tests can shrink it to exercise the timeout
// path; production never changes it.
var relayReplyTimeout = 10 * time.Second

// relayInbound mirrors the server's channel.InboundChannelMessage wire shape.
type relayInbound struct {
	ChannelType  string            `json:"channel_type"`
	ConnectionID string            `json:"connection_id"`
	WorkspaceID  string            `json:"workspace_id"`
	SenderID     string            `json:"sender_id"`
	SenderName   string            `json:"sender_name"`
	MessageID    string            `json:"message_id"`
	Content      string            `json:"content"`
	ThreadID     string            `json:"thread_id,omitempty"`
	Timestamp    int64             `json:"timestamp"`
	Metadata     map[string]string `json:"metadata,omitempty"`
}

// relayOutbound mirrors the server's channel.OutboundChannelMessage.
type relayOutbound struct {
	ConnectionID string         `json:"connection_id"`
	WorkspaceID  string         `json:"workspace_id"`
	RecipientID  string         `json:"recipient_id"`
	Content      string         `json:"content"`
	ThreadID     string         `json:"thread_id,omitempty"`
	Type         string         `json:"type,omitempty"`
	Template     *relayTemplate `json:"template,omitempty"`

	// MessageID is the client-generated idempotency key ("base:chunkIndex",
	// E-11.3). The ack for a delivered send can be lost after
	// relayReplyTimeout while the server's send budget is 20s, so publishRelay
	// retries the request — and the server dedupes the resend on this id
	// instead of delivering it to the customer twice.
	MessageID string `json:"message_id,omitempty"`
}

type relayTemplate struct {
	Name     string   `json:"name"`
	Language string   `json:"language,omitempty"`
	Params   []string `json:"params,omitempty"`
}

// relayStatus mirrors the server's channel.DeliveryStatus.
type relayStatus struct {
	MessageID    string `json:"message_id"`
	RecipientID  string `json:"recipient_id,omitempty"`
	Status       string `json:"status"`
	ErrorCode    int    `json:"error_code,omitempty"`
	ErrorTitle   string `json:"error_title,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

type relayReplayRequest struct {
	SinceTimestamp int64 `json:"since_timestamp,omitempty"`
}

type relayReplayResponse struct {
	Messages  []json.RawMessage `json:"messages"`
	Truncated bool              `json:"truncated"`
	Error     string            `json:"error,omitempty"`
}

func (w *WhatsAppAdapter) relaySubject(suffix string) string {
	return fmt.Sprintf("ws.%s.whatsapp.%s.%s",
		w.config.RelayWorkspaceID, w.config.RelayConnectionID, suffix)
}

// startRelay dials the upstream server and subscribes this session to its
// workspace's inbound traffic. No local listener is bound.
func (w *WhatsAppAdapter) startRelay(ctx context.Context) error {
	if err := localonly.Check("upstream"); err != nil {
		return fmt.Errorf("whatsapp relay: %w", err)
	}
	cfg := w.config
	w.mu.Lock()
	w.relayStopping = false
	w.mu.Unlock()
	if cfg.RelayURL == "" || cfg.RelayAPIKey == "" {
		return fmt.Errorf("whatsapp relay: upstream url and api key are required")
	}
	if cfg.RelayWorkspaceID == "" || cfg.RelayConnectionID == "" {
		return fmt.Errorf("whatsapp relay: workspace and connection id are required")
	}

	// Where this session left off, so the first replay asks only for what arrived
	// while it was down.
	w.loadRelayWatermark()

	wsURL := cfg.RelayURL
	switch {
	case strings.HasPrefix(wsURL, "https://"):
		wsURL = "wss://" + strings.TrimPrefix(wsURL, "https://")
	case strings.HasPrefix(wsURL, "http://"):
		wsURL = "ws://" + strings.TrimPrefix(wsURL, "http://")
	}

	// The proxy authenticates on the HTTP upgrade. connection_type=channel keeps
	// this pipe from consuming a session seat — it serves an existing session
	// rather than being one.
	workspacePath := cfg.RelayWorkspace
	if workspacePath == "" {
		workspacePath = cfg.RelayWorkspaceID
	}
	holder := w.relayHolder()
	proxyPath := relayProxyPath(workspacePath, holder)

	opts := append([]nats.Option{
		nats.Name("rysh-whatsapp-relay"),
		nats.ProxyPath(proxyPath),
		upstream.NATSAPIKeyHeader(cfg.RelayAPIKey), // the key rides in a header, not the URL (F-86)
		nats.Token(cfg.RelayAPIKey),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2 * time.Second),
	}, w.relayEventHandlers()...)
	nc, err := nats.Connect(wsURL, opts...)
	if err != nil {
		return fmt.Errorf("whatsapp relay: connect upstream: %w", err)
	}
	if err := w.attachRelay(nc); err != nil {
		nc.Close()
		return err
	}

	slog.Info("whatsapp relay: ready",
		"upstream", cfg.RelayURL, "inbound", w.relaySubject("inbound"), "queue", relayQueueGroup,
		"holder", holder)

	w.closeRelayOnDone(ctx)
	return nil
}

// closeRelayOnDone closes the relay connection when ctx ends (Stop cancels it).
// Closing it also ends a replay request in flight.
func (w *WhatsAppAdapter) closeRelayOnDone(ctx context.Context) {
	go func() {
		<-ctx.Done()
		w.mu.Lock()
		c := w.relayConn
		w.relayConn = nil
		w.connected = false
		w.mu.Unlock()
		if c != nil {
			c.Close()
		}
	}()
}

// relayEventHandlers are the connection callbacks of a relay session. They are
// separate from the dial options so tests can attach them to a plain TCP
// connection to an embedded nats-server.
func (w *WhatsAppAdapter) relayEventHandlers() []nats.Option {
	return []nats.Option{
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			slog.Warn("whatsapp relay: disconnected from upstream", "err", err)
			w.mu.Lock()
			w.connected = false
			w.mu.Unlock()
		}),
		nats.ReconnectHandler(func(_ *nats.Conn) {
			slog.Info("whatsapp relay: reconnected to upstream")
			w.mu.Lock()
			w.connected = true
			w.mu.Unlock()
			// Messages published while we were away were persisted server-side
			// but never delivered — core NATS has no replay. Ask for them; this
			// also retries a connection another session held (D-21).
			w.goRelay(w.retryRelayHold)
		}),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			w.handleRelayAsyncError(err)
		}),
	}
}

// attachRelay subscribes a connected session to its relay subjects, makes it
// the adapter's relay connection and starts the catch-up replay.
func (w *WhatsAppAdapter) attachRelay(nc *nats.Conn) error {
	// Reset before subscribing: a refusal of these subscriptions arrives
	// asynchronously and must not be wiped by this reset.
	w.mu.Lock()
	w.connected = true
	w.err = ""
	w.relayRefused = false
	w.mu.Unlock()

	inSubj := w.relaySubject("inbound")
	if _, err := nc.QueueSubscribe(inSubj, relayQueueGroup, func(m *nats.Msg) {
		w.handleRelayInbound(m.Data, false) // live delivery
	}); err != nil {
		return fmt.Errorf("whatsapp relay: subscribe %s: %w", inSubj, err)
	}

	stSubj := w.relaySubject("status")
	if _, err := nc.Subscribe(stSubj, func(m *nats.Msg) {
		w.handleRelayStatus(m.Data)
	}); err != nil {
		return fmt.Errorf("whatsapp relay: subscribe %s: %w", stSubj, err)
	}

	w.mu.Lock()
	w.relayConn = nc
	w.mu.Unlock()

	// Catch up on anything that arrived before this session existed.
	w.goRelay(w.replayMissed)
	return nil
}

// goRelay runs f in the background as tracked relay work, so Stop returns only
// after it has finished. Once Stop has begun nothing new starts: the check and
// the Add happen under mu, so no Add can race Stop's Wait.
func (w *WhatsAppAdapter) goRelay(f func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.relayStopping {
		return
	}
	w.relayWork.Add(1)
	go func() {
		defer w.relayWork.Done()
		f()
	}()
}

// One rysh session serves a channel connection (D-21 / E-11.2). rysh-server's
// WS proxy keeps a single-holder lease per connection, keyed by the holder id
// this session sends on the proxy URL. A second holder's SUB to …inbound or
// PUB to …replay is refused with a NATS permissions violation, which reaches
// handleRelayAsyncError; the lease frees when the holder's socket closes, or
// within 90 s of it dying.

// relayHolderInUseError is the adapter's status error while another session
// holds the connection.
const relayHolderInUseError = "This WhatsApp connection is already being served by another rysh session (another directory or machine). Stop that session, or wait up to 90 s after it exits, then restart this channel."

// relayHolderState is the persisted holder id, kept next to the watermark.
type relayHolderState struct {
	Holder string `json:"holder"`
}

// relayHolderID identifies one session's state directory for one workspace:
// sha256(absolute dir + "\x00" + workspace id), hex, first 16 characters. The
// same directory keeps the same id across restarts — and the same directory
// is the same watermark and handled-set, the state that keeps one customer
// message from being answered twice. The raw path never leaves this process.
func relayHolderID(dir, workspaceID string) string {
	sum := sha256.Sum256([]byte(dir + "\x00" + workspaceID))
	return hex.EncodeToString(sum[:])[:16]
}

// relayHolder returns this session's holder id, derived from the working
// directory (where .rysh/channel-state lives) and persisted beside the
// watermark as .rysh/channel-state/whatsapp-relay/<conn>.holder.json. It is
// recomputed on every start, so a copied state directory cannot carry another
// directory's id.
func (w *WhatsAppAdapter) relayHolder() string {
	dir, err := os.Getwd()
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		slog.Warn("whatsapp relay: working directory unknown; the proxy assigns an anonymous holder", "err", err)
		return ""
	}
	id := relayHolderID(dir, w.config.RelayWorkspaceID)
	key := w.config.RelayConnectionID + ".holder"
	var st relayHolderState
	if !loadChannelState("whatsapp-relay", key, &st) || st.Holder != id {
		if err := saveChannelState("whatsapp-relay", key, relayHolderState{Holder: id}); err != nil {
			slog.Warn("whatsapp relay: persist holder id failed", "holder", id, "err", err)
		}
	}
	return id
}

// relayProxyPath is the WS proxy path a relay session dials. connection_type=
// channel keeps the pipe from consuming a session seat; holder names this
// session for the connection lease (omitted when unknown: the proxy then
// treats the socket as an anonymous holder).
func relayProxyPath(workspacePath, holder string) string {
	p := "/workspaces/" + workspacePath + "/nats?connection_type=channel"
	if holder != "" {
		p += "&holder=" + url.QueryEscape(holder)
	}
	return p
}

// handleRelayAsyncError reacts to the asynchronous errors nats.go reports. A
// permissions violation naming this connection's own …inbound or …replay
// subject means another session holds the connection: the adapter shows
// relayHolderInUseError and neither replays nor auto-answers until a
// reconnect's replay succeeds. Every other error is only logged, as before.
func (w *WhatsAppAdapter) handleRelayAsyncError(err error) {
	if err == nil {
		return
	}
	if !errors.Is(err, nats.ErrPermissionViolation) || !w.namesOwnRelaySubject(err.Error()) {
		slog.Warn("whatsapp relay: upstream error", "err", err)
		return
	}
	w.mu.Lock()
	first := !w.relayRefused
	w.relayRefused = true
	w.relayRefusals++
	w.err = relayHolderInUseError
	w.mu.Unlock()
	if first {
		slog.Warn("whatsapp relay: connection held by another rysh session; not serving it",
			"connection", w.config.RelayConnectionID, "err", err)
	}
}

func (w *WhatsAppAdapter) namesOwnRelaySubject(text string) bool {
	return strings.Contains(text, `"`+w.relaySubject("inbound")+`"`) ||
		strings.Contains(text, `"`+w.relaySubject("replay")+`"`)
}

// retryRelayHold runs on every reconnect. nats.go has already re-sent the
// subscriptions, so the proxy re-evaluates the lease; the replay request is
// the second half of the attempt. The status error stays until that replay
// succeeds — a fresh refusal sets it again.
func (w *WhatsAppAdapter) retryRelayHold() {
	w.mu.Lock()
	w.relayRefused = false
	w.mu.Unlock()
	w.replayMissed()
}

// handleRelayInbound converts a server-side inbound message and feeds it to the
// humanoid through the same channel the direct-mode webhook uses, so governance,
// tools and reply routing behave identically in both modes.
//
// replayed marks a message that came from the server's catch-up stream rather
// than from live delivery. The two are handled differently: see relayTooStale.
func (w *WhatsAppAdapter) handleRelayInbound(data []byte, replayed bool) {
	var in relayInbound
	if err := json.Unmarshal(data, &in); err != nil {
		slog.Warn("whatsapp relay: bad inbound payload", "err", err)
		return
	}
	if in.Content == "" {
		return
	}
	// Once Stop has begun the message stays unhandled (not marked, watermark
	// not moved), so the next start's replay brings it back and answers it.
	// The check and the marking, the first step that cannot be undone, share
	// one hold of mu, so a Stop cannot land between them.
	w.mu.Lock()
	stopping, fresh := w.relayStopping, false
	if !stopping {
		fresh = w.markHandledLocked(in.MessageID)
	}
	w.mu.Unlock()
	if stopping {
		slog.Info("whatsapp relay: stopped before dispatch; the next start replays it",
			"message_id", in.MessageID)
		return
	}

	// Every reconnect replays the server's stream from the watermark, and the
	// watermark has one-second resolution — so the same message can legitimately
	// arrive twice. Dropping it here is what keeps the humanoid from sending the
	// customer a second reply.
	if !fresh {
		slog.Debug("whatsapp relay: ignoring duplicate inbound",
			"message_id", in.MessageID)
		w.noteRelaySeen(in.Timestamp)
		return
	}

	meta := map[string]string{"message_id": in.MessageID}
	for k, v := range in.Metadata {
		meta[k] = v
	}

	if replayed {
		meta["replayed"] = "true"
	}

	im := InboundMessage{
		SenderID:   in.SenderID,
		SenderName: in.SenderName,
		Content:    in.Content,
		ThreadID:   in.SenderID, // WhatsApp threads are per-contact
		Metadata:   meta,
	}
	w.storeReceived(im)
	w.noteRelaySeen(in.Timestamp)

	// A replayed message old enough that the conversation has moved on is
	// recorded but never auto-answered. Replay exists so a session that was away
	// does not lose a customer's message — not so it can answer week-old traffic
	// the moment it reconnects. Answering it is worse than silence: the customer
	// gets an unprompted reply to something they have forgotten, and a humanoid
	// starting in a workspace with no local state would do it for every message
	// the stream still holds.
	// A session that does not hold the connection (D-21) records but never
	// answers: the holder answers.
	w.mu.RLock()
	refused := w.relayRefused
	w.mu.RUnlock()
	if refused {
		slog.Info("whatsapp relay: connection held by another session — recorded only",
			"message_id", in.MessageID)
		return
	}

	if replayed && relayTooStale(in.Timestamp) {
		slog.Warn("whatsapp relay: replayed message too old to auto-answer — recorded only",
			"message_id", in.MessageID,
			"age", time.Since(time.Unix(in.Timestamp, 0)).Round(time.Second),
			"cutoff", relayReplyWindow)
		return
	}

	select {
	case w.inbound <- im:
	default:
		slog.Warn("whatsapp relay: inbound buffer full, dropping",
			"message_id", in.MessageID)
	}
}

// relayTooStale reports whether a replayed message is old enough that a reply
// would arrive out of the blue rather than as part of a conversation.
//
// A missing or nonsensical timestamp counts as stale: age cannot be established,
// and the failure that matters (answering old messages en masse) is worse than
// the one this risks (a live message recorded but not auto-answered, which the
// operator still sees in whatsapp_list).
func relayTooStale(ts int64) bool {
	if ts <= 0 {
		return true
	}
	sent := time.Unix(ts, 0)
	if sent.After(time.Now().Add(time.Minute)) {
		return true // clock skew or a bogus timestamp — treat as unusable
	}
	return time.Since(sent) > relayReplyWindow
}

// handleRelayStatus records asynchronous delivery receipts. A failure here is
// the only signal that a send the platform accepted was never delivered.
func (w *WhatsAppAdapter) handleRelayStatus(data []byte) {
	var st relayStatus
	if err := json.Unmarshal(data, &st); err != nil {
		return
	}
	if st.Status != "failed" {
		return
	}
	slog.Warn("whatsapp relay: delivery failed",
		"wamid", st.MessageID,
		"code", st.ErrorCode, "title", st.ErrorTitle)
	w.recordDeliveryFailure(waStatusUpdate{
		MessageID:   st.MessageID,
		RecipientID: st.RecipientID,
		Status:      st.Status,
		ErrCode:     st.ErrorCode,
		ErrTitle:    st.ErrorTitle,
	})
}

// relayWatermark is the small piece of state a relay session must keep across
// restarts: how far through the server's inbound stream it has already read.
type relayWatermark struct {
	LastSeen int64 `json:"last_seen"`
}

// loadRelayWatermark restores the replay position for this connection.
//
// Without it every start asked the server for "everything" (since=0) and got the
// entire retention window back — up to a week of customer messages, re-delivered
// to a humanoid that had already answered them.
func (w *WhatsAppAdapter) loadRelayWatermark() {
	var st relayWatermark
	if loadChannelState("whatsapp-relay", w.config.RelayConnectionID, &st) {
		w.mu.Lock()
		if st.LastSeen > w.relayLastSeen {
			w.relayLastSeen = st.LastSeen
		}
		w.mu.Unlock()
	}
}

// noteRelaySeen advances the replay watermark and persists it. Best-effort: a
// write failure only costs a longer replay next time.
func (w *WhatsAppAdapter) noteRelaySeen(ts int64) {
	w.mu.Lock()
	if ts <= w.relayLastSeen {
		w.mu.Unlock()
		return
	}
	w.relayLastSeen = ts
	connID := w.config.RelayConnectionID
	w.mu.Unlock()

	if err := saveChannelState("whatsapp-relay", connID, relayWatermark{LastSeen: ts}); err != nil {
		slog.Warn("whatsapp relay: persist watermark failed", "err", err)
	}
}

// replayMissed asks the server for inbound messages published while this session
// was not connected. Without it, a message that arrived while the laptop was shut
// is lost for good: the webhook already answered Meta with 200, so there is no
// redelivery from the platform either.
func (w *WhatsAppAdapter) replayMissed() {
	w.mu.RLock()
	nc, since := w.relayConn, w.relayLastSeen
	refused, refusals := w.relayRefused, w.relayRefusals
	w.mu.RUnlock()
	if nc == nil {
		return
	}
	if refused {
		// Another session holds the connection; retryRelayHold reopens this
		// on the next reconnect.
		return
	}

	req, err := json.Marshal(relayReplayRequest{SinceTimestamp: since})
	if err != nil {
		return
	}
	reply, err := nc.Request(w.relaySubject("replay"), req, relayReplyTimeout)
	if err != nil {
		slog.Warn("whatsapp relay: replay request failed", "err", err)
		return
	}

	var resp relayReplayResponse
	if err := json.Unmarshal(reply.Data, &resp); err != nil {
		slog.Warn("whatsapp relay: bad replay response", "err", err)
		return
	}
	if resp.Error != "" {
		slog.Warn("whatsapp relay: replay refused", "err", resp.Error)
		return
	}
	// A replay answered with no refusal seen meanwhile: this session holds
	// the connection (again), so the holder error clears.
	w.mu.Lock()
	if w.relayRefusals == refusals && !w.relayRefused && w.err == relayHolderInUseError {
		w.err = ""
		slog.Info("whatsapp relay: connection held by this session again", "connection", w.config.RelayConnectionID)
	}
	w.mu.Unlock()
	if len(resp.Messages) == 0 {
		return
	}

	slog.Info("whatsapp relay: replaying missed messages",
		"count", len(resp.Messages), "since", since, "truncated", resp.Truncated)
	for _, raw := range resp.Messages {
		w.handleRelayInbound(raw, true) // catch-up, not live
	}
}

// sendRelayText publishes an outbound text message for the server to deliver.
// msgID is the per-chunk idempotency key from Send's chunk loop
// ("base:chunkIndex"); empty disables dedupe and the retry (legacy behaviour).
func (w *WhatsAppAdapter) sendRelayText(ctx context.Context, to, text, msgID string) error {
	return w.publishRelay(ctx, relayOutbound{
		ConnectionID: w.config.RelayConnectionID,
		WorkspaceID:  w.config.RelayWorkspaceID,
		RecipientID:  to,
		Content:      text,
		Type:         "text",
		MessageID:    msgID,
	})
}

// sendRelayTemplate publishes an outbound template send. Outside WhatsApp's
// 24-hour window this is the only kind the platform will actually deliver.
// A template send is one logical message, so it generates its own key.
func (w *WhatsAppAdapter) sendRelayTemplate(ctx context.Context, to, name, lang string, params []string) error {
	return w.publishRelay(ctx, relayOutbound{
		ConnectionID: w.config.RelayConnectionID,
		WorkspaceID:  w.config.RelayWorkspaceID,
		RecipientID:  to,
		Type:         "template",
		Template:     &relayTemplate{Name: name, Language: lang, Params: params},
		MessageID:    relayChunkID(newRelayMessageID(), 0),
	})
}

// relayChunkID derives the wire idempotency key for chunk i of a reply, or ""
// (no dedupe, no retry) when no base could be generated.
func relayChunkID(base string, i int) string {
	if base == "" {
		return ""
	}
	return base + ":" + strconv.Itoa(i)
}

// newRelayMessageID returns the random base of an outbound idempotency key.
// One base is generated per logical reply; chunk indexes are appended so a
// retry of chunk i and a legitimate chunk i+1 can never collide.
func newRelayMessageID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Degrade to no dedupe rather than fail the send: an empty id means
		// the server treats the message exactly as it did before E-11.3.
		return ""
	}
	return hex.EncodeToString(b[:])
}

func (w *WhatsAppAdapter) publishRelay(ctx context.Context, out relayOutbound) error {
	w.mu.RLock()
	nc := w.relayConn
	w.mu.RUnlock()
	if nc == nil {
		return fmt.Errorf("whatsapp relay: not connected to upstream")
	}
	return requestRelay(ctx, nc, w.relaySubject("outbound"), "whatsapp relay", out)
}

// requestRelay sends one outbound request to rysh-server and turns its ack into
// an error. label prefixes errors and logs ("whatsapp relay", "github relay").
func requestRelay(ctx context.Context, nc *nats.Conn, subject, label string, out relayOutbound) error {
	data, err := json.Marshal(out)
	if err != nil {
		return fmt.Errorf("%s: marshal outbound: %w", label, err)
	}

	// Request/reply rather than fire-and-forget: the server's answer distinguishes
	// "the platform accepted this" from a delivery error we would otherwise never
	// see on this side.
	//
	// The ack can be lost AFTER the platform delivered — the server's send
	// budget (20s) exceeds relayReplyTimeout — so a timeout is retried once
	// with the identical payload. Safe only because out.MessageID lets the
	// server dedupe the resend (E-11.3); without an id there is no retry,
	// which is the pre-idempotency behaviour.
	attempts := 1
	if out.MessageID != "" {
		attempts = 2
	}
	var reply *nats.Msg
	for attempt := 1; ; attempt++ {
		timeout := relayReplyTimeout
		if dl, ok := ctx.Deadline(); ok {
			if remaining := time.Until(dl); remaining > 0 && remaining < timeout {
				timeout = remaining
			}
		}
		reply, err = nc.Request(subject, data, timeout)
		if err == nil {
			break
		}
		if attempt >= attempts || !errors.Is(err, nats.ErrTimeout) {
			return fmt.Errorf("%s: outbound request: %w", label, err)
		}
		slog.Warn(label+": outbound ack timed out, retrying with same message id",
			"message_id", out.MessageID, "attempt", attempt)
	}

	var ack struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &ack); err != nil {
		return nil // server accepted but answered in an unexpected shape
	}
	if ack.Error != "" {
		return fmt.Errorf("%s: %s", label, ack.Error)
	}
	return nil
}
