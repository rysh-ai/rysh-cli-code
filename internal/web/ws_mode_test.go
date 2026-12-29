// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// SH-1 C2 (defence in depth, SH-h): the fleet relay offers rysh-mode.watch or
// rysh-mode.control beside the token; the guest then holds that stream to the
// mode, even on the owner door. Watch = the sharee reads (SH-i) only; control =
// those reads + submit_input, raw_key_input, agentic_cancel with a pane id
// (submit_input never in rysh mode). An unknown or doubled mode is refused at
// the upgrade.

// dialMode opens /ws on the owner door offering protos as subprotocols.
func dialMode(t *testing.T, port int, protos ...string) (*websocket.Conn, int, error) {
	t.Helper()
	d := *websocket.DefaultDialer
	d.Subprotocols = protos
	conn, resp, err := d.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws?stream=0", port), controlSecretHeaders())
	code := 0
	if resp != nil {
		code = resp.StatusCode
		if resp.Body != nil {
			resp.Body.Close()
		}
	}
	if conn != nil {
		t.Cleanup(func() { conn.Close() })
	}
	return conn, code, err
}

// wantModeRefused reads frames until a command_refused for action arrives.
func wantModeRefused(t *testing.T, conn *websocket.Conn, action string) {
	t.Helper()
	f := readWSType(t, conn, "command_refused", 3*time.Second)
	if f["action"] != action || !strings.Contains(fmt.Sprint(f["need"]), "mode") {
		t.Fatalf("command_refused = %v, want action %q refused by the stream mode", f, action)
	}
}

// wantNothing fails when sub receives a message within d.
func wantNothing(t *testing.T, sub *nats.Subscription, d time.Duration, what string) {
	t.Helper()
	if m, err := sub.NextMsg(d); err == nil {
		t.Fatalf("%s reached the bus: %s", what, m.Data)
	}
}

func TestWatchModeRefusesInputEvenOnTheOwnerDoor(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.watch")
	if err != nil {
		t.Fatalf("dial watch: %v (status %d)", err, code)
	}
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hi", "pane_id": "pane-1"})
	wantModeRefused(t, conn, "submit_input")
	sendWSCommand(t, conn, "raw_key_input", map[string]any{"pane_id": "pane-1", "data": base64.StdEncoding.EncodeToString([]byte("\r"))})
	wantModeRefused(t, conn, "raw_key_input")
	for _, read := range []string{"pane_timeline", "diff_files", "board_get", "share_list", "company_query"} {
		sendWSCommand(t, conn, read, map[string]any{"pane_id": "pane-1"})
		wantModeRefused(t, conn, read)
	}
	wantNothing(t, inbox, 300*time.Millisecond, "watch submit_input")
	wantNothing(t, raw, 100*time.Millisecond, "watch raw_key_input")
}

func TestControlModeAllowsPaneInputOnly(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hi"})
	wantModeRefused(t, conn, "submit_input")
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "##rysh web", "mode": "rysh", "pane_id": "pane-1"})
	wantModeRefused(t, conn, "submit_input")
	for _, act := range []string{"resize_pane", "create_pane", "diff_files", "pane_timeline"} {
		sendWSCommand(t, conn, act, map[string]any{"pane_id": "pane-1"})
		wantModeRefused(t, conn, act)
	}
	wantNothing(t, inbox, 300*time.Millisecond, "a refused control command")

	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hi", "mode": "shell", "pane_id": "pane-1"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input with a pane id did not reach ws.inbox: %v", err)
	}
	sendWSCommand(t, conn, "raw_key_input", map[string]any{"pane_id": "pane-1", "data": base64.StdEncoding.EncodeToString([]byte("\r"))})
	if _, err := raw.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control raw_key_input with a pane id did not reach the pane: %v", err)
	}
}

