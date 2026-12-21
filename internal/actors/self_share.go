// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/routeprobe"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// Design 119 S3: ##share session shares the whole session by relay through
// rysh.ai as entity type "session" (control mode; rysh-server makes it
// owner-only behind RYSH_SELF_SHARE). Whatever the server says, the host
// (R-6) takes only view and control frames, only from the share's own
// registrant (SS-4: the server stamps Rysh-Share-Sender), and never a line
// that starts with "#" (H-1). Each refusal is acked with an error and written
// to <ryshDir>/audit/remote.jsonl: route relay, action scope_denied, the
// sender id, never the payload.

// selfShareEntityType is the entity type of a session share.
const selfShareEntityType = "session"

// relayControlFrames are the frames a relay controller may send.
var relayControlFrames = map[string]bool{
	"raw_keystroke": true, "resize": true, "submit_input": true, "maximize": true,
	"tab_op": true, "exec_shell": true, "exec_prompt": true, "exec_chat": true,
}

// relayLineFrames carry a line the pane runs; one starting with "#" is refused.
var relayLineFrames = map[string]bool{
	"submit_input": true, "exec_shell": true, "exec_prompt": true, "exec_chat": true,
}

// relayScope names the R-6 scope of a frame type a session share refuses.
func relayScope(commandType string) string {
	switch {
	case commandType == "exec_rysh", commandType == "invoke_op":
		return "admin"
	case commandType == "fs":
		return "files"
	case strings.HasPrefix(commandType, "webpane_"):
		return "browser"
	case strings.HasPrefix(commandType, "port"):
		return "ports"
	default:
		return "unknown"
	}
}

// hasHashLine reports whether any line of payload starts with "#" after
// leading whitespace (##, ##>, #### and # user commands; 15163 LOW-1).
func hasHashLine(payload string) bool {
	for _, line := range strings.FieldsFunc(payload, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if strings.HasPrefix(strings.TrimLeft(line, " \t\v\f"), "#") {
			return true
		}
	}
	return false
}

// myRelayID is this daemon's own user id on the server ("" until known).
func (u *UpstreamShareActor) myRelayID() string {
	if u.selfUserID != nil {
		return u.selfUserID()
	}
	return myUserID(u.config)
}

// relayAdmits applies R-6, SS-4 and H-1 to a session share's frame; on a
// refusal it acks and audits and answers false.
func (u *UpstreamShareActor) relayAdmits(cmd *msg.MsgUpstreamCommand) bool {
	me := u.myRelayID()
	switch {
	case me == "" || cmd.SenderID != me:
		u.relayDeny(cmd.CommandID, cmd.SenderID, cmd.CommandType, "sender", true, "only the sharer can type into a session share")
	case !relayControlFrames[cmd.CommandType]:
		scope := relayScope(cmd.CommandType)
		u.relayDeny(cmd.CommandID, cmd.SenderID, cmd.CommandType, scope, true, "a session share by relay does not allow "+scope+" frames")
	case relayLineFrames[cmd.CommandType] && hasHashLine(cmd.Payload):
		u.relayDeny(cmd.CommandID, cmd.SenderID, cmd.CommandType, "admin", true, "rysh commands (# lines) are not allowed by relay")
	default:
		return true
	}
	return false
}

// relayDeny audits a refused frame and, for a command, acks it with why.
func (u *UpstreamShareActor) relayDeny(commandID, sender, frame, scope string, ack bool, why string) {
	if len(frame) > 64 {
		frame = frame[:64]
	}
	slog.Warn("upstream-share: relay frame refused", "shareID", u.shareID, "frame", frame, "scope", scope, "sender", sender)
	web.AppendRemoteAudit(u.ryshDir, web.AuditEntry{Route: "relay", Source: sender, Action: "scope_denied", Result: "refused",
		Detail: fmt.Sprintf("share=%s frame=%q scope=%s", u.shareID, frame, scope)})
	if ack {
		u.sendCommandAck(commandID, false, why)
	}
}

// selfShareEvent reaches the owning workspace in-process from its share
// registry's child (never ws.inbox, which any bus client may publish to): the
// server stopped the share, or the relay controller changed (SS-2).
type selfShareEvent struct {
	shareID, reason string
	stopped         bool
	controller      string // the controlling user id; "" = nobody controls
	surface         string // where the controller is ("web", "desktop", ...)
	routeKey        []byte // SS-5: the share's route key, for the LAN probe
}

// selfShareControl is who controls this session by relay, and since when.
type selfShareControl struct {
	controller, surface string
	since               time.Time
}

func (u *UpstreamShareActor) notifySelfShare(ev *selfShareEvent) {
	if u.selfShareNotify != nil {
		u.selfShareNotify(ev)
	}
}

