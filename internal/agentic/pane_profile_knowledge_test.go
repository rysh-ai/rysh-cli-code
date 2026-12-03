// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"os"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/rysh-ai/rysh-cli-shared/knowledge"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// The heymates knowledge tools are OPT-IN like the family tools: a pane
// without a profile keeps exactly its tool set (none of them), and a hosted
// cook avatar's profile offers exactly the family tools plus the cook tools.
func TestPaneProfile_KnowledgeToolsAreOptIn(t *testing.T) {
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

	cfg := config.Config{ProviderName: "claude"}
	s := NewSetupAlwaysOn(cfg, nil)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	llm := s.CreateLLMPromptExecutionActor(ScopeIDs{PaneID: "pane-basil"}, cfg, pub, nc, nil, nil)

	def := llm.TurnTools()
	for _, n := range knowledge.AllToolNames() {
		if _, ok := def.Get(n); ok {
			t.Errorf("a pane WITHOUT a profile offers %s", n)
		}
	}
	allow := append([]string{"family_ask", "family_reply", "family_status"}, knowledge.ToolNames("cook")...)
	llm.SetAgentProfile(&msg.MsgSetPaneAgentProfile{SystemPrompt: "You are Basil.", AllowTools: allow})
	// Names() is sorted; the allow list is in profile order
	want := append([]string(nil), allow...)
	sort.Strings(want)
	if got := llm.TurnTools().Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("cook profile turn tools = %v, want %v", got, want)
	}
	for _, denied := range []string{"bash", "file_write", "file_read", "pet_care", "suggest_titles"} {
		if _, ok := llm.TurnTools().Get(denied); ok {
			t.Errorf("cook profile can reach %s", denied)
		}
	}
	for _, n := range knowledge.ToolNames("cook") {
		e, _ := llm.TurnTools().Get(n)
		if e == nil || e.RequiresApproval(nil) {
			t.Errorf("%s: missing or needs approval", n)
		}
	}
}
