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
	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

func TestHumanoidRoleToolsRegistered(t *testing.T) {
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
	cfg := config.Config{ProviderName: "claude", RyshDir: t.TempDir()}
	s := NewSetupAlwaysOn(cfg, nil)
	s.SetMemoryRules(policy.MemoryRules{Enabled: true})
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())

	plain := s.CreateHumanoidLLMWithChannelTools("plain", cfg, pub, nc, "", "", HumanoidChannelTools{})
	if _, ok := plain.TurnTools().Get("handoff"); ok {
		t.Error("a humanoid without a role offers handoff")
	}
	if _, ok := plain.TurnTools().Get("company_read"); ok {
		t.Error("a humanoid without a role offers company_read")
	}

	st, err := memory.OpenRole(cfg.RyshDir, "ops")
	if err != nil {
		t.Fatal(err)
	}
	ct := HumanoidChannelTools{RoleMemory: st, Handoff: tools.NewHandoffTool([]string{"marketing"}, func(string, string) error { return nil }),
		CompanyRead: tools.NewCompanyReadTool(func(context.Context) (msg.CompanySnapshot, error) { return msg.CompanySnapshot{}, nil })}
	ops := s.CreateHumanoidLLMWithChannelTools("ops", cfg, pub, nc, "You run ops.", "", ct)
	if _, ok := ops.TurnTools().Get("handoff"); !ok {
		t.Error("a role humanoid lacks handoff")
	}
	if _, ok := ops.TurnTools().Get("company_read"); !ok {
		t.Error("a role humanoid on a company workspace lacks company_read (G15b)")
	}
	memTool, ok := ops.TurnTools().Get("memory")
	if !ok {
		t.Fatal("a role humanoid lacks memory")
	}
	raw, _ := json.Marshal(map[string]string{"action": "add", "kind": "fact", "text": "Payroll runs on the 25th."})
	out, err := memTool.Execute(context.Background(), raw)
	if err != nil || out.Error != "" {
		t.Fatalf("memory add: %v %+v", err, out)
	}
	if got, _ := st.List(nil); len(got) != 1 {
		t.Errorf("the role's memory tool did not write to the role store (%d entries)", len(got))
	}
	if got, _ := memory.Open(cfg.RyshDir).List(nil); len(got) != 0 {
		t.Errorf("the role's memory tool wrote to the workspace store (%d entries)", len(got))
	}
}