// subscribeServerStop listens on ws.<W>.share.<id>.stop, which only the
// server may publish (rysh-server serverOnlySubject): the owner stopped the
// share on rysh.ai, signed out everywhere, changed the password or deleted
// the account. The workspace then ends the share here too.
func (u *UpstreamShareActor) subscribeServerStop() {
	if u.remoteNC == nil || u.entityType != selfShareEntityType {
		return
	}
	subject := fmt.Sprintf("ws.%s.share.%s.stop", u.workspace, u.shareID)
	if _, err := u.remoteNC.Subscribe(subject, func(m *nats.Msg) {
		var body struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(m.Data, &body)
		u.notifySelfShare(&selfShareEvent{shareID: u.shareID, stopped: true, reason: body.Reason})
	}); err != nil {
		slog.Warn("upstream-share: subscribe stop failed", "shareID", u.shareID, "err", err)
	}
}

// noteRelayPresence passes a session share's controller from the server's
// presence document to the workspace (SS-2). .presence is the server's.
func (u *UpstreamShareActor) noteRelayPresence(data []byte) {
	if u.entityType != selfShareEntityType {
		return
	}
	var p struct {
		ControllerUserID string `json:"controller_user_id"`
		Viewers          []struct {
			Surface     string `json:"surface"`
			Controlling bool   `json:"controlling"`
		} `json:"viewers"`
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return
	}
	ev := &selfShareEvent{shareID: u.shareID, controller: p.ControllerUserID}
	for _, v := range p.Viewers {
		if v.Controlling {
			ev.surface = v.Surface
			break
		}
	}
	u.notifySelfShare(ev)
}

// selfShareEntityID keys this session's share in the registry.
func (w *WorkspaceActor) selfShareEntityID() string {
	return "session-" + w.sessionName
}

// handleShareSession runs ##share session [stop].
func (w *WorkspaceActor) handleShareSession(out *strings.Builder, paneID string, args []string) {
	if len(args) > 0 && args[0] == "stop" {
		if w.selfShareID == "" {
			fmt.Fprintf(out, "\n[rysh] this session is not shared by relay\n")
			return
		}
		old := w.selfShareID
		w.stopSelfShare()
		fmt.Fprintf(out, "\n[rysh] session share %s stopped: every relay viewer is closed\n", old)
		return
	}
	if len(args) > 0 {
		ryshWriter(out).UsageLine("##share session [stop]")
		w.failRyshUsage("usage: %s", "##share session [stop]")
		return
	}
	// One self-share per session: a second start replaces the first.
	w.stopSelfShare()
	id := uuid.NewString() // crypto/rand v4 (15163 LOW-2)
	w.selfShareID = id
	w.system().Root.Send(w.shareRegistryPID, &msg.MsgShareEntity{
		EntityType:  selfShareEntityType,
		EntityID:    w.selfShareEntityID(),
		Mode:        "control",
		ShareID:     id,
		EntityAlias: "session " + w.sessionName,
		Redact:      true,
	})
	fmt.Fprintf(out, "\n[rysh] sharing this session by relay (share: %s)\n", id)
	fmt.Fprintf(out, "  only you can open it: rysh.ai, My sessions; taking control needs a rysh.ai sign-in from the last 10 minutes\n")
	fmt.Fprintf(out, "  with control, whoever holds it types into this computer's shell as you, files included\n")
	fmt.Fprintf(out, "  file browsing, browser panes, ports and rysh commands are not offered by relay\n")
	fmt.Fprintf(out, "  rysh.ai carries what is shown and typed (not end-to-end)\n")
	fmt.Fprintf(out, "  ##share session stop ends it\n")
}

// stopSelfShare ends this session's relay share, if any.
func (w *WorkspaceActor) stopSelfShare() {
	if w.selfShareID == "" {
		return
	}
	w.selfShareID, w.selfShareCtl = "", selfShareControl{}
	w.setSelfShareRouteKey(nil)
	w.system().Root.Send(w.shareRegistryPID, &msg.MsgUnshareEntity{EntityID: w.selfShareEntityID()})
}

// setSelfShareRouteKey keeps the current session share's SS-5 route key (nil
// = none; the old one is wiped) and arms the LAN probe with it.
func (w *WorkspaceActor) setSelfShareRouteKey(key []byte) {
	clear(w.selfShareRouteKey)
	w.selfShareRouteKey = key
	w.armWebRouteProbe()
}

// armWebRouteProbe hands the web server the route key it answers the LAN
// probe with; called again when the web server starts.
func (w *WorkspaceActor) armWebRouteProbe() {
	if w.webServer != nil {
		w.webServer.SetRouteProbe(w.sessionName, w.selfShareRouteKey)
	}
}