// serveAgentPanes answers ws.snapshot with one pane per entry of programs
// (pane id -> foreground program, "" = at its shell prompt).
func serveAgentPanes(t *testing.T, nc *nats.Conn, programs map[string]string) {
	t.Helper()
	var panes []domain.PaneSnapshot
	for id, prog := range programs {
		panes = append(panes, paneJSON(t, map[string]any{"id": id, "program": prog, "attention": "none"}))
	}
	sub, err := nc.Subscribe(msg.T("ws", "snapshot"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		snap := domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{{
			Lanes: []domain.LaneSnapshot{{PaneGroups: []domain.PaneGroupSnapshot{{Panes: panes}}}},
		}}}
		data, _ := json.Marshal(&msg.MsgWorkspaceSnapshotReply{Snapshot: snap})
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagWorkspaceSnapshotReply, Payload: data})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatalf("subscribe ws.snapshot: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
}

// rawKey is a raw_key_input params map for pane with the bytes k.
func rawKey(pane, k string) map[string]any {
	return map[string]any{"pane_id": pane, "data": base64.StdEncoding.EncodeToString([]byte(k))}
}

// C2b (5b62aedb CB-1, SH-b mirror): control input goes only to a pane whose
// foreground program is an agent CLI; a shell pane, another program, an
// unknown pane, or no snapshot is refused with mode_denied.
func TestControlInputOnlyToAgentPanes(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude", "pane-2": "", "pane-3": "vim"})
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	shell, err := nc.SubscribeSync(msg.T("pane", "pane-2", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, pane := range []string{"pane-2", "pane-3", "pane-9"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": "ls", "mode": "shell", "pane_id": pane})
		wantModeRefused(t, conn, "submit_input")
	}
	sendWSCommand(t, conn, "raw_key_input", rawKey("pane-2", "\r"))
	wantModeRefused(t, conn, "raw_key_input")
	wantNothing(t, inbox, 300*time.Millisecond, "control submit_input to a non-agent pane")
	wantNothing(t, shell, 100*time.Millisecond, "control raw_key_input to a shell pane")

	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hi", "mode": "shell", "pane_id": "pane-1"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input to the claude pane did not reach ws.inbox: %v", err)
	}
}

// C2b (CB-1, SH-j mirror): raw keys from a control stream are one key per
// frame from Enter, Tab, Backspace, a lone Esc and the arrows; printable text,
// control bytes, other escapes and several keys in one frame are refused.
func TestControlRawKeysOnlyTheKeySet(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, k := range []string{"l", "!", "\x03", "\x04", "\x1a", "\x1c", "\r\r", "\x1b[1;5A", "\x1b[H", "ls\r"} {
		sendWSCommand(t, conn, "raw_key_input", rawKey("pane-1", k))
		wantModeRefused(t, conn, "raw_key_input")
	}
	wantNothing(t, raw, 300*time.Millisecond, "a raw key outside the key set")
	for _, k := range []string{"\r", "\t", "\x7f", "\x1b", "\x1b[A", "\x1b[B", "\x1b[C", "\x1b[D"} {
		sendWSCommand(t, conn, "raw_key_input", rawKey("pane-1", k))
		if _, err := raw.NextMsg(3 * time.Second); err != nil {
			t.Fatalf("control raw key %q to the claude pane did not reach it: %v", k, err)
		}
	}
}

// C2b: with no snapshot answer the pane cannot be counted as an agent pane, so
// control input is refused (fails closed).
func TestControlInputRefusedWithoutASnapshot(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hi", "pane_id": "pane-1"})
	f := readWSType(t, conn, "command_refused", 6*time.Second)
	if f["action"] != "submit_input" {
		t.Fatalf("command_refused = %v, want submit_input refused", f)
	}
	wantNothing(t, inbox, 300*time.Millisecond, "control submit_input with no snapshot")
}

// C2b CB-2 (5b62aedb 17047): a control stream's submit_input modes are an
// allow list: shell only (the pane types it into the program, server
// pane_exec.go). Every other mode, the empty one included, is refused.
func TestControlSubmitInputModesAreAnAllowList(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, mode := range []string{"", "prompt", "rysh", "chat", "pipeline", "web", "company", "email", "external", "someone"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hello", "mode": mode, "pane_id": "pane-1"})
		wantModeRefused(t, conn, "submit_input")
	}
	wantNothing(t, inbox, 300*time.Millisecond, "control submit_input in a mode off the allow list")
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hello", "mode": "shell", "pane_id": "pane-1"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input in shell mode did not reach ws.inbox: %v", err)
	}
}

