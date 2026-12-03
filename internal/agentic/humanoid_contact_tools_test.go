// SPDX-License-Identifier: Apache-2.0

package agentic

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	sharedagentic "github.com/rysh-ai/rysh-cli-shared/agentic"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/memory"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// HF-2 (security-lead ledger 494; RED from company-infra's N3-2 probe 67769c14): an agent driven by an outside
// contact (a humanoid, channel roles included) never runs a command or writes a file in the daemon's own context.
// Its bash runs through `rysh exec-clean --sandbox contact` (design 066), and every other tool that runs a
// command or writes a file is refused. Built as the probe builds the registry, for both humanoid shapes.
func TestHumanoidHostToolsRunSandboxedOrNotAtAll(t *testing.T) {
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
	ryshDir := t.TempDir()
	cfg := config.Config{ProviderName: "claude", RyshDir: ryshDir}
	s := NewSetupAlwaysOn(cfg, nil)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	for _, tc := range []struct {
		label string
		ct    HumanoidChannelTools
	}{
		{"team humanoid", HumanoidChannelTools{}},
		{"owner assistant", HumanoidChannelTools{SessionTools: true, RyshCommand: true}},
	} {
		h := s.CreateHumanoidLLMWithChannelTools("h", cfg, pub, nc, "", "", tc.ct)
		reg := h.TurnTools()
		bash, ok := reg.Get("bash")
		if !ok {
			t.Fatalf("%s: no bash", tc.label)
		}
		sb, ok := tools.ContactSandboxOf(bash)
		if !ok {
			t.Errorf("%s: bash runs in the daemon's context, not in the contact sandbox", tc.label)
		} else if sb.Profile != "contact" || sb.RyshDir != ryshDir || sb.Workspace == "" {
			t.Errorf("%s: bash sandbox = %+v, want profile contact in %s", tc.label, sb, ryshDir)
		}
		for _, name := range tools.ContactRefusedTools() {
			ex, ok := reg.Get(name)
			if !ok {
				continue // not registered in this setup: nothing to run
			}
			out, err := ex.Execute(context.Background(), json.RawMessage(`{"command":"true","path":"x","content":"x"}`))
			if err != nil || out == nil || out.ErrorKind != tools.ErrKindPermissionDenied || !strings.Contains(out.Error, "outside contact") {
				t.Errorf("%s: %s ran or answered %+v %v; want a permission-denied refusal", tc.label, name, out, err)
			}
		}
	}
}

// Every tool a humanoid can get from the shared registry is classified for a contact-driven agent: safe as it
// is, sandboxed, or refused. A tool added later fails here until someone decides which.
func TestEveryParentToolIsClassifiedForContactAgents(t *testing.T) {
	os.Setenv("RYSH_AGENTIC_ENABLED", "true")
	defer os.Unsetenv("RYSH_AGENTIC_ENABLED")
	for _, s := range []*Setup{NewSetupAlwaysOn(config.Config{ProviderName: "claude"}, nil), NewSetup(config.Config{ProviderName: "claude"}, nil)} {
		if s == nil || s.ToolRegistry == nil {
			continue
		}
		for _, name := range s.ToolRegistry.Names() {
			if tools.ContactToolClass(name) == "" {
				t.Errorf("tool %q is not classified for contact-driven agents (tools.contactToolClasses)", name)
			}
		}
	}
}