// handleSelfShareEvent applies a stop or a controller change to the current
// session share; an event for an older share id leaves it alone.
func (w *WorkspaceActor) handleSelfShareEvent(ev *selfShareEvent) {
	if ev.shareID == "" || ev.shareID != w.selfShareID {
		return
	}
	switch {
	case ev.routeKey != nil:
		w.setSelfShareRouteKey(ev.routeKey)
	case ev.stopped:
		slog.Info("share: session share stopped by the server", "shareID", ev.shareID, "reason", ev.reason)
		w.stopSelfShare()
	case ev.controller == "":
		w.selfShareCtl = selfShareControl{}
	case ev.controller != w.selfShareCtl.controller:
		w.selfShareCtl = selfShareControl{controller: ev.controller, surface: ev.surface, since: time.Now().UTC()}
	default:
		w.selfShareCtl.surface = ev.surface
	}
}

// snapshotRelay puts the SS-2 notice in the snapshot while a relay
// controller holds control of this session, for every client's status bar.
func (w *WorkspaceActor) snapshotRelay(snap *domain.WorkspaceSnapshot) {
	snap.RelayControl = ""
	c := w.selfShareCtl
	if w.selfShareID == "" || c.controller == "" {
		return
	}
	where := c.surface
	if where == "" {
		where = "rysh.ai"
	}
	snap.RelayControl = fmt.Sprintf("RELAY CONTROL: you, from %s, since %s (##share session stop ends it)",
		where, c.since.Format("15:04Z"))
}

// Design 119 SS-5 (probe tag, security-lead 1390 RK-1): a session share holds
// a fresh 32-byte route key in memory for its life. The server asks for it on
// ws.<W>.share.<id>.routekey to hand it to the signed-in owner over TLS, and
// for a tag on .probe; both subjects are the server's alone (rysh-server
// serverOnlySubject). The workspace gets the key in-process for the LAN probe
// (web route_probe.go). It is the probe's HMAC key and nothing else.

// armRouteProbe gives a session share its route key and tells the workspace.
func (u *UpstreamShareActor) armRouteProbe() {
	if u.entityType != selfShareEntityType {
		return
	}
	u.routeKeyMu.Lock()
	if u.routeKey != nil {
		u.routeKeyMu.Unlock()
		return
	}
	u.routeKey = routeprobe.NewKey()
	k := append([]byte(nil), u.routeKey...)
	u.routeKeyMu.Unlock()
	u.notifySelfShare(&selfShareEvent{shareID: u.shareID, routeKey: k})
}

// routeKeyNow is a copy of the share's route key, nil when it has none.
func (u *UpstreamShareActor) routeKeyNow() []byte {
	u.routeKeyMu.RLock()
	defer u.routeKeyMu.RUnlock()
	if u.routeKey == nil {
		return nil
	}
	return append([]byte(nil), u.routeKey...)
}

// withRouteKey runs f with the key held (read lock); false when there is none.
func (u *UpstreamShareActor) withRouteKey(f func(key []byte)) bool {
	u.routeKeyMu.RLock()
	defer u.routeKeyMu.RUnlock()
	if u.routeKey == nil {
		return false
	}
	f(u.routeKey)
	return true
}

// dropRouteProbe stops answering and wipes the key (under the lock, so no
// callback signs with half-wiped bytes).
func (u *UpstreamShareActor) dropRouteProbe() {
	for _, sub := range u.probeSubs {
		_ = sub.Unsubscribe()
	}
	u.probeSubs = nil
	u.routeKeyMu.Lock()
	clear(u.routeKey)
	u.routeKey = nil
	u.routeKeyMu.Unlock()
}

// endSelfShare runs at every end of a session share actor (a read-only-key
// stop, actor.Stopping; security-lead 1392 FIX-1): the key goes, and the
// workspace hears the share stopped, so its key, the LAN probe, the share id
// and any relay control clear. An event for a share the workspace has
// already ended or replaced is ignored there.
func (u *UpstreamShareActor) endSelfShare(reason string) {
	u.dropRouteProbe()
	if u.entityType == selfShareEntityType {
		u.notifySelfShare(&selfShareEvent{shareID: u.shareID, stopped: true, reason: reason})
	}
}

