// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// Design 119 S3: ##share session shares the whole session by relay through
// rysh.ai as entity type "session". R-6 holds on the host whatever the server
// says: only view and control frames, from the share's own registrant, and no
// line that starts with "#" (H-1, SS-4). Every refusal is acked with an error
// and audited to .rysh/audit/remote.jsonl (route relay, scope_denied).

const selfShareMe = "user-me"

// ackRecorder collects the raw JSON acks published on a share's .command.ack.
type ackRecorder struct {
	mu   sync.Mutex
	acks []msg.MsgUpstreamCommandAck
}

func recordAcks(t *testing.T, nc *nats.Conn, subject string) *ackRecorder {
	t.Helper()
	r := &ackRecorder{}
	sub, err := nc.Subscribe(subject, func(m *nats.Msg) {
		var a msg.MsgUpstreamCommandAck
		_ = json.Unmarshal(m.Data, &a)
		r.mu.Lock()
		r.acks = append(r.acks, a)
		r.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("subscribe %s: %v", subject, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	_ = nc.Flush()
	return r
}

func (r *ackRecorder) all() []msg.MsgUpstreamCommandAck {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]msg.MsgUpstreamCommandAck(nil), r.acks...)
}

// selfShareActor is a connected share in control mode whose own user id is
// selfShareMe, auditing into a fresh rysh dir.
func selfShareActor(t *testing.T, entityType string) (*UpstreamShareActor, *nats.Conn, string) {
	t.Helper()
	nc, _ := startJetStreamNATS(t, t.TempDir())
	dir := t.TempDir()
	u := &UpstreamShareActor{
		pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()), remoteNC: nc, connected: true,
		workspace: "W", shareID: "S", entityType: entityType, entityID: "pane-1", mode: "control",
		paneIDs: []string{"pane-1"}, ryshDir: dir, selfUserID: func() string { return selfShareMe },
	}
	return u, nc, dir
}

type relayAuditLine struct {
	Route, Source, Action, Result, Detail string
}

func readRelayAudit(t *testing.T, dir string) []relayAuditLine {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, "audit", "remote.jsonl"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("open audit: %v", err)
	}
	defer f.Close()
	var out []relayAuditLine
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l relayAuditLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("audit line %q: %v", sc.Text(), err)
		}
		out = append(out, l)
	}
	return out
}

// assertRefusedOnce: one more failed ack with an error, one more scope_denied
// line by relay naming the sender, and the payload in neither.
func assertRefusedOnce(t *testing.T, name string, acks *ackRecorder, dir, sender, payload string, before int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(acks.all()) <= before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := acks.all()
	if len(got) != before+1 {
		t.Fatalf("%s: %d ack(s), want exactly %d", name, len(got), before+1)
	}
	if a := got[before]; a.Success || a.Error == "" {
		t.Fatalf("%s: ack %+v, want a failure with a visible error", name, a)
	}
	lines := readRelayAudit(t, dir)
	if len(lines) != before+1 {
		t.Fatalf("%s: %d audit line(s), want %d", name, len(lines), before+1)
	}
	l := lines[before]
	if l.Route != "relay" || l.Action != "scope_denied" || l.Source != sender {
		t.Fatalf("%s: audit line %+v, want route relay, action scope_denied, source %q", name, l, sender)
	}
	raw, _ := json.Marshal(l)
	if payload != "" && strings.Contains(string(raw), payload) {
		t.Fatalf("%s: the audit line carries the payload: %s", name, raw)
	}
}

func TestSessionShareRefusesEveryFrameOutsideViewAndControl(t *testing.T) {
	u, nc, dir := selfShareActor(t, "session")
	acks := recordAcks(t, nc, "ws.W.share.S.command.ack")
	inbox := recordSubject(t, nc, msg.T("ws", "inbox"))
	panes := recordSubject(t, nc, msg.T("pane", "*", "inbox"))

	for i, ct := range []string{"exec_rysh", "invoke_op", "webpane_open", "webpane_navigate", "fs", "port_forward", "no_such_frame"} {
		u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: ct, CommandType: ct, Payload: "rysh web devices", SenderID: selfShareMe})
		assertRefusedOnce(t, ct, acks, dir, selfShareMe, "rysh web devices", i)
	}
	settle(t, nc)
	if s, _ := inbox.seen(); len(s) != 0 {
		t.Fatalf("a refused frame reached the workspace inbox: %v", s)
	}
	if s, _ := panes.seen(); len(s) != 0 {
		t.Fatalf("a refused frame reached a pane: %v", s)
	}
}

