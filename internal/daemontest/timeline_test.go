// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
)

// TL daemon half end to end: a pane's timeline is its claude's transcript
// (the session in claude.session_id) read by the daemon, as JSON for the
// desktop and as lines for ##pane timeline; a pane with no claude session
// says why instead of answering empty.
func TestPaneTimelineThroughTheDaemon(t *testing.T) {
	const sid = "0f0f0f0f-4444-4555-8666-777777777777"
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	proj := filepath.Join(home, "projects", "-tmp-tl-repo")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Minute).UTC()
	var lines []string
	add := func(sec int, typ string, content any, extra map[string]any) {
		rec := map[string]any{"type": typ, "uuid": typ + "-" + string(rune('a'+sec)), "sessionId": sid,
			"timestamp": base.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano),
			"message": map[string]any{"content": content}}
		for k, v := range extra {
			rec[k] = v
		}
		b, _ := json.Marshal(rec)
		lines = append(lines, string(b))
	}
	add(1, "user", "make the build green", nil)
	add(2, "assistant", []map[string]any{{"type": "tool_use", "id": "c1", "name": "Edit", "input": map[string]any{"file_path": "/tmp/tl/main.go"}}}, nil)
	add(3, "user", []map[string]any{{"type": "tool_result", "tool_use_id": "c1", "content": "ok"}},
		map[string]any{"permissionDecision": map[string]any{"decision": "accept", "source": "user_temporary"}})
	add(4, "assistant", []map[string]any{{"type": "text", "text": "Edited main.go."}}, nil)
	if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := daemontest.Fresh(t)
	s.MustSucceed(t, "##new pane")
	ids := paneIDs(t, s)
	if len(ids) < 2 {
		t.Fatalf("want two panes, got %v", ids)
	}
	agent, other := ids[0], ids[1]
	s.MustSucceed(t, "##pane meta --pane "+agent+" set claude.session_id "+sid)

	out := s.MustSucceed(t, "##pane timeline --pane "+agent+" --json")
	var res struct {
		Source  string `json:"source"`
		Session string `json:"session"`
		Next    int64  `json:"next_since"`
		Events  []struct {
			ID, Kind, Source, Agent, Tool, Summary, Decision, By, CallID string
			At                                                          int64
		} `json:"events"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil {
		t.Fatalf("##pane timeline --json: %v\n%s", err, out)
	}
	var kinds []string
	for _, e := range res.Events {
		kinds = append(kinds, e.Kind)
	}
	if res.Source != "claude" || res.Session != sid || strings.Join(kinds, " ") != "prompt tool_call approval tool_result reply" {
		t.Fatalf("timeline = source %q session %q kinds %v\n%s", res.Source, res.Session, kinds, out)
	}
	if res.Next != res.Events[len(res.Events)-1].At {
		t.Errorf("next_since %d is not the newest event's time", res.Next)
	}
	// since + limit window it.
	w := s.MustSucceed(t, "##pane timeline --pane "+agent+" --json --since "+itoa64(res.Events[2].At)+" --limit 2")
	if !strings.Contains(w, `"kind":"tool_result"`) || !strings.Contains(w, `"kind":"reply"`) || strings.Contains(w, `"kind":"prompt"`) {
		t.Errorf("windowed timeline:\n%s", w)
	}
	// The line form, from another pane.
	text, code := s.CLI(t, "exec", "--session", s.Name, "--pane-id", other, "--", "##pane timeline --pane "+agent)
	if code != 0 || !strings.Contains(text, "tool_call") || !strings.Contains(text, "/tmp/tl/main.go") || !strings.Contains(text, "approval") {
		t.Errorf("##pane timeline (exit %d):\n%s", code, text)
	}
	// No claude session: says why.
	none := s.MustSucceed(t, "##pane timeline --pane "+other+" --json")
	if !strings.Contains(none, `"source":"rysh"`) || !strings.Contains(none, "no claude session") {
		t.Errorf("a pane without a claude session:\n%s", none)
	}
	s.MustFail(t, "##pane timeline --pane no-such-pane")
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TL Boat panes, sandbox side end to end: `rysh remote-serve` (what the local
// daemon reaches over ssh) offers the timeline query in its hello and answers
// it with its own daemon's timeline of that pane.
func TestPaneTimelineThroughRemoteServe(t *testing.T) {
	const sid = "0f0f0f0f-5555-4666-8777-888888888888"
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	proj := filepath.Join(home, "projects", "-sbx-work")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	rec, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": "u1", "timestamp": at, "sessionId": sid,
		"message": map[string]any{"content": []map[string]any{{"type": "tool_use", "id": "c1", "name": "Bash", "input": map[string]any{"command": "make sandbox-test"}}}}})
	if err := os.WriteFile(filepath.Join(proj, sid+".jsonl"), append(rec, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	s := daemontest.Fresh(t)
	pane := paneIDs(t, s)[0]
	s.MustSucceed(t, "##pane meta --pane "+pane+" set claude.session_id "+sid)
	p := startRemoteServe(t, s)
	c := remote.NewClient(p, remote.ClientOptions{AckTimeout: 10 * time.Second})
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	h, err := c.Handshake(ctx)
	if err != nil {
		t.Fatalf("handshake: %v", err)
	}
	if !c.Can(remote.CapTimeline) {
		t.Fatalf("remote-serve did not offer the timeline: caps %v", h.Caps)
	}
	deadline := time.After(30 * time.Second)
	for known := false; !known; {
		select {
		case f := <-c.Frames():
			if f.T == remote.FrameLayout {
				for i := range f.Tabs {
					for _, id := range domain.PaneIDsInTab(&f.Tabs[i]) {
						known = known || id == pane
					}
				}
			}
		case <-deadline:
			t.Fatal("no layout with the pane")
		}
	}
	raw, err := c.Query(ctx, remote.CapTimeline, pane, json.RawMessage(`{"since":0,"limit":10}`))
	if err != nil {
		t.Fatalf("timeline query: %v", err)
	}
	if !strings.Contains(string(raw), `"source":"claude"`) || !strings.Contains(string(raw), "make sandbox-test") {
		t.Fatalf("timeline = %s", raw)
	}
	// Quiet: the query echoed nothing into the pane's history.
	if hist := s.MustSucceed(t, "##pane info "+pane); strings.Contains(hist, "pane timeline") {
		t.Errorf("the query was echoed into the pane:\n%s", hist)
	}
	if _, err := c.Query(ctx, remote.CapTimeline, "not-a-pane", nil); err == nil {
		t.Error("a pane outside the layout was answered")
	}
}
