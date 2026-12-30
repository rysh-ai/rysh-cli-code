// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// A4-3b: `rysh prompt` reported done for a prompt no agent turn ever answered
// (qa run 28: 200 {"status":"done"} within a second, no answer file). These
// tests drive awaitPromptTurn against a fake pane on a real NATS port.

const (
	turnPane  = "11111111-1111-4111-8111-111111111111"
	turnOther = "22222222-2222-4222-8222-222222222222"
)

// turnBus is the fake daemon side of one session.
type turnBus struct {
	t      *testing.T
	nc     *nats.Conn
	codecs *msg.CodecRegistry
	store  *session.Store
	sess   string

	mu      sync.Mutex
	prompts []*msg.MsgPaneExecPrompt
}

// newTurnBus serves turnPane: its snapshot names program, and every prompt it
// gets is handed to onPrompt.
func newTurnBus(t *testing.T, program string, onPrompt func(b *turnBus, m *msg.MsgPaneExecPrompt)) *turnBus {
	t.Helper()
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats not ready")
	}
	t.Cleanup(ns.Shutdown)

	b := &turnBus{t: t, codecs: msg.DefaultCodecRegistry(), sess: "a43b-turn"}
	b.store, err = session.NewStore(config.Config{SessionDir: t.TempDir(), SessionName: b.sess})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Upsert(session.Record{Name: b.sess, State: "detached", NATSPort: ns.Addr().(*net.TCPAddr).Port, PID: os.Getpid()}); err != nil {
		t.Fatal(err)
	}
	b.nc, err = nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.nc.Close)

	b.serve("pane."+turnPane+".snapshot", func(_ interface{}, re *msg.RequestEnvelope) {
		_ = re.Reply(&msg.MsgPaneSnapshotReply{Snapshot: domain.PaneSnapshot{ID: turnPane, Program: program}})
	})
	b.serve("pane."+turnPane+".inbox", func(d interface{}, _ *msg.RequestEnvelope) {
		m, ok := d.(*msg.MsgPaneExecPrompt)
		if !ok {
			return
		}
		b.mu.Lock()
		b.prompts = append(b.prompts, m)
		b.mu.Unlock()
		if onPrompt != nil {
			onPrompt(b, m)
		}
	})
	if err := b.nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *turnBus) serve(subject string, fn func(interface{}, *msg.RequestEnvelope)) {
	b.t.Helper()
	if _, err := b.nc.Subscribe(b.sess+"."+subject, func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return
		}
		d, err := b.codecs.Decode(env.TypeTag, env.Payload)
		if err != nil {
			return
		}
		fn(d, &msg.RequestEnvelope{ReplyTo: env.ReplyTo, NC: b.nc, Codecs: b.codecs})
	}); err != nil {
		b.t.Fatal(err)
	}
}

func (b *turnBus) send(subject string, m interface{}) {
	if err := msg.NewNATSPublisher(b.nc, b.codecs).Send(b.sess+"."+subject, m); err != nil {
		b.t.Errorf("send %T: %v", m, err)
	}
	_ = b.nc.Flush()
}

func (b *turnBus) status(pane, orch, reqID, phase string) {
	b.send("pane."+pane+".llm_prompt_execution.status", &msg.MsgAgenticStatus{OrchestratorID: orch, RequestID: reqID, Phase: phase})
}

func (b *turnBus) text(pane, orch, s string) {
	b.send("pane."+pane+".llm_prompt_execution.output", &msg.MsgAgenticOutput{OrchestratorID: orch, Type: "text", Content: s})
	time.Sleep(50 * time.Millisecond) // output and status are separate subscriptions
}

func (b *turnBus) sent() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.prompts)
}

func (b *turnBus) await(pane string, timeout time.Duration) (runOutcome, string) {
	return awaitPromptTurn(b.store, b.sess, pane, "write the file", timeout, true, pane != "")
}

func wantNoTurn(t *testing.T, o runOutcome) {
	t.Helper()
	if o.Status != "no_turn" || o.ExitCode != runExitError || o.Detail == "" {
		t.Fatalf("outcome = %+v, want status no_turn, exit %d and a reason", o, runExitError)
	}
}

func TestPromptIsNotDoneWhenThePaneOnlyEchoes(t *testing.T) {
	b := newTurnBus(t, "", func(b *turnBus, m *msg.MsgPaneExecPrompt) {
		b.text(turnPane, "", m.Prompt)
		b.status(turnPane, "earlier-run", "", "done") // no run of ours ever started
	})
	o, out := b.await(turnPane, time.Second)
	wantNoTurn(t, o)
	if out != "" {
		t.Fatalf("output = %q, want none: no turn ran", out)
	}
}

func TestPromptIgnoresAnotherPanesTurn(t *testing.T) {
	b := newTurnBus(t, "", func(b *turnBus, m *msg.MsgPaneExecPrompt) {
		b.status(turnOther, "other-run", "", "planning")
		b.status(turnOther, "other-run", "", "done")
	})
	o, _ := b.await(turnPane, time.Second)
	wantNoTurn(t, o)
}

