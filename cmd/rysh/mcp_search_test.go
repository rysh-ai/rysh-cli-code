// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/mcpserve"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

// The fake's daemon redaction: the real redactor over the fake's known values.
func (f *fakeSession) Redact(_ context.Context, text string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.redacts++
	if f.redactErr != nil {
		return "", f.redactErr
	}
	return tools.RedactSecrets(text, f.known), nil
}

// searchSession answers ##search with canned JSON and names its caller pane.
type searchSession struct {
	*fakeSession
	self  string
	reply *msg.MsgCLIResponse
}

func (s *searchSession) CallerPane() string { return s.self }
func (s *searchSession) RyshCommand(_ context.Context, pane, command string) (*msg.MsgCLIResponse, error) {
	s.commands = append(s.commands, pane+"|"+command)
	if s.reply != nil {
		return s.reply, nil
	}
	b, _ := json.Marshal(chatsearch.Result{Hits: []chatsearch.Hit{{Session: "cur", PaneID: "p-busy", Source: chatsearch.SourcePane, Snippet: "needle here"}}, Scanned: 3})
	return &msg.MsgCLIResponse{OK: true, Output: string(b) + "\n"}, nil
}

func newSearchSession(self string) *searchSession {
	return &searchSession{fakeSession: fixtureSession(), self: self}
}

func TestMCPSearchChatsIsAReadTool(t *testing.T) {
	names := strings.Join(toolNames(mcpserve.New(fixtureSession(), false)), ",")
	if !strings.Contains(names, "search_chats") {
		t.Fatalf("read-only tools/list = %s, want search_chats", names)
	}
}

func TestMCPSearchChatsRunsAnAgentScopedSearchAsItsCaller(t *testing.T) {
	s := newSearchSession("p-quiet")
	out, text, isErr := callTool(t, mcpserve.New(s, false), "search_chats", `{"query":"needle"}`)
	if isErr {
		t.Fatalf("search_chats: %s", text)
	}
	if len(s.commands) != 1 || s.commands[0] != "p-quiet|search --agent p-quiet --json needle" {
		t.Fatalf("commands = %v", s.commands)
	}
	hits, _ := out["hits"].([]any)
	if len(hits) != 1 || !strings.Contains(text, "needle here") {
		t.Fatalf("result = %s", text)
	}
}

func TestMCPSearchChatsPassesTheScopeArgumentsForTheDaemonToCheck(t *testing.T) {
	s := newSearchSession("p-quiet")
	tl := mcpserve.New(s, false)
	if _, text, isErr := callTool(t, tl, "search_chats", `{"query":"deploy failed","pane":"builder","regex":true}`); isErr {
		t.Fatalf("search_chats: %s", text)
	}
	if _, text, isErr := callTool(t, tl, "search_chats", `{"query":"x","all_sessions":true}`); isErr {
		t.Fatalf("search_chats: %s", text)
	}
	if _, text, isErr := callTool(t, tl, "search_chats", `{"query":"x","session":"older"}`); isErr {
		t.Fatalf("search_chats: %s", text)
	}
	want := []string{
		"p-quiet|search --agent p-quiet --json --pane p-busy --regex deploy failed",
		"p-quiet|search --agent p-quiet --json --all-sessions x",
		"p-quiet|search --agent p-quiet --json --session older x",
	}
	if strings.Join(s.commands, "\n") != strings.Join(want, "\n") {
		t.Fatalf("commands =\n%s\nwant\n%s", strings.Join(s.commands, "\n"), strings.Join(want, "\n"))
	}
}

func TestMCPSearchChatsWithNoCallerPaneSaysSo(t *testing.T) {
	s := newSearchSession("")
	if _, text, isErr := callTool(t, mcpserve.New(s, false), "search_chats", `{"query":"needle"}`); isErr {
		t.Fatalf("search_chats: %s", text)
	}
	if len(s.commands) != 1 || s.commands[0] != "|search --agent none --json needle" {
		t.Fatalf("commands = %v (no caller pane must be named none, never the focused pane)", s.commands)
	}
}

func TestMCPSearchChatsRefusesArgumentsThatCouldBecomeFlags(t *testing.T) {
	s := newSearchSession("p-quiet")
	tl := mcpserve.New(s, false)
	for _, args := range []string{
		`{"query":""}`,
		`{"query":"needle --all-sessions"}`,
		`{"query":"--agent=none needle"}`,
		`{"query":"two\nlines"}`,
		`{"query":"##policy reload"}`,
		`{"query":"x","session":"--all-sessions"}`,
		`{"query":"x","session":"a b"}`,
		`{"query":"x","pane":"--agent"}`,
		`{"query":"x","all_sessions":true,"session":"older"}`,
	} {
		if _, text, isErr := callTool(t, tl, "search_chats", args); !isErr {
			t.Errorf("%s accepted: %s", args, text)
		}
	}
	if len(s.commands) != 0 {
		t.Fatalf("a refused search reached the daemon: %v", s.commands)
	}
}

func TestMCPSearchChatsReportsTheDaemonRefusal(t *testing.T) {
	s := newSearchSession("p-quiet")
	s.reply = &msg.MsgCLIResponse{OK: false, Error: "search: search.agent_scope is session: an agent searches this session only"}
	_, text, isErr := callTool(t, mcpserve.New(s, false), "search_chats", `{"query":"x","all_sessions":true}`)
	if !isErr || !strings.Contains(text, "search.agent_scope") {
		t.Fatalf("refusal: isErr=%v text=%q", isErr, text)
	}
}

