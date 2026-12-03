// SPDX-License-Identifier: Apache-2.0

package actors

// HF-1 (security-lead ledger 494): a humanoid is driven by its channel
// contacts with nobody at the keyboard, and its tools run as the daemon's OS
// user. Every command-running and file-writing tool is gated by default; only
// the skill file's explicit `contacts_run_commands: true` lets contacts run
// them unattended.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentic"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"

	sharedagentic "github.com/rysh-ai/rysh-cli-shared/agentic"
)

type fakeApprover struct {
	autoAll bool
	gated   []string
}

func (f *fakeApprover) SetAutoApproveAll(b bool)     { f.autoAll = b }
func (f *fakeApprover) SetGatedTools(names []string) { f.gated = names }

func TestAHumanoidGatesItsHostToolsByDefault(t *testing.T) {
	no := false
	for _, h := range []*HumanoidActor{
		{name: "support"},
		{name: "assistant", profile: "assistant"},
		{name: "support", autoApprove: &no},
		{name: "sales", role: &msg.HumanoidRole{}},
	} {
		var f fakeApprover
		h.configureToolApproval(&f)
		for _, tool := range []string{"bash", "bash_background", "bash_session", "file_write", "edit", "monitor", "test_run", "pane_send", "rysh_command"} {
			if !slices.Contains(f.gated, tool) {
				t.Errorf("%s (profile %q): %s is not gated; gated = %v", h.name, h.profile, tool, f.gated)
			}
		}
		if f.autoAll != h.autoApproveTools() {
			t.Errorf("%s: auto-approve-all = %v, want the skill file's %v", h.name, f.autoAll, h.autoApproveTools())
		}
	}
}

func TestOnlyContactsRunCommandsUngatesTheHostTools(t *testing.T) {
	yes := true
	var f fakeApprover
	(&HumanoidActor{name: "support", autoApprove: &yes}).configureToolApproval(&f)
	if len(f.gated) == 0 {
		t.Fatal("auto_approve: true alone ungated the host tools; only contacts_run_commands may")
	}
	f = fakeApprover{}
	(&HumanoidActor{name: "support", contactsRunCommands: true}).configureToolApproval(&f)
	if len(f.gated) != 0 {
		t.Fatalf("contacts_run_commands: true still gates %v", f.gated)
	}
}

// Every tool a humanoid's registry holds is either gated or reviewed as not
// reaching the host. A new tool in neither list fails here until someone
// decides which it is.
func TestEveryHumanoidToolIsGatedOrReviewed(t *testing.T) {
	notHost := map[string]bool{
		// Reads inside the workspace or rysh's own state, or a call to a rysh
		// actor; none runs a command or writes a file. Reads of host files and
		// web_fetch to loopback are HF-2's (the design 066 sandbox), not HF-1's.
		"file_read": true, "glob": true, "grep": true, "symbol_search": true,
		"web_fetch": true, "web_search": true, "list_tools": true, "grounding_report": true,
		"context": true, "agents_list": true, "session_history": true,
		"sub_agent": true, // its child orchestrator inherits the gated set
	}
	t.Setenv("RYSH_AGENTIC_ENABLED", "true")
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	cfg := config.Config{ProviderName: "claude"}
	s := agentic.NewSetupAlwaysOn(cfg, nil)
	for _, ct := range []agentic.HumanoidChannelTools{{}, {SessionTools: true, RyshCommand: true}} {
		h := s.CreateHumanoidLLMWithChannelTools("h", cfg, pub, nc, "", "", ct)
		for _, name := range h.TurnTools().Names() {
			if !slices.Contains(contactHostTools, name) && !notHost[name] {
				t.Errorf("humanoid tool %q is neither gated (contactHostTools) nor reviewed as not reaching the host", name)
			}
		}
	}
}

func TestContactsRunCommandsSurvivesTheSkillFileAndTheRegistry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(path, []byte("---\nname: support\ncontacts_run_commands: true\n---\nbody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	def, err := parseHumanoidFile(path, os.ExpandEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !def.ContactsRunCommands {
		t.Fatal("contacts_run_commands: true did not parse")
	}
	e := newHumanoidEntry("support", "", nil, humanoidOpts{contactsRunCommands: true}, nil)
	b, _ := json.Marshal(e.kv())
	var k humanoidKV
	if err := json.Unmarshal(b, &k); err != nil {
		t.Fatal(err)
	}
	h := &HumanoidActor{}
	k.opts().applyTo(h)
	if !h.contactsRunCommands {
		t.Fatal("contacts_run_commands was lost across the registry's KV round trip")
	}
}

// A team humanoid holds a gated call for its pane (its chat members are not
// its owner), and never approves it on its own.
func TestATeamHumanoidHoldsAGatedCall(t *testing.T) {
	t.Chdir(t.TempDir())
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	h := &HumanoidActor{
		name:               "support",
		active:             true,
		pub:                pub,
		nc:                 nc,
		llmPromptExecInbox: msg.T("pane", "support", "llm_prompt_execution", "inbox"),
		conversations:      make(map[string]*ConversationContext),
		contacts:           map[string]msg.ChannelConfig{"slack": {Enabled: true}},
	}
	respSub, err := nc.SubscribeSync(msg.T("pane", "support", "approval", "response"))
	if err != nil {
		t.Fatal(err)
	}
	h.handleApprovalRequest(&msg.MsgApprovalRequest{RequestID: "req-hf1",
		Description: "Execute potentially destructive command: ls [gated by policy rule " + sharedagentic.GatedToolRule + "]"})
	if h.pendingApprovals["req-hf1"] == nil {
		t.Fatal("team humanoid did not hold a gated call")
	}
	if envs := drainSubject(t, respSub, 300*time.Millisecond); len(envs) != 0 {
		t.Fatalf("team humanoid answered a gated call on its own: %+v", envs)
	}
}

// Started builds the executor with CreateHumanoidLLMWithChannelTools; the
// approval rules must reach it through configureToolApproval only. A direct
// SetAutoApproveAll or SetGatedTools anywhere else in the humanoid files
// could set auto-approve without the gated set.
func TestTheHumanoidExecutorGetsItsApprovalRulesInOnePlace(t *testing.T) {
	wintest.NeedSourceTree(t) // parses this package's humanoid*.go source
	files, err := filepath.Glob("humanoid*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	built, configured := 0, 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "CreateHumanoidLLMWithChannelTools":
					built++
				case "configureToolApproval":
					configured++
				case "SetAutoApproveAll", "SetGatedTools":
					if fd.Name.Name != "configureToolApproval" {
						t.Errorf("%s: %s calls %s outside configureToolApproval", fset.Position(call.Pos()), fd.Name.Name, sel.Sel.Name)
					}
				}
				return true
			})
		}
	}
	if built == 0 || configured < built {
		t.Fatalf("%d humanoid executors built, %d given configureToolApproval", built, configured)
	}
}
