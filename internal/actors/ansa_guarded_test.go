// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// A4-3e: `rysh steer` typed into an agent's pane and pressed Enter with no look
// at what the pane showed. Enter on a permission prompt approves the tool, and
// the submit check pressed it up to eight more times.

const heldPane = "33333333-3333-4333-8333-333333333333"

func promptScreen() []string {
	return []string{
		"  Bash command: rm -rf build",
		" Do you want to proceed?",
		" ❯ 1. Yes",
		"   2. No, and tell Claude what to do differently (esc)",
	}
}

func idleScreen() []string { return paneWithOrderInComposer("") }

// heldBus is a claude pane on a real bus. show decides what it displays, given
// the keys typed so far.
type heldBus struct {
	t       *testing.T
	pub     *msg.NATSPublisher
	program string
	meta    map[string]string
	show    func(keys []string) []string

	mu    sync.Mutex
	typed []string
}

func newHeldBus(t *testing.T, show func(keys []string) []string) *heldBus {
	t.Helper()
	nc := newABLATestNATS(t)
	codecs := msg.DefaultCodecRegistry()
	b := &heldBus{t: t, pub: msg.NewNATSPublisher(nc, codecs), program: "claude", show: show}
	serve := func(subject string, fn func(interface{}, *msg.RequestEnvelope)) {
		if _, err := nc.Subscribe(subject, func(m *nats.Msg) {
			var env msg.NATSEnvelope
			if json.Unmarshal(m.Data, &env) != nil {
				return
			}
			if d, err := codecs.Decode(env.TypeTag, env.Payload); err == nil {
				fn(d, &msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: nc, Codecs: codecs})
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	serve(msg.T("pane", heldPane, "rawinput"), func(d interface{}, _ *msg.RequestEnvelope) {
		if k, ok := d.(*msg.MsgRawKeyInput); ok {
			b.mu.Lock()
			b.typed = append(b.typed, string(k.Data))
			b.mu.Unlock()
		}
	})
	serve(msg.T("pane", heldPane, "snapshot"), func(d interface{}, re *msg.RequestEnvelope) {
		if _, vt := d.(*msg.MsgGetPaneVT); vt {
			if rows := b.show(b.keys()); rows != nil {
				_ = re.Reply(&msg.MsgPaneVTReply{PaneID: heldPane, Interactive: true, Screen: rows})
			}
			return
		}
		_ = re.Reply(&msg.MsgPaneSnapshotReply{Snapshot: domain.PaneSnapshot{ID: heldPane, Program: b.program, Meta: b.meta}})
	})
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	prev := ansaSubmitRecheck
	ansaSubmitRecheck = 20 * time.Millisecond
	t.Cleanup(func() { ansaSubmitRecheck = prev })
	return b
}

func (b *heldBus) keys() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.typed...)
}

// heldPanes lists the one pane; the delivery is the real transport's.
type heldPanes struct{ *natsAnsaTransport }

func (heldPanes) Panes() ([]ansaPane, error) { return []ansaPane{{ID: heldPane, Title: "agent"}}, nil }

func (b *heldBus) steer(text string) *msg.MsgAnsaRouteResult {
	r := &ansaRouter{tr: heldPanes{&natsAnsaTransport{pub: b.pub}}, guarded: true}
	res := r.Route(msg.NewAnsaRoute("", heldPane, msg.AnsaModeShell, text))
	time.Sleep(50 * time.Millisecond) // key writes are fire-and-forget
	return res
}

func keyCount(keys []string, k string) int {
	n := 0
	for _, s := range keys {
		if s == k {
			n++
		}
	}
	return n
}

func TestGuardedSendTypesNothingIntoAnOpenPrompt(t *testing.T) {
	b := newHeldBus(t, func([]string) []string { return promptScreen() })
	res := b.steer("use the v2 API")
	if res.OK || len(b.keys()) != 0 {
		t.Fatalf("ok=%v keys=%q, want a refusal and no key", res.OK, b.keys())
	}
	if !strings.Contains(res.Error, "nothing was typed") {
		t.Errorf("error = %q", res.Error)
	}
}

// The prompt may be known only from claude's own hook, not from the screen.
func TestGuardedSendHonoursThePanesNeedsYouState(t *testing.T) {
	b := newHeldBus(t, func([]string) []string { return idleScreen() })
	b.meta = map[string]string{domain.PaneMetaAttention: domain.AttentionNeedsYou, domain.PaneMetaAttentionReason: domain.AttentionReasonPrompt}
	if res := b.steer("use the v2 API"); res.OK || len(b.keys()) != 0 {
		t.Fatalf("ok=%v keys=%q, want a refusal and no key", res.OK, b.keys())
	}
}

// TY-1: a menu may take one plain key as its answer, so the look is repeated
// after the line is cleared.
func TestGuardedSendLooksAgainBeforeTheText(t *testing.T) {
	b := newHeldBus(t, func(keys []string) []string {
		if len(keys) > 0 {
			return promptScreen()
		}
		return idleScreen()
	})
	res := b.steer("1 more thing")
	if res.OK || keyCount(b.keys(), "1 more thing") != 0 || keyCount(b.keys(), "\r") != 0 {
		t.Fatalf("ok=%v keys=%q, want neither text nor Enter", res.OK, b.keys())
	}
}

func TestGuardedSendDoesNotPressEnterOnAPromptThatOpened(t *testing.T) {
	const text = "use the v2 API"
	b := newHeldBus(t, func(keys []string) []string {
		if keyCount(keys, text) > 0 {
			return promptScreen()
		}
		return idleScreen()
	})
	res := b.steer(text)
	if res.OK || keyCount(b.keys(), "\r") != 0 {
		t.Fatalf("ok=%v keys=%q, want no Enter", res.OK, b.keys())
	}
	if !strings.Contains(res.Error, "Enter was not pressed") {
		t.Errorf("error = %q", res.Error)
	}
}

// TY-2: the submit check presses Enter again while the text still shows.
func TestGuardedSendDoesNotRepeatEnterOnAPromptThatOpened(t *testing.T) {
	const text = "use the v2 API"
	b := newHeldBus(t, func(keys []string) []string {
		if keyCount(keys, "\r") > 0 { // the text still shows under the prompt
			return append(paneWithOrderInComposer(text), promptScreen()...)
		}
		return idleScreen()
	})
	res := b.steer(text)
	if n := keyCount(b.keys(), "\r"); n != 1 {
		t.Fatalf("Enter pressed %d times, want 1 (keys %q)", n, b.keys())
	}
	if !res.OK {
		t.Errorf("the text was submitted once, got %q", res.Error)
	}
}

// TY-3: a state that cannot be read is not a ready one.
func TestGuardedSendRefusesAnUnreadableScreen(t *testing.T) {
	b := newHeldBus(t, func([]string) []string { return []string{"", "  "} })
	if res := b.steer("use the v2 API"); res.OK || len(b.keys()) != 0 {
		t.Fatalf("ok=%v keys=%q, want a refusal and no key", res.OK, b.keys())
	}
}

// The agent left between steer's look and the delivery: the text must not run
// as a shell command.
func TestGuardedSendNeverRunsTheTextInAShell(t *testing.T) {
	fake := &fakeAnsaTransport{panes: []ansaPane{{ID: heldPane}}}
	r := &ansaRouter{tr: fake, guarded: true}
	if res := r.Route(msg.NewAnsaRoute("", heldPane, msg.AnsaModeShell, "rm old files")); res.OK || len(fake.sent()) != 0 {
		t.Fatalf("ok=%v delivered=%v, want a refusal", res.OK, fake.sent())
	}
}

// TY-4.
func TestGuardedSendRefusesTextTheComposerWouldNotTakeAsAMessage(t *testing.T) {
	for name, text := range map[string]string{
		"shell mode": "!ls", "after spaces": " \n /clear", "memory": "# note",
		"backslash": "go on" + string(rune(92)), "file menu": "read @main.go",
		"escape": "a" + string(rune(27)) + "b", "DEL": "a" + string(rune(127)), "C1": "a" + string(rune(0x9b)) + "b",
		"bad UTF-8": "a" + string([]byte{0xff}) + "b",
	} {
		fake := &fakeAnsaTransport{panes: []ansaPane{{ID: heldPane}}, program: "claude"}
		r := &ansaRouter{tr: fake, guarded: true}
		res := r.Route(&msg.MsgAnsaRoute{To: heldPane, Mode: msg.AnsaModeShell, Text: text})
		if res.OK || len(fake.sent()) != 0 {
			t.Errorf("%s: %q was delivered", name, text)
		}
	}
}

func TestGuardedSendTurnsCarriageReturnsIntoLineFeeds(t *testing.T) {
	fake := &fakeAnsaTransport{panes: []ansaPane{{ID: heldPane}}, program: "claude"}
	r := &ansaRouter{tr: fake, guarded: true}
	if res := r.Route(msg.NewAnsaRoute("", heldPane, msg.AnsaModeShell, "one\r\ntwo\rthree")); !res.OK {
		t.Fatal(res.Error)
	}
	if got := fake.sent()[0].Text; got != "one\ntwo\nthree" {
		t.Fatalf("text = %q", got)
	}
}

// Controls: an idle or working agent still gets the text and one Enter, and a
// send without the guard is unchanged (backlog E-177).
func TestGuardedSendReachesAReadyAgent(t *testing.T) {
	b := newHeldBus(t, func([]string) []string { return idleScreen() })
	res := b.steer("use the v2 API")
	if !res.OK || keyCount(b.keys(), "use the v2 API") != 1 || keyCount(b.keys(), "\r") != 1 {
		t.Fatalf("res=%+v keys=%q", res, b.keys())
	}
}

func TestUnguardedSendIsUnchanged(t *testing.T) {
	fake := &fakeAnsaTransport{panes: []ansaPane{{ID: heldPane}}, program: "claude"}
	r := &ansaRouter{tr: fake}
	if res := r.Route(msg.NewAnsaRoute("", heldPane, msg.AnsaModeShell, "/clear")); !res.OK || len(fake.sent()) != 1 {
		t.Fatalf("res=%+v delivered=%v", res, fake.sent())
	}
}

func TestSteerRefusalCarriesItsCode(t *testing.T) {
	if got := ansaSendResponse(msg.AnsaRefusal(msg.AnsaErrHeld, "why")).Code; got != msg.AnsaErrHeld {
		t.Fatalf("code = %q", got)
	}
}

// SL-1, SL-2 (security read of 1500f834): a prompt whose own text holds the
// working marker is still open, and so is a menu that says Enter confirms
// (claude's folder trust).
func TestGuardedSendSeesPromptsTheWatcherMisses(t *testing.T) {
	for name, rows := range map[string][]string{
		"claude, command holds the marker": {
			"  Bash command: echo 'press esc to interrupt'",
			" Do you want to proceed?",
			" ❯ 1. Yes",
			"   2. No, and tell Claude what to do differently (esc)",
		},
		"codex, command holds the marker": {
			"  Would you like to run the following command?",
			"  $ grep -rn 'esc to interrupt' .",
			"› 1. Yes, proceed (y)",
			"  2. No, and tell Codex what to do differently (esc)",
		},
		"folder trust": {
			" Do you trust the files in this folder?",
			" ❯ 1. Yes, I trust this folder",
			"   2. No, exit",
			" Enter to confirm · Esc to cancel",
		},
		"menu, text holds the marker": {
			" Which label? (esc to interrupt)",
			" ❯ 1. Red",
			" Enter to select · Esc to cancel",
		},
	} {
		b := newHeldBus(t, func([]string) []string { return rows })
		if res := b.steer("use the v2 API"); res.OK || len(b.keys()) != 0 {
			t.Errorf("%s: ok=%v keys=%q, want a refusal and no key", name, res.OK, b.keys())
		}
	}
}

// Steering a working agent is what steer is for: its marker alone is no prompt.
func TestGuardedSendStillReachesAWorkingAgent(t *testing.T) {
	b := newHeldBus(t, func([]string) []string {
		return append([]string{"✻ Thinking… (12s · esc to interrupt)"}, idleScreen()...)
	})
	if res := b.steer("use the v2 API"); !res.OK || keyCount(b.keys(), "\r") != 1 {
		t.Fatalf("ok=%v error=%q keys=%q, want the text and one Enter", res.OK, res.Error, b.keys())
	}
}