func TestSessionShareRefusesHashLines(t *testing.T) {
	u, nc, dir := selfShareActor(t, "session")
	acks := recordAcks(t, nc, "ws.W.share.S.command.ack")
	inbox := recordSubject(t, nc, msg.T("ws", "inbox"))
	panes := recordSubject(t, nc, msg.T("pane", "*", "inbox"))

	n := 0
	for _, ct := range []string{"submit_input", "exec_shell", "exec_prompt", "exec_chat"} {
		for _, p := range []string{"##rysh web devices", "##>event:print:x", "####x", "  #notes", "ls\n  ##rysh web devices"} {
			u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: "c", CommandType: ct, Payload: p, SenderID: selfShareMe})
			assertRefusedOnce(t, ct+" "+p, acks, dir, selfShareMe, "web devices", n)
			n++
		}
	}
	settle(t, nc)
	if s, _ := inbox.seen(); len(s) != 0 {
		t.Fatalf("a # line reached the workspace inbox: %v", s)
	}
	if s, _ := panes.seen(); len(s) != 0 {
		t.Fatalf("a # line reached a pane inbox: %v", s)
	}
}

func TestSessionShareRefusesASenderThatIsNotTheRegistrant(t *testing.T) {
	u, nc, dir := selfShareActor(t, "session")
	acks := recordAcks(t, nc, "ws.W.share.S.command.ack")
	panes := recordSubject(t, nc, msg.T("pane", "*", "inbox"))

	for i, sender := range []string{"someone-else", ""} {
		u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: "c", CommandType: "exec_shell", Payload: "ls", SenderID: sender})
		assertRefusedOnce(t, "sender "+sender, acks, dir, sender, "", i)
	}
	// Our own id not learned yet: nobody is the registrant, so nothing passes.
	u.selfUserID = func() string { return "" }
	u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: "c", CommandType: "exec_shell", Payload: "ls", SenderID: ""})
	assertRefusedOnce(t, "unknown self", acks, dir, "", "", 2)
	settle(t, nc)
	if s, _ := panes.seen(); len(s) != 0 {
		t.Fatalf("a frame from another sender reached a pane: %v", s)
	}
}

func TestSessionShareControlFramesStillWork(t *testing.T) {
	u, nc, dir := selfShareActor(t, "session")
	acks := recordAcks(t, nc, "ws.W.share.S.command.ack")
	panes := recordSubject(t, nc, msg.T("pane", "*", "inbox"))
	raw := recordSubject(t, nc, msg.T("pane", "*", "rawinput"))
	inbox := recordSubject(t, nc, msg.T("ws", "inbox"))

	u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: "c1", CommandType: "exec_shell", Payload: "ls -la", SenderID: selfShareMe})
	panes.waitFor(t, 1)
	// A raw "##rysh" typed key by key is PTY bytes only: no rysh dispatch.
	keys := base64.StdEncoding.EncodeToString([]byte("##rysh web devices\r"))
	u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: "c2", CommandType: "raw_keystroke", Payload: keys, SenderID: selfShareMe})
	raw.waitFor(t, 1)
	settle(t, nc)

	if got := acks.all(); len(got) != 1 || !got[0].Success {
		t.Fatalf("acks %+v, want one success for exec_shell", got)
	}
	if s, _ := inbox.seen(); len(s) != 0 {
		t.Fatalf("a control frame reached the workspace inbox (rysh dispatch): %v", s)
	}
	if lines := readRelayAudit(t, dir); len(lines) != 0 {
		t.Fatalf("allowed frames were audited as refusals: %+v", lines)
	}
}

func TestOtherShareTypesKeepTodaysCommandPath(t *testing.T) {
	u, nc, dir := selfShareActor(t, "pane")
	inbox := recordSubject(t, nc, msg.T("ws", "inbox"))

	// A pane share relays #### from its controller (not narrowed by S3).
	u.handleRemoteCommand(&msg.MsgUpstreamCommand{CommandID: "c", CommandType: "exec_rysh", Payload: "tab name x", SenderID: "a-member"})
	inbox.waitFor(t, 1)
	if lines := readRelayAudit(t, dir); len(lines) != 0 {
		t.Fatalf("a pane share wrote relay audit lines: %+v", lines)
	}
}