func TestPromptWaitsForItsOwnRun(t *testing.T) {
	b := newTurnBus(t, "", func(b *turnBus, m *msg.MsgPaneExecPrompt) {
		b.status(turnPane, "someone-else", "courier-1", "planning")
		b.status(turnPane, "someone-else", "", "done")
		b.status(turnPane, "mine", m.RequestID, "planning")
		b.status(turnPane, "mine", "", "error")
	})
	if o, _ := b.await(turnPane, 5*time.Second); o.Status != "error" || o.ExitCode != runExitError {
		t.Fatalf("outcome = %+v, want our own run's error", o)
	}
}

func TestPromptRefusesAPaneRunningAnAgent(t *testing.T) {
	for _, program := range []string{"claude", "unverified:claude", "codex"} {
		t.Run(program, func(t *testing.T) {
			b := newTurnBus(t, program, func(b *turnBus, m *msg.MsgPaneExecPrompt) {
				b.status(turnPane, "ryshs-own-model", m.RequestID, "planning")
				b.status(turnPane, "ryshs-own-model", "", "done")
			})
			o, _ := b.await(turnPane, 2*time.Second)
			wantNoTurn(t, o)
			if !strings.Contains(o.Detail, "nothing was sent") {
				t.Errorf("detail = %q, want it to say nothing was sent", o.Detail)
			}
			if n := b.sent(); n != 0 {
				t.Errorf("%d prompt(s) reached the pane, want 0", n)
			}
		})
	}
}

// Controls: a turn that did run is still done.

func TestPromptReportsItsOwnTurn(t *testing.T) {
	// "" is the shell prompt; a program that is not an agent does not block
	// rysh's own agent in that pane.
	for _, program := range []string{"", "node"} {
		b := newTurnBus(t, program, func(b *turnBus, m *msg.MsgPaneExecPrompt) {
			b.status(turnPane, "mine", m.RequestID, "planning")
			b.text(turnPane, "mine", "all written")
			b.status(turnPane, "mine", "", "done")
		})
		o, out := b.await(turnPane, 5*time.Second)
		if o.Status != "done" || o.ExitCode != runExitDone || out != "all written" {
			t.Fatalf("program %q: outcome = %+v output = %q", program, o, out)
		}
	}
}

// The orchestrator runs beside the actor that publishes "planning", so a very
// short turn can end first.
func TestPromptTurnThatEndsBeforeItsPlanningStatus(t *testing.T) {
	b := newTurnBus(t, "", func(b *turnBus, m *msg.MsgPaneExecPrompt) {
		b.text(turnPane, "mine", "quick")
		b.status(turnPane, "mine", "", "done")
		b.status(turnPane, "mine", m.RequestID, "planning")
	})
	o, out := b.await(turnPane, 5*time.Second)
	if o.Status != "done" || out != "quick" {
		t.Fatalf("outcome = %+v output = %q", o, out)
	}
}

// Without --pane-id the workspace picks the pane and no request id travels:
// the first unnamed run that starts after the submit is taken.
func TestPromptWithoutAPaneNeedsATurnStart(t *testing.T) {
	for _, starts := range []bool{true, false} {
		b := newTurnBus(t, "", nil)
		b.serve("ws.inbox", func(d interface{}, _ *msg.RequestEnvelope) {
			if _, ok := d.(*msg.MsgSubmitInput); !ok {
				return
			}
			if starts {
				b.status(turnPane, "mine", "", "planning")
			}
			b.status(turnPane, "mine", "", "done")
		})
		_ = b.nc.Flush()
		o, _ := b.await("", time.Second)
		if !starts {
			wantNoTurn(t, o)
		} else if o.Status != "done" {
			t.Fatalf("outcome = %+v, want done", o)
		}
	}
}

// A turn that started and did not end is still a timeout, not no_turn.
func TestPromptStartedTurnTimesOut(t *testing.T) {
	b := newTurnBus(t, "", func(b *turnBus, m *msg.MsgPaneExecPrompt) {
		b.status(turnPane, "mine", m.RequestID, "planning")
	})
	if o, _ := b.await(turnPane, time.Second); o.Status != "timeout" || o.ExitCode != runExitTimeout {
		t.Fatalf("outcome = %+v, want timeout", o)
	}
}

// The --json line says whether the text went out: false is safe to send again,
// true is not (A4-3d r2, agreed with the server).
func TestPromptJSONSaysWhetherTheTextWasSent(t *testing.T) {
	sent := func(o runOutcome) string {
		var line struct {
			Sent *bool `json:"sent"`
		}
		if err := json.Unmarshal([]byte(promptResultJSON(o, "s", "")), &line); err != nil {
			t.Fatal(err)
		}
		if line.Sent == nil {
			return "absent"
		}
		return strconv.FormatBool(*line.Sent)
	}
	o, _ := newTurnBus(t, "claude", nil).await(turnPane, time.Second)
	if got := sent(o); got != "false" {
		t.Errorf("refused pane: sent = %s, want false", got)
	}
	o, _ = newTurnBus(t, "", nil).await(turnPane, 300*time.Millisecond)
	if got := sent(o); got != "true" {
		t.Errorf("no turn started: sent = %s, want true", got)
	}
	if got := sent(runOutcome{Status: "done"}); got != "absent" {
		t.Errorf("done: sent = %s, want absent", got)
	}
}