// C2b CB-2 + CB-3 (SH-k mirror): the workspace runs ##, ####, #<command>, @
// and @@ lines before it looks at the mode (actors/workspace_rysh.go
// routeInput), and an agent pane runs a ! line as a shell command. A control
// stream's submit_input is refused when any line's first non-space character
// is #, ! or @, or the text holds a C0 control other than tab, LF, CR, or ESC.
func TestControlSubmitInputRefusesCommandLines(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "## stop", "pane_id": "pane-1"})
	wantModeRefused(t, conn, "submit_input")
	for _, text := range []string{"## stop", "##rysh web", "####x", "#mine", "  # x", "hello\n## stop", "hello\r!ls",
		"\n!id", "!ls", " !ls", "@@bot do it", "@bot hi", "hi\r\n@x", "a\x1b[Hb", "a\x01b", "a\x7fb"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": text, "mode": "shell", "pane_id": "pane-1"})
		wantModeRefused(t, conn, "submit_input")
	}
	wantNothing(t, inbox, 300*time.Millisecond, "a control command line")
	for _, text := range []string{"hello", "fix the bug # later", "mail me@x.io", "a\tb", "line one\nline two"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": text, "mode": "shell", "pane_id": "pane-1"})
		if _, err := inbox.NextMsg(3 * time.Second); err != nil {
			t.Fatalf("control submit_input %q did not reach ws.inbox: %v", text, err)
		}
	}
}

// paneJSON is a pane as the daemon's snapshot JSON carries it (C2d: the
// attention and permission_mode keys are read from the wire, like the relay).
func paneJSON(t *testing.T, fields map[string]any) domain.PaneSnapshot {
	t.Helper()
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal pane: %v", err)
	}
	var p domain.PaneSnapshot
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("unmarshal pane: %v", err)
	}
	return p
}

// servePanes answers ws.snapshot with panes as given (program, meta).
func servePanes(t *testing.T, nc *nats.Conn, panes ...domain.PaneSnapshot) {
	t.Helper()
	sub, err := nc.Subscribe(msg.T("ws", "snapshot"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		snap := domain.WorkspaceSnapshot{Tabs: []domain.TabSnapshot{{
			Lanes: []domain.LaneSnapshot{{PaneGroups: []domain.PaneGroupSnapshot{{Panes: panes}}}},
		}}}
		data, _ := json.Marshal(&msg.MsgWorkspaceSnapshotReply{Snapshot: snap})
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagWorkspaceSnapshotReply, Payload: data})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatalf("subscribe ws.snapshot: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
}

// C2c CB-4a (T2 3494 via 5b62aedb 17054): a control sharee never changes the
// owner's agent permissions, so a line whose first non-space character is /
// (claude /permissions, /add-dir, /hooks, /config) is refused, after leading
// spaces and tabs too.
func TestControlSubmitInputRefusesSlashLines(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, text := range []string{"/permissions", "/add-dir /", "  /hooks", "\t/config", " \t /model", "hi\n/permissions", "ok\r\t/add-dir x"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": text, "mode": "shell", "pane_id": "pane-1"})
		wantModeRefused(t, conn, "submit_input")
	}
	wantNothing(t, inbox, 300*time.Millisecond, "a control slash line")
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "read src/a/b.go", "mode": "shell", "pane_id": "pane-1"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input with a mid-line slash did not reach ws.inbox: %v", err)
	}
}