func TestSessionShareRefusesFileBrowse(t *testing.T) {
	u, nc, dir := selfShareActor(t, "session")
	u.restrictions.AllowFileBrowse = true
	u.sharedRootFolder = t.TempDir()
	u.subscribeFileBrowse()
	defer u.unsubscribeFileBrowse()

	req, _ := json.Marshal(map[string]string{"request_id": "r1", "op": "list", "path": "."})
	res, err := nc.Request(fsSubject("W", "S"), req, 5*time.Second)
	if err != nil {
		t.Fatalf("fs request: %v", err)
	}
	var reply struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(res.Data, &reply)
	if reply.OK || reply.Error != "scope_denied" {
		t.Fatalf("fs reply %s, want ok=false error=scope_denied", res.Data)
	}
	lines := readRelayAudit(t, dir)
	if len(lines) != 1 || lines[0].Action != "scope_denied" || lines[0].Route != "relay" {
		t.Fatalf("audit %+v, want one relay scope_denied line", lines)
	}
}

func TestSessionShareInvokeOpIsRefusedNotRun(t *testing.T) {
	u, nc, dir := selfShareActor(t, "session")
	u.shareAPI = true
	acks := recordAcks(t, nc, "ws.W.share.S.command.ack")
	u.subscribeRemoteCommands()

	m := nats.NewMsg("ws.W.share.S.command")
	m.Header.Set(shareCommandSenderHeader, selfShareMe)
	m.Data, _ = json.Marshal(map[string]string{"command_id": "c", "command_type": "invoke_op", "payload": "{}"})
	if err := nc.PublishMsg(m); err != nil {
		t.Fatal(err)
	}
	assertRefusedOnce(t, "invoke_op on the bus", acks, dir, selfShareMe, "", 0)
}

// eventSink collects what a share actor tells its workspace in-process.
type eventSink struct {
	mu  sync.Mutex
	evs []selfShareEvent
}

func (e *eventSink) note(ev *selfShareEvent) {
	e.mu.Lock()
	e.evs = append(e.evs, *ev)
	e.mu.Unlock()
}

func (e *eventSink) wait(t *testing.T, n int) []selfShareEvent {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		e.mu.Lock()
		got := append([]selfShareEvent(nil), e.evs...)
		e.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) {
			if len(got) != n {
				t.Fatalf("workspace got %d event(s) %+v, want %d", len(got), got, n)
			}
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The server alone publishes .stop (rysh-server serverOnlySubject); the host
// ends its session share when it arrives. It reaches the workspace in-process,
// never over ws.inbox, which any bus client may publish to.
func TestSessionShareStopFromTheServerEndsTheShare(t *testing.T) {
	u, nc, _ := selfShareActor(t, "session")
	sink := &eventSink{}
	u.selfShareNotify = sink.note
	inbox := recordSubject(t, nc, msg.T("ws", "inbox"))
	u.subscribeServerStop()

	if err := nc.Publish("ws.W.share.S.stop", []byte(`{"reason":"owner_stop"}`)); err != nil {
		t.Fatal(err)
	}
	got := sink.wait(t, 1)
	if !got[0].stopped || got[0].shareID != "S" || got[0].reason != "owner_stop" {
		t.Fatalf("workspace got %+v, want a stop of S for owner_stop", got[0])
	}
	settle(t, nc)
	if s, _ := inbox.seen(); len(s) != 0 {
		t.Fatalf("the stop travelled the bus: %v", s)
	}
}

// SS-2: the server's presence names the controller; the host passes it on.
func TestSessionSharePresenceNamesTheRelayController(t *testing.T) {
	u, _, _ := selfShareActor(t, "session")
	sink := &eventSink{}
	u.selfShareNotify = sink.note
	u.noteRelayPresence([]byte(`{"viewers":[{"user_id":"user-me","surface":"web","controlling":true}],"controller_user_id":"user-me"}`))
	u.noteRelayPresence([]byte(`{"viewers":[],"controller_user_id":""}`))
	got := sink.wait(t, 2)
	if got[0].controller != selfShareMe || got[0].surface != "web" || got[1].controller != "" {
		t.Fatalf("events %+v, want control by user-me from web, then nobody", got)
	}
	p, _, _ := selfShareActor(t, "pane")
	psink := &eventSink{}
	p.selfShareNotify = psink.note
	p.noteRelayPresence([]byte(`{"controller_user_id":"x"}`))
	psink.wait(t, 0)
}

func TestSessionShareMirrorsTheActiveRealTab(t *testing.T) {
	snap := domain.WorkspaceSnapshot{ActiveTabID: "tab-B", Tabs: []domain.TabSnapshot{{ID: "tab-A"}, {ID: "tab-B"}}}
	if got := findMirrorEntityTab(snap, "session", "sess"); got == nil || got.ID != "tab-B" {
		t.Fatalf("session entity tab = %+v, want the active tab-B", got)
	}
	// A mirror of someone else's share is never relayed.
	snap.ActiveTabID = mirrorTabID("their-share")
	if got := findMirrorEntityTab(snap, "session", "sess"); got == nil || got.ID != "tab-A" {
		t.Fatalf("session entity tab with a mirror active = %+v, want the first real tab", got)
	}
	if !isMirrorEntityType("session") {
		t.Fatal("a session share must stream as a mirrored tab")
	}
}

// registryRecorder stands in for the share registry and keeps what it is sent.
type registryRecorder struct {
	mu   sync.Mutex
	msgs []interface{}
}

func (r *registryRecorder) got() []interface{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]interface{}(nil), r.msgs...)
}