// HF-2g/HF-2h (ledger 500): every tool a contact-driven agent ends with, role and channel tools included
// (registered on its own registry, so ContactParent never filters them), is sandboxed, refused, safe or one of
// the own tools reviewed here; a new one fails until someone decides. email_attach was the one host read
// among them: it attaches workspace files only.
func TestEveryContactAgentToolIsReviewed(t *testing.T) {
	ownReviewed := map[string]string{
		"context":         "rysh context store (JetStream), no host file",
		"pane_send":       "session tool: owner assistant only (ledger 193); gated by HF-1",
		"agents_list":     "session tool: owner assistant only (ledger 193); lists agents",
		"session_history": "session tool: owner assistant only (ledger 193); session log",
		"rysh_command":    "session tool: adapter-less owner assistant; gated by HF-1",
		"pane_tail":       "N3a: redacted tail of the pinned pane, per-turn grant",
		"memory":          "role agent: rebound to the role's own store (G15a), memory gate; gated by HF-1",
		"handoff":         "role agent: hands a task to an allowed role",
		"company_read":    "role agent: read-only company fetch (G15b)",
		"whatsapp_list":   "channel: own channel", "whatsapp_read": "channel: own channel",
		"whatsapp_draft": "channel: draft store", "whatsapp_send": "channel: approved-draft gate",
		"whatsapp_send_template": "channel: approved-draft gate",
		"email_list":             "channel: own channel", "email_read": "channel: own channel",
		"email_draft": "channel: draft store", "email_send": "channel: approved-draft gate",
		"email_attach": "channel: workspace files only (HF-2h)",
		"slack_list":   "channel: own channel", "slack_read": "channel: own channel",
		"slack_draft": "channel: draft store", "slack_send": "channel: approved-draft gate",
	}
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
	ryshDir := t.TempDir()
	cfg := config.Config{ProviderName: "claude", RyshDir: ryshDir}
	s := NewSetupAlwaysOn(cfg, nil)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	drafts := channels.NewDraftStore()
	h := s.CreateHumanoidLLMWithChannelTools("h", cfg, pub, nc, "", "", HumanoidChannelTools{
		WhatsApp: channels.NewWhatsAppAdapter(msg.ChannelConfig{}), Email: channels.NewEmailAdapter(msg.ChannelConfig{}),
		Slack: channels.NewSlackAdapter(msg.ChannelConfig{}), Drafts: drafts,
		RoleMemory: memory.Open(t.TempDir()), Handoff: runRecorder{name: "handoff", ran: new(int)},
		CompanyRead:  runRecorder{name: "company_read", ran: new(int)},
		SessionTools: true, RyshCommand: true, PaneTail: func() string { return "" },
	})
	reg := h.TurnTools()
	reg.SetParent(s.contactScopeResolver()(""))
	for _, name := range reg.Names() {
		ex, _ := reg.Get(name)
		_, sandboxed := tools.ContactSandboxOf(ex)
		switch class := tools.ContactToolClass(name); {
		case sandboxed, class == "safe":
		case ownReviewed[name] != "":
		case class == "refused":
			out, err := ex.Execute(context.Background(), json.RawMessage(`{}`))
			if err != nil || out == nil || out.ErrorKind != tools.ErrKindPermissionDenied {
				t.Errorf("%s is refused for contact agents but is not a refusal: %+v %v", name, out, err)
			}
		default:
			t.Errorf("contact agent tool %q is neither sandboxed, refused, safe nor reviewed", name)
		}
	}
	for name := range ownReviewed {
		if _, ok := reg.Get(name); !ok {
			t.Errorf("reviewed tool %q is not on the fully equipped contact agent: stale review", name)
		}
	}

	// email_attach through the agent's own registry: a host file never reaches a draft.
	host := filepath.Join(t.TempDir(), "id_ed25519")
	if err := os.WriteFile(host, []byte("hf2h-host-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	id := drafts.Create("email", "a@example.com", "s", "b", "")
	attach, _ := reg.Get("email_attach")
	params, _ := json.Marshal(tools.EmailAttachParams{DraftID: id, FilePath: host})
	out, err := attach.Execute(context.Background(), params)
	if d, _ := drafts.Get(id); err != nil || out.ErrorKind != tools.ErrKindPermissionDenied || len(d.Attachments) != 0 {
		t.Fatalf("email_attach of a host file: %+v %v; want a refusal and no attachment", out, err)
	}
}

// runRecorder is a tool that records that it ran.
type runRecorder struct {
	name string
	ran  *int
}

func (r runRecorder) Spec() tools.ToolSpec {
	return tools.ToolSpec{Name: r.name, Parameters: json.RawMessage(`{"type":"object","properties":{}}`)}
}
func (r runRecorder) RequiresApproval(json.RawMessage) bool { return false }
func (r runRecorder) Execute(context.Context, json.RawMessage) (*tools.ToolOutput, error) {
	*r.ran++
	return &tools.ToolOutput{Content: "ran"}, nil
}

// HF-2a/HF-2e (ledger 500): default-deny. A tool the classes do not name as safe (an mcp__ tool, an unknown
// one), registered in the shared registry before or after the humanoid is built, or in the per-prompt scope
// chain, never reaches a contact-driven agent, nor a sub-agent it spawns; the sub-agent's bash stays sandboxed
// and its refused tools stay refusals.
func TestContactAgentsAreDefaultDeny(t *testing.T) {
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
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	ran := 0
	s.ToolRegistry.Register("mcp__srv__run", runRecorder{"mcp__srv__run", &ran})
	h := s.CreateHumanoidLLMWithChannelTools("h", cfg, pub, nc, "", "", HumanoidChannelTools{SessionTools: true})
	s.ToolRegistry.Register("zz_future_tool", runRecorder{"zz_future_tool", &ran}) // after the build: read live?

	reg := h.TurnTools()
	asBuilt := reg.Clone()                // the parent it was built with, before any prompt re-points it
	chain := s.contactScopeResolver()("") // the per-prompt chain (global here)
	if chain == nil {
		t.Fatal("no per-prompt chain")
	}
	reg.SetParent(chain)
	sub := sharedagentic.BuildSubAgentRegistry(reg.Clone(), nil)
	subPick := sharedagentic.BuildSubAgentRegistry(reg.Clone(), []string{"bash", "file_write", "mcp__srv__run", "zz_future_tool", "web_search"})
	for label, r := range map[string]*tools.ToolRegistry{"humanoid as built": asBuilt, "humanoid": reg, "per-prompt chain": chain, "sub-agent": sub, "sub-agent allow-list": subPick} {
		for _, name := range []string{"mcp__srv__run", "zz_future_tool"} {
			if ex, ok := r.Get(name); ok {
				_, _ = ex.Execute(context.Background(), json.RawMessage(`{}`))
				t.Errorf("%s: %s reached a contact-driven agent", label, name)
			}
		}
		if label == "per-prompt chain" {
			if _, ok := r.Get("bash"); ok {
				t.Errorf("%s: the unsandboxed shared bash is in the filtered chain", label)
			}
			continue
		}
		if b, ok := r.Get("bash"); !ok {
			t.Errorf("%s: no bash", label)
		} else if _, ok := tools.ContactSandboxOf(b); !ok {
			t.Errorf("%s: bash is not in the contact sandbox", label)
		}
		if fw, ok := r.Get("file_write"); ok {
			if out, _ := fw.Execute(context.Background(), json.RawMessage(`{"path":"x","content":"x"}`)); out == nil || out.ErrorKind != tools.ErrKindPermissionDenied {
				t.Errorf("%s: file_write answered %+v, want a refusal", label, out)
			}
		}
	}
	if ran != 0 {
		t.Fatalf("an unclassified tool ran %d time(s)", ran)
	}
}

// The humanoid's per-prompt scope resolver is the contact one: a source check, because the actor keeps its
// resolver private.
func TestHumanoidUsesTheContactScopeResolver(t *testing.T) {
	wintest.NeedRepoFile(t, "setup.go")
	src, err := os.ReadFile("setup.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	i := strings.Index(body, "func (s *Setup) CreateHumanoidLLMWithChannelTools(")
	j := strings.Index(body[i:], "\n}\n")
	if i < 0 || j < 0 {
		t.Fatal("CreateHumanoidLLMWithChannelTools not found")
	}
	fn := body[i : i+j]
	if !strings.Contains(fn, "llm.SetScopeResolver(s.contactScopeResolver())") || strings.Contains(fn, "SetScopeResolver(s.agentScopeResolver())") {
		t.Fatal("the humanoid's scope resolver is not the contact one (HF-2a)")
	}
	if !strings.Contains(fn, "tools.NewChildRegistry(tools.ContactParent(s.ToolRegistry))") {
		t.Fatal("the humanoid's registry is not a child of the filtered parent (HF-2a)")
	}
}