// subscribeRouteProbe answers the server's .routekey and .probe requests on
// the current connection. A bad nonce gets no answer (the server never sends
// one: it checks first).
func (u *UpstreamShareActor) subscribeRouteProbe() {
	if u.remoteNC == nil || u.routeKeyNow() == nil {
		return
	}
	for _, sub := range u.probeSubs {
		_ = sub.Unsubscribe()
	}
	u.probeSubs = nil
	base := fmt.Sprintf("ws.%s.share.%s.", u.workspace, u.shareID)
	answer := func(leaf string, reply func(key, data []byte) any) {
		sub, err := u.remoteNC.Subscribe(base+leaf, func(m *nats.Msg) {
			if m.Reply == "" {
				return
			}
			var r any
			if !u.withRouteKey(func(key []byte) { r = reply(key, m.Data) }) || r == nil {
				return
			}
			if data, err := json.Marshal(r); err == nil {
				_ = m.Respond(data)
			}
		})
		if err != nil {
			slog.Warn("upstream-share: subscribe route probe failed", "shareID", u.shareID, "leaf", leaf, "err", err)
			return
		}
		u.probeSubs = append(u.probeSubs, sub)
	}
	answer("routekey", func(key, _ []byte) any {
		return map[string]string{"route_key": base64.RawURLEncoding.EncodeToString(key)}
	})
	answer("probe", func(key, data []byte) any {
		var body struct {
			N string `json:"n"`
		}
		if json.Unmarshal(data, &body) != nil {
			return nil
		}
		nonce, err := routeprobe.ParseNonce(body.N)
		if err != nil {
			return nil
		}
		return map[string]string{"tag": routeprobe.Tag(key, u.sessionName, nonce)}
	})
}

// WEB-FULL a (out/t3w-relay/design-webfull-a.md): the web app rysh.ai serves
// for this session share sends its API calls to the server, which asks the
// host on ws.<W>.share.<id>.api (the server's alone: rysh-server
// serverOnlySubject) with the caller it took from the bearer. The host's web
// server answers them (web.ServeRelay: registrant only, allow-list, audit).

// relayAPITimeout bounds one relayed call on the host (a diff read included).
const relayAPITimeout = 10 * time.Second

// relayAPIInFlight caps relayed calls running at once on one share.
const relayAPIInFlight = 4

// subscribeRelayAPI answers .api on a session share's current connection.
func (u *UpstreamShareActor) subscribeRelayAPI() {
	if u.remoteNC == nil || u.entityType != selfShareEntityType {
		return
	}
	if u.relaySub != nil {
		_ = u.relaySub.Unsubscribe()
		u.relaySub = nil
	}
	if u.relaySlots == nil {
		u.relaySlots = make(chan struct{}, relayAPIInFlight)
	}
	subject := fmt.Sprintf("ws.%s.share.%s.api", u.workspace, u.shareID)
	sub, err := u.remoteNC.Subscribe(subject, func(m *nats.Msg) {
		if m.Reply == "" {
			return
		}
		select {
		case u.relaySlots <- struct{}{}:
		default:
			u.respondRelay(m, web.RelayResponse{Status: 429, Error: "too many calls in flight; retry when one answers"})
			return
		}
		go func() {
			defer func() { <-u.relaySlots }()
			u.respondRelay(m, u.serveRelayAPI(m.Data))
		}()
	})
	if err != nil {
		slog.Warn("upstream-share: subscribe relay api failed", "shareID", u.shareID, "err", err)
		return
	}
	u.relaySub = sub
}

// serveRelayAPI decodes one .api request and has the web server answer it.
func (u *UpstreamShareActor) serveRelayAPI(data []byte) web.RelayResponse {
	if len(data) > 2*web.RelayMaxBody {
		return web.RelayResponse{Status: 413, Error: "the call is too large"}
	}
	var env struct {
		Sender  string           `json:"sender"`
		Request web.RelayRequest `json:"request"`
	}
	if err := json.Unmarshal(data, &env); err != nil {
		return web.RelayResponse{Status: 400, Error: "malformed relay call"}
	}
	var srv *web.Server
	if u.relayWeb != nil {
		srv = u.relayWeb()
	}
	if srv == nil {
		return web.RelayResponse{ID: env.Request.ID, Status: 503, Error: "the rysh web app is not running on this computer (##rysh web start)"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), relayAPITimeout)
	defer cancel()
	return srv.ServeRelay(ctx, web.RelayCaller{Sender: env.Sender, Registrant: u.myRelayID(), ShareID: u.shareID, RyshDir: u.ryshDir}, env.Request)
}

func (u *UpstreamShareActor) respondRelay(m *nats.Msg, res web.RelayResponse) {
	if out, err := json.Marshal(res); err == nil {
		_ = m.Respond(out)
	}
}

// relayWebQuery asks the workspace, in-process, for its web server.
type relayWebQuery struct{}

// relayWebAnswer is the workspace's web server (nil = not running).
type relayWebAnswer struct{ srv *web.Server }

// relayWebOf returns a lookup of the workspace's current web server.
func relayWebOf(sys *actor.ActorSystem, wsPID *actor.PID) func() *web.Server {
	return func() *web.Server {
		res, err := sys.Root.RequestFuture(wsPID, &relayWebQuery{}, 2*time.Second).Result()
		if err != nil {
			return nil
		}
		if a, ok := res.(*relayWebAnswer); ok {
			return a.srv
		}
		return nil
	}
}