func selfShareWorkspace(t *testing.T) (*WorkspaceActor, *registryRecorder) {
	t.Helper()
	nc := startInProcessNATS(t)
	sys := actor.NewActorSystem()
	rec := &registryRecorder{}
	pid := sys.Root.Spawn(actor.PropsFromFunc(func(c actor.Context) {
		switch m := c.Message().(type) {
		case *msg.MsgShareEntity, *msg.MsgUnshareEntity:
			rec.mu.Lock()
			rec.msgs = append(rec.msgs, m)
			rec.mu.Unlock()
		}
	}))
	w := &WorkspaceActor{
		pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry()), actorSystem: sys, shareRegistryPID: pid,
		sessionName: "main", localShares: map[string]string{}, shareRecords: map[string]shareKV{},
	}
	w.cfg.Upstream.Enabled = true
	return w, rec
}

func waitRegistry(t *testing.T, rec *registryRecorder, n int) []interface{} {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(rec.got()) < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	got := rec.got()
	if len(got) != n {
		t.Fatalf("registry got %d message(s) %+v, want %d", len(got), got, n)
	}
	return got
}

func TestShareSessionStartsOneControlSessionShare(t *testing.T) {
	w, rec := selfShareWorkspace(t)
	var out strings.Builder
	w.handleShareCommand(&out, "pane-1", []string{"session"})
	got := waitRegistry(t, rec, 1)
	se, ok := got[0].(*msg.MsgShareEntity)
	if !ok || se.EntityType != "session" || se.Mode != "control" || se.ShareID == "" {
		t.Fatalf("registry got %+v, want a control share of entity type session", got[0])
	}
	if id, err := uuid.Parse(se.ShareID); err != nil || id.Version() != 4 {
		t.Fatalf("share id %q is not a random (v4) uuid", se.ShareID)
	}
	// FIX-W1 (security-lead 1380): control by relay is a shell as you.
	for _, want := range []string{se.ShareID, "##share session stop", "not end-to-end",
		"types into this computer's shell as you, files included",
		"file browsing, browser panes, ports and rysh commands are not offered by relay"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output %q does not say %q", out.String(), want)
		}
	}
	if len(w.shareRecords) != 0 {
		t.Fatalf("a session share was persisted (would come back by itself on restart): %+v", w.shareRecords)
	}

	// A second start replaces the first, with a new id.
	out.Reset()
	w.handleShareCommand(&out, "pane-1", []string{"session"})
	got = waitRegistry(t, rec, 3)
	if un, ok := got[1].(*msg.MsgUnshareEntity); !ok || un.EntityID != se.EntityID {
		t.Fatalf("second start sent %+v first, want the old share ended", got[1])
	}
	if se2, ok := got[2].(*msg.MsgShareEntity); !ok || se2.ShareID == se.ShareID {
		t.Fatalf("second start = %+v, want a new share id", got[2])
	}

	out.Reset()
	w.handleShareCommand(&out, "pane-1", []string{"session", "stop"})
	got = waitRegistry(t, rec, 4)
	if _, ok := got[3].(*msg.MsgUnshareEntity); !ok || w.selfShareID != "" {
		t.Fatalf("stop sent %+v (selfShareID %q), want the share ended", got[3], w.selfShareID)
	}
}

