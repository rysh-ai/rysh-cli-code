// SPDX-License-Identifier: Apache-2.0

package hooks

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/bustoken"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// SH-1 C2e (UK-4; T2 3496/3507): a bridged claude tells its pane when it shows
// the owner a prompt, so the share relay (which steers a pane only while its
// attention is none) never hands a guest a pane whose prompt the screen match
// missed. The message carries the pane id, raised and the send time only
// (HC-4, HC-5), never the notification's text.

// nonPromptNotifications are the claude Notification types that are not a
// prompt waiting on the owner; every other type raises, an unknown one too
// (LOW-9: a new prompt kind fails closed).
var nonPromptNotifications = map[string]bool{"idle_prompt": true, "auth_success": true}

// hookAttentionOf says whether a claude hook call changes the pane's
// hook-reported prompt, and to what. Only a turn boundary clears it (Stop,
// UserPromptSubmit): PostToolUse and SubagentStop fire for parallel and
// subagent calls while the main prompt still waits (HC-1, HC-1b).
func hookAttentionOf(in claudeInput) (send, raised bool) {
	switch in.HookEventName {
	case "Notification":
		return !nonPromptNotifications[in.NotificationType], true
	case "Stop", "UserPromptSubmit":
		return true, false
	}
	return false, false
}

// plainPaneID reports whether id can stand as one subject token (LOW-8): no
// dot, wildcard, space or control character.
func plainPaneID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if r == '.' || r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// hookAttentionTimeout bounds the dial and the flush: a hook never waits long
// on a bus that is not there.
const hookAttentionTimeout = time.Second

// sendHookAttention publishes pane's hook attention on the session's bus,
// found by its session record under ryshDir. Any failure is one stderr line
// that names neither the bus nor its token (HC-3); it never changes the hook's
// exit code.
func sendHookAttention(ryshDir, sessionName, pane string, raised bool, stderr io.Writer) {
	if why := publishHookAttention(ryshDir, sessionName, pane, raised); why != "" {
		fmt.Fprintf(stderr, "rysh hook: attention not sent: %s\n", why)
	}
}

func publishHookAttention(ryshDir, sessionName, pane string, raised bool) string {
	store, err := session.NewStore(config.Config{SessionDir: filepath.Join(ryshDir, "sessions")})
	if err != nil {
		return "no session registry"
	}
	rec, err := store.Get(sessionName)
	if err != nil {
		return "no record for this session"
	}
	if rec.NATSPort <= 0 {
		return "the session record names no bus"
	}
	nc, err := bustoken.Dial(rec.NATSPort, nats.Timeout(hookAttentionTimeout), nats.MaxReconnects(0), nats.Name("rysh hook emit"))
	if err != nil {
		if bustoken.IsAuthError(err) {
			return "the session bus refused this process"
		}
		return "the session bus did not answer"
	}
	defer nc.Close()
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	m := &msg.MsgPaneHookAttention{PaneID: pane, Raised: raised, At: time.Now().UnixMilli()}
	if err := pub.Send(hookAttentionSubject(rec.Name, pane), m); err != nil {
		return "the message could not be published"
	}
	if err := nc.FlushTimeout(hookAttentionTimeout); err != nil {
		return "the session bus did not confirm the message"
	}
	return ""
}

// hookAttentionSubject is the subject pane listens on in the session named
// name: the daemon prefixes every subject with its session name ("default"
// when it has none). It is built here, not by msg.T, because this process
// never set that prefix and msg.T would use the "rysh" default.
func hookAttentionSubject(name, pane string) string {
	if name == "" {
		name = "default"
	}
	return name + ".pane." + pane + ".hookattention"
}

// hookAttentionPane is the pane a hook call may report attention for: the
// line's --pane-id, else $RYSH_PANE, never claude's session id (LOW-8), and
// only as a plain subject token. "" means none.
func hookAttentionPane(flag, env string) string {
	pane := strings.TrimSpace(flag)
	if pane == "" {
		pane = strings.TrimSpace(env)
	}
	if !plainPaneID(pane) {
		return ""
	}
	return pane
}