// C2c CB-4c: while the pane needs its owner (attention needs_you: an agent's
// permission or question prompt, an approval held at the gate) every control
// line and key is refused, and the refusal says the owner must answer.
func TestControlRefusedWhileThePaneNeedsTheOwner(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	needs := func(reason string) map[string]string {
		return map[string]string{domain.PaneMetaAttention: domain.AttentionNeedsYou, domain.PaneMetaAttentionReason: reason}
	}
	servePanes(t, nc,
		paneJSON(t, map[string]any{"id": "pane-1", "program": "claude", "meta": needs(domain.AttentionReasonPrompt), "attention": domain.AttentionReasonPrompt}),
		paneJSON(t, map[string]any{"id": "pane-2", "program": "codex", "meta": needs(domain.AttentionReasonApproval), "attention": domain.AttentionReasonApproval}),
		paneJSON(t, map[string]any{"id": "pane-3", "program": "claude", "attention": "none"}))
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, pane := range []string{"pane-1", "pane-2"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": "yes", "mode": "shell", "pane_id": pane})
		f := readWSType(t, conn, "command_refused", 3*time.Second)
		if f["action"] != "submit_input" || !strings.Contains(fmt.Sprint(f["error"]), "owner must answer") {
			t.Fatalf("command_refused = %v, want submit_input refused because the owner must answer", f)
		}
	}
	for _, k := range []string{"\r", "\x1b[B"} {
		sendWSCommand(t, conn, "raw_key_input", rawKey("pane-1", k))
		f := readWSType(t, conn, "command_refused", 3*time.Second)
		if f["action"] != "raw_key_input" || !strings.Contains(fmt.Sprint(f["error"]), "owner must answer") {
			t.Fatalf("command_refused = %v, want raw_key_input refused because the owner must answer", f)
		}
	}
	wantNothing(t, inbox, 300*time.Millisecond, "control input to a pane that needs its owner")
	wantNothing(t, raw, 100*time.Millisecond, "a control key to a pane that needs its owner")
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "go on", "mode": "shell", "pane_id": "pane-3"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input to the free claude pane did not reach ws.inbox: %v", err)
	}
}

// C2c CB-4b: raw keys are an exact byte list; Shift+Tab (claude's permission
// mode switch), modified arrows, SS3 arrows, Alt+Enter and a bracketed paste
// are refused. A guard: the C2b key set already holds this.
func TestControlRawKeysRefuseShiftTabAndModifiedKeys(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, k := range []string{"\x1b[Z", "\x1b[1;2A", "\x1b[1;3B", "\x1bOA", "\x1b\r", "\x1b[200~ls\x1b[201~", "\x1b[200~"} {
		sendWSCommand(t, conn, "raw_key_input", rawKey("pane-1", k))
		wantModeRefused(t, conn, "raw_key_input")
	}
	wantNothing(t, raw, 300*time.Millisecond, "Shift+Tab or a modified key")
}

// C2d CC-1 / UK-3 (5b62aedb 17057, T2 3496): a control line or key reaches an
// agent pane only when the pane's attention is exactly none. A snapshot
// without the key (an older daemon), an empty or an unknown value refuses.
func TestControlRefusedUnlessAttentionIsNone(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	servePanes(t, nc,
		paneJSON(t, map[string]any{"id": "pane-1", "program": "claude"}),
		paneJSON(t, map[string]any{"id": "pane-2", "program": "claude", "attention": ""}),
		paneJSON(t, map[string]any{"id": "pane-3", "program": "codex", "attention": "later"}),
		paneJSON(t, map[string]any{"id": "pane-4", "program": "claude", "attention": "none"}))
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, pane := range []string{"pane-1", "pane-2", "pane-3"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": "go on", "mode": "shell", "pane_id": pane})
		wantModeRefused(t, conn, "submit_input")
	}
	sendWSCommand(t, conn, "raw_key_input", rawKey("pane-1", "\r"))
	wantModeRefused(t, conn, "raw_key_input")
	wantNothing(t, inbox, 300*time.Millisecond, "control input to a pane whose attention is not none")
	wantNothing(t, raw, 100*time.Millisecond, "a control key to a pane whose attention is not none")
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "go on", "mode": "shell", "pane_id": "pane-4"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input to a pane with attention none did not reach ws.inbox: %v", err)
	}
}