func TestServerStopEndsOnlyTheCurrentSessionShare(t *testing.T) {
	w, rec := selfShareWorkspace(t)
	var out strings.Builder
	w.handleShareCommand(&out, "pane-1", []string{"session"})
	se := waitRegistry(t, rec, 1)[0].(*msg.MsgShareEntity)

	w.handleSelfShareEvent(&selfShareEvent{shareID: "an-old-share", stopped: true, reason: "owner_stop"})
	time.Sleep(50 * time.Millisecond)
	if len(rec.got()) != 1 || w.selfShareID != se.ShareID {
		t.Fatal("a stop for another share id ended the current one")
	}
	w.handleSelfShareEvent(&selfShareEvent{shareID: se.ShareID, stopped: true, reason: "password_reset"})
	got := waitRegistry(t, rec, 2)
	if _, ok := got[1].(*msg.MsgUnshareEntity); !ok || w.selfShareID != "" {
		t.Fatalf("server stop sent %+v, want the share ended", got[1])
	}
}

// SS-2: while a relay controller holds the session, every client's snapshot
// carries the notice (who, where, since, how to end it); it clears when
// control is let go or the share ends.
func TestRelayControlNoticeIsInTheSnapshot(t *testing.T) {
	w, rec := selfShareWorkspace(t)
	var out strings.Builder
	w.handleShareCommand(&out, "pane-1", []string{"session"})
	se := waitRegistry(t, rec, 1)[0].(*msg.MsgShareEntity)

	var snap domain.WorkspaceSnapshot
	w.snapshotRelay(&snap)
	if snap.RelayControl != "" {
		t.Fatalf("notice %q before anyone controls", snap.RelayControl)
	}
	w.handleSelfShareEvent(&selfShareEvent{shareID: "an-old-share", controller: selfShareMe, surface: "web"})
	w.snapshotRelay(&snap)
	if snap.RelayControl != "" {
		t.Fatal("control of another share id raised the notice")
	}
	w.handleSelfShareEvent(&selfShareEvent{shareID: se.ShareID, controller: selfShareMe, surface: "web"})
	w.snapshotRelay(&snap)
	for _, want := range []string{"RELAY CONTROL", "web", "since ", "##share session stop"} {
		if !strings.Contains(snap.RelayControl, want) {
			t.Fatalf("notice %q does not say %q", snap.RelayControl, want)
		}
	}
	w.handleSelfShareEvent(&selfShareEvent{shareID: se.ShareID, controller: ""})
	w.snapshotRelay(&snap)
	if snap.RelayControl != "" {
		t.Fatalf("notice %q after control was let go", snap.RelayControl)
	}
	w.handleSelfShareEvent(&selfShareEvent{shareID: se.ShareID, controller: selfShareMe, surface: "desktop"})
	out.Reset()
	w.handleShareCommand(&out, "pane-1", []string{"session", "stop"})
	w.snapshotRelay(&snap)
	if snap.RelayControl != "" {
		t.Fatalf("notice %q after ##share session stop", snap.RelayControl)
	}
}

func TestShareSessionRefusedWhenManagedSharesOff(t *testing.T) {
	w, rec := selfShareWorkspace(t)
	w.managed.rules.SharesOff = true
	var out strings.Builder
	w.handleShareCommand(&out, "pane-1", []string{"session"})
	time.Sleep(50 * time.Millisecond)
	if len(rec.got()) != 0 {
		t.Fatal("a managed host with shares off started a session share")
	}
	// The refusal is the policy's, not an unknown subcommand's.
	if !strings.Contains(out.String(), "[policy] refused: sharing (privacy.shares: off)") {
		t.Fatalf("output %q is not the managed refusal", out.String())
	}
}
