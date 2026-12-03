// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// E7-SRCH SR-2b: every humanoid is driven by outside contacts (HF-1/HF-2), so
// the ##search its rysh_command sends carries --contact, whatever pane it names.
func TestHumanoidRyshCommandSearchIsMarkedContact(t *testing.T) {
	os.Setenv("RYSH_AGENTIC_ENABLED", "true")
	defer os.Unsetenv("RYSH_AGENTIC_ENABLED")
	srv, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	if !srv.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats not ready")
	}
	defer srv.Shutdown()
	nc, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	cfg := config.Config{ProviderName: "claude", SessionName: "s1"}
	s := NewSetupAlwaysOn(cfg, nil)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	wsSub, err := nc.SubscribeSync(msg.T("ws", "s1", "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}

	h := s.CreateHumanoidLLMWithChannelTools("tg", cfg, pub, nc, "", "hp", HumanoidChannelTools{SessionTools: true, RyshCommand: true})
	ex, ok := h.TurnTools().Get("rysh_command")
	if !ok {
		t.Fatal("the owner assistant has no rysh_command")
	}
	params, _ := json.Marshal(tools.RyshCommandParams{Command: "##search needle"})
	if _, err := ex.Execute(context.Background(), params); err != nil {
		t.Fatal(err)
	}
	received, err := wsSub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatalf("nothing published: %v", err)
	}
	var env msg.NATSEnvelope
	_ = json.Unmarshal(received.Data, &env)
	var submit msg.MsgSubmitInput
	_ = json.Unmarshal(env.Payload, &submit)
	if submit.Text != "##search --agent hp --contact needle" {
		t.Fatalf("Text = %q, want the humanoid's search marked --contact", submit.Text)
	}
}