// SR-2: the hosted agent API is driven from outside the session, so it has
// no search tool at all.
func TestAgentAPIHasNoSearchTool(t *testing.T) {
	if actors.AgentAPIAnswers("search_chats") {
		t.Fatal("the hosted agent API answers search_chats")
	}
	if !actors.AgentAPIAnswers("read_pane") {
		t.Fatal("AgentAPIAnswers does not see the agent API's tools")
	}
}

// SR-4: read_pane goes through the daemon's redaction, and fails closed
// when the daemon cannot redact.
const mcpFakeKnown = "plum-orchard-registered-value"

func TestMCPReadPaneIsRedacted(t *testing.T) {
	f := fixtureSession()
	f.known = []string{mcpFakeKnown}
	f.outputs["p-shell"] = &domain.PaneSnapshot{ID: "p-shell", Output: "deploy ok\nexport TOKEN=" + mcpFakeKnown + "\nbye\n"}
	f.screens["p-busy"].Screen = append(f.screens["p-busy"].Screen, "the value is "+mcpFakeKnown)
	tl := mcpserve.New(f, false)
	for _, pane := range []string{"p-shell", "builder"} {
		_, text, isErr := callTool(t, tl, "read_pane", `{"pane":"`+pane+`"}`)
		if isErr {
			t.Fatalf("read_pane %s: %s", pane, text)
		}
		if strings.Contains(text, mcpFakeKnown) || strings.Contains(text, "orchard") {
			t.Fatalf("read_pane %s leaks a registered value: %s", pane, text)
		}
	}
	if f.redacts != 2 {
		t.Fatalf("redactions = %d, want one per read", f.redacts)
	}
	f.redactErr = errors.New("daemon gone")
	if _, text, isErr := callTool(t, tl, "read_pane", `{"pane":"p-shell"}`); !isErr || strings.Contains(text, "deploy ok") {
		t.Fatalf("read_pane without redaction: isErr=%v %s", isErr, text)
	}
}

// read_transcript is read_pane's sibling and goes through the same redaction
// (one call per read), failing closed the same way.
func TestMCPReadTranscriptIsRedacted(t *testing.T) {
	f := fixtureSession()
	f.known = []string{mcpFakeKnown}
	sid := "0b6b5c1e-2f3a-4d5e-8f90-123456789abc"
	f.transcripts = map[string][]timeline.Event{sid: {
		{ID: "1", Kind: timeline.KindReply, Agent: timeline.AgentMain, Summary: "deploy ok"},
		{ID: "2", Kind: timeline.KindReply, Agent: timeline.AgentMain, Summary: "export TOKEN=" + mcpFakeKnown + "\nsecond line"},
		{ID: "3", Kind: timeline.KindReply, Agent: timeline.AgentMain, Summary: "bye"},
	}}
	tl := mcpserve.New(f, false)
	out, text, isErr := callTool(t, tl, "read_transcript", `{"pane":"builder"}`)
	if isErr {
		t.Fatalf("read_transcript: %s", text)
	}
	if strings.Contains(text, mcpFakeKnown) || strings.Contains(text, "orchard") {
		t.Fatalf("read_transcript leaks a registered value: %s", text)
	}
	if got, _ := out["events"].([]any); len(got) != 3 || got[2].(map[string]any)["summary"] != "bye" {
		t.Fatalf("events after redaction = %s", text)
	}
	if f.redacts != 1 {
		t.Fatalf("redactions = %d, want one per read", f.redacts)
	}
	f.redactErr = errors.New("daemon gone")
	if _, text, isErr := callTool(t, tl, "read_transcript", `{"pane":"builder"}`); !isErr || strings.Contains(text, "deploy ok") {
		t.Fatalf("read_transcript without redaction: isErr=%v %s", isErr, text)
	}
}

// RT-1: read_transcript asks the daemon's search policy first, as its caller,
// and reads nothing when the daemon refuses.
func TestMCPReadTranscriptFollowsTheSearchPolicy(t *testing.T) {
	sid := "0b6b5c1e-2f3a-4d5e-8f90-123456789abc"
	evs := []timeline.Event{{ID: "1", Kind: timeline.KindReply, Agent: timeline.AgentMain, Summary: "hello"}}
	s := newSearchSession("p-quiet")
	s.transcripts = map[string][]timeline.Event{sid: evs}
	s.reply = &msg.MsgCLIResponse{OK: false, Error: "search.agent_scope is own_pane: an agent reads its own pane's transcript only"}
	_, text, isErr := callTool(t, mcpserve.New(s, false), "read_transcript", `{"pane":"builder"}`)
	if !isErr || !strings.Contains(text, "own_pane") || len(s.asked) != 0 {
		t.Fatalf("refused by policy: isErr=%v asked=%v %s", isErr, s.asked, text)
	}
	if got := strings.Join(s.commands, ";"); got != "p-quiet|search --agent p-quiet --transcript-of p-busy" {
		t.Fatalf("scope check = %q", got)
	}
	s.reply, s.commands = &msg.MsgCLIResponse{OK: true, Output: `{"ok":true}` + "\n"}, nil
	if _, text, isErr := callTool(t, mcpserve.New(s, false), "read_transcript", `{"pane":"builder"}`); isErr || len(s.asked) != 1 {
		t.Fatalf("allowed by policy: isErr=%v asked=%v %s", isErr, s.asked, text)
	}
	f := fixtureSession() // no caller pane
	f.transcripts = map[string][]timeline.Event{sid: evs}
	callTool(t, mcpserve.New(f, false), "read_transcript", `{"pane":"builder"}`)
	if got := strings.Join(f.commands, ";"); got != "|search --agent none --transcript-of p-busy" {
		t.Fatalf("scope check with no caller = %q", got)
	}
}
