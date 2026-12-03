// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/activation"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/meeting"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// A1 client half, the daemon side (cli-core's review, C1-C3): the first agent
// pane is reported once, and only from a trusted workspace to a server and
// key that came as one pair.

const a1Key = "a1-fake-key-for-tests"

type a1Server struct {
	mu    sync.Mutex
	calls int
	auth  []string
	srv   *httptest.Server
}

func newA1Server(t *testing.T) *a1Server {
	s := &a1Server{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		s.mu.Lock()
		s.calls++
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *a1Server) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// a1Workspace is a trusted, signed-in workspace (upstream pair) whose
// reporter writes its marker in a temp dir.
func a1Workspace(t *testing.T, upstreamURL string, secrets, vars map[string]string) *WorkspaceActor {
	t.Chdir(t.TempDir())
	t.Setenv(MeetingServerVar, "")
	t.Setenv(meeting.RyshAPIKeySecret, "")
	t.Setenv("RYSH_UPSTREAM_URL", "")
	w := &WorkspaceActor{cfg: config.Config{ActivationReport: true}}
	w.cfg.Upstream.Enabled = true
	w.cfg.Upstream.URL = upstreamURL
	w.cfg.Upstream.APIKey = a1Key
	scope, _ := w.secretWorkspaceScope()
	w.secrets = newSecretStore(nil, map[string]map[string]string{scope: secrets})
	w.variables = newVariableStore(nil, map[string]map[string]string{scope: vars})
	w.activationReporter = &activation.Reporter{
		StatePath: filepath.Join(t.TempDir(), "activation.json"),
		HTTP:      &http.Client{Timeout: 2 * time.Second},
		Env:       func(string) string { return "" },
	}
	return w
}

func TestA1ReportsTheFirstAgentPaneOncePerProcess(t *testing.T) {
	s := newA1Server(t)
	w := a1Workspace(t, s.srv.URL, nil, nil)
	if why := w.noteAgentStarted("p1"); why != "" {
		t.Fatalf("a signed-in, trusted workspace sent nothing: %s", why)
	}
	w.activationWG.Wait()
	if s.count() != 1 || s.auth[0] != "Bearer "+a1Key {
		t.Fatalf("want one request with the upstream key, got %d", s.count())
	}
	if _, err := os.Stat(w.activationReporter.StatePath); err != nil {
		t.Fatalf("no marker after a 204: %v", err)
	}
	if why := w.noteAgentStarted("p2"); why == "" {
		t.Fatalf("a second agent pane sent again")
	}
	w.activationWG.Wait()
	if s.count() != 1 {
		t.Fatalf("%d requests, want 1", s.count())
	}
}

// C1: never from an untrusted workspace.
func TestA1UntrustedWorkspaceSendsNothing(t *testing.T) {
	s := newA1Server(t)
	w := a1Workspace(t, s.srv.URL, nil, nil)
	w.cfg.WorkspaceUntrusted = true
	if why := w.noteAgentStarted("p1"); why == "" {
		t.Fatalf("an untrusted workspace sent the report")
	}
	w.activationWG.Wait()
	if s.count() != 0 {
		t.Fatalf("%d request(s) from an untrusted workspace", s.count())
	}
}

func TestA1OptOutSendsNothing(t *testing.T) {
	s := newA1Server(t)
	w := a1Workspace(t, s.srv.URL, nil, nil)
	w.cfg.ActivationReport = false
	if why := w.noteAgentStarted("p1"); why == "" {
		t.Fatalf("activation_report: false still sent the report")
	}
	w.activationWG.Wait()
	if s.count() != 0 {
		t.Fatalf("%d request(s) with the report off", s.count())
	}
}

// C2: the server and the key come as one pair, never one half of each.
func TestA1MixedSourcesSendNothing(t *testing.T) {
	s := newA1Server(t)

	// RYSH_SERVER_URL (the user's own, from the environment) with no
	// RYSH_API_KEY: the upstream key must not go to it.
	w := a1Workspace(t, "https://upstream.example.invalid", nil, nil)
	t.Setenv(MeetingServerVar, s.srv.URL)
	if why := w.noteAgentStarted("p1"); why == "" {
		t.Fatalf("the upstream key went to RYSH_SERVER_URL")
	}

	// upstream.url with no upstream key, and a RYSH_API_KEY secret: the
	// secret must not go to upstream.url.
	w = a1Workspace(t, s.srv.URL, map[string]string{meeting.RyshAPIKeySecret: a1Key}, nil)
	w.cfg.Upstream.APIKey = ""
	if why := w.noteAgentStarted("p1"); why == "" {
		t.Fatalf("the RYSH_API_KEY secret went to upstream.url")
	}
	w.activationWG.Wait()
	if s.count() != 0 {
		t.Fatalf("%d request(s) with a mixed pair", s.count())
	}
}

// The RYSH_SERVER_URL pair works when the user set the URL; a URL a file in
// the workspace names (a cloned repo's config) does not get the key unless it
// is a rysh server.
func TestA1ServerVarPair(t *testing.T) {
	s := newA1Server(t)
	w := a1Workspace(t, "", map[string]string{meeting.RyshAPIKeySecret: a1Key}, map[string]string{MeetingServerVar: s.srv.URL})
	if why := w.noteAgentStarted("p1"); why == "" {
		t.Fatalf("a repo-file RYSH_SERVER_URL got the key")
	}
	w.activationWG.Wait()
	if s.count() != 0 {
		t.Fatalf("%d request(s) to a repo-file server", s.count())
	}

	w = a1Workspace(t, "", map[string]string{meeting.RyshAPIKeySecret: a1Key}, nil)
	t.Setenv(MeetingServerVar, s.srv.URL)
	if why := w.noteAgentStarted("p1"); why != "" {
		t.Fatalf("the user's own RYSH_SERVER_URL pair sent nothing: %s", why)
	}
	w.activationWG.Wait()
	if s.count() != 1 || s.auth[0] != "Bearer "+a1Key {
		t.Fatalf("want one request with the RYSH_API_KEY secret, got %d", s.count())
	}
}

// Rysh's own agent: a pane tells its workspace in-process, once per pane.
func TestA1PaneNoticeOncePerPane(t *testing.T) {
	var mu sync.Mutex
	var got []string
	f := func(id string) {
		if id == "a1-pane" {
			mu.Lock()
			got = append(got, id)
			mu.Unlock()
		}
	}
	prev := activationNotice.Swap(&f)
	t.Cleanup(func() { activationNotice.Store(prev) })

	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	p := &PaneActor{id: "a1-pane", pub: pub, nc: nc, llmPromptExecInbox: msg.T("pane", "a1-pane", "llm_prompt_execution", "inbox")}
	p.handleExecPrompt(&msg.MsgPaneExecPrompt{Prompt: "##> an event, not an agent run"})
	p.handleExecPrompt(&msg.MsgPaneExecPrompt{Prompt: "first"})
	p.handleExecPrompt(&msg.MsgPaneExecPrompt{Prompt: "second"})
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("notices = %d, want 1 (once per pane, none for a pipeline event)", len(got))
	}
}

// web 11-27 (0.2.24 row A1): a pane running claude or codex never reported,
// only rysh's own agent did. The first agent CLI start in a pane counts too,
// once per pane, sharing the once with rysh's own agent; other programs never.
func TestA1AgentCLIStartNoticesOncePerPane(t *testing.T) {
	var mu sync.Mutex
	var got []string
	f := func(id string) {
		mu.Lock()
		got = append(got, id)
		mu.Unlock()
	}
	prev := activationNotice.Swap(&f)
	t.Cleanup(func() { activationNotice.Store(prev) })

	p := &PaneActor{id: "a1-cli-pane"}
	p.noteProgramEvents([]processEvent{{"start", "less"}, {"exit", "less"}})
	p.noteProgramEvents([]processEvent{{"start", "claude"}})
	p.noteProgramEvents([]processEvent{{"exit", "claude"}, {"start", "codex"}})
	q := &PaneActor{id: "a1-cli-other"}
	q.noteProgramEvents([]processEvent{{"start", "codex"}})

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 || got[0] != "a1-cli-pane" || got[1] != "a1-cli-other" {
		t.Fatalf("notices = %q, want one per pane for the first agent CLI start, none for less", got)
	}
}