// C2d UK-2 (T2 3496), the guest mirror: a pane whose agent runs without
// permission prompts (permission_mode bypass) takes no control line or key;
// default and unknown do (unknown is the share UI's warning, CB-4d).
func TestControlRefusedOnABypassPane(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	servePanes(t, nc,
		paneJSON(t, map[string]any{"id": "pane-1", "program": "claude", "attention": "none", "permission_mode": "bypass"}),
		paneJSON(t, map[string]any{"id": "pane-2", "program": "claude", "attention": "none", "permission_mode": "unknown"}),
		paneJSON(t, map[string]any{"id": "pane-3", "program": "codex", "attention": "none", "permission_mode": "default"}))
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	raw, err := nc.SubscribeSync(msg.T("pane", "pane-1", "rawinput"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "go on", "mode": "shell", "pane_id": "pane-1"})
	f := readWSType(t, conn, "command_refused", 3*time.Second)
	if f["action"] != "submit_input" || !strings.Contains(fmt.Sprint(f["error"]), "without permission prompts") {
		t.Fatalf("command_refused = %v, want submit_input refused because the agent runs without permission prompts", f)
	}
	sendWSCommand(t, conn, "raw_key_input", rawKey("pane-1", "\r"))
	wantModeRefused(t, conn, "raw_key_input")
	wantNothing(t, inbox, 300*time.Millisecond, "control input to a bypass pane")
	wantNothing(t, raw, 100*time.Millisecond, "a control key to a bypass pane")
	for _, pane := range []string{"pane-2", "pane-3"} {
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": "go on", "mode": "shell", "pane_id": pane})
		if _, err := inbox.NextMsg(3 * time.Second); err != nil {
			t.Fatalf("control submit_input to %s (not bypass) did not reach ws.inbox: %v", pane, err)
		}
	}
}

// C2d LOW-5 (T2 3496): no Unicode format character (category Cf: zero-width
// space and joiner, BOM, soft hyphen, bidi overrides and isolates) in a
// control line; other letters pass.
func TestControlSubmitInputRefusesFormatCharacters(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	serveAgentPanes(t, nc, map[string]string{"pane-1": "claude"})
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port, "rysh-mode.control")
	if err != nil {
		t.Fatalf("dial control: %v (status %d)", err, code)
	}
	for _, cp := range []rune{0x200B, 0x200C, 0x200D, 0x2060, 0xFEFF, 0x00AD, 0x202E, 0x2066, 0x061C, 0xE0041} {
		text := "go" + string(cp) + "on"
		sendWSCommand(t, conn, "submit_input", map[string]any{"text": text, "mode": "shell", "pane_id": "pane-1"})
		wantModeRefused(t, conn, "submit_input")
	}
	wantNothing(t, inbox, 300*time.Millisecond, "a control line with a format character")
	text := "caf" + string(rune(0xE9)) + " " + string(rune(0x65E5)) + string(rune(0x672C))
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": text, "mode": "shell", "pane_id": "pane-1"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("control submit_input with ordinary letters did not reach ws.inbox: %v", err)
	}
}

func TestUnknownOrDoubledModeIsRefusedAtTheUpgrade(t *testing.T) {
	port, _ := newApprovalTestServer(t)
	for _, protos := range [][]string{
		{"rysh-mode.admin"},
		{"rysh-mode."},
		{"rysh-mode.watch", "rysh-mode.control"},
		{"rysh-mode.watch", "rysh-mode.watch"},
	} {
		if _, code, err := dialMode(t, port, protos...); err == nil || code != http.StatusBadRequest {
			t.Fatalf("offer %v: err %v status %d, want the upgrade refused 400", protos, err, code)
		}
	}
}

func TestNoModeKeepsTheOwnerDoorAsBefore(t *testing.T) {
	port, nc := newApprovalTestServer(t)
	inbox, err := nc.SubscribeSync(msg.T("ws", "inbox"))
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	conn, code, err := dialMode(t, port)
	if err != nil {
		t.Fatalf("dial: %v (status %d)", err, code)
	}
	sendWSCommand(t, conn, "submit_input", map[string]any{"text": "hi"})
	if _, err := inbox.NextMsg(3 * time.Second); err != nil {
		t.Fatalf("owner-door submit_input without a mode did not reach ws.inbox: %v", err)
	}
}
