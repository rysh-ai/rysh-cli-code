// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/timeline"
)

// tlTranscript writes a two-record claude transcript for sid under a fake
// CLAUDE_CONFIG_DIR and returns the base time.
func tlTranscript(t *testing.T, sid string) time.Time {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	dir := filepath.Join(home, "projects", "-tmp-repo")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Minute).UTC()
	rec := func(sec int, typ string, content any) string {
		b, _ := json.Marshal(map[string]any{"type": typ, "uuid": typ + string(rune('0'+sec)),
			"timestamp": base.Add(time.Duration(sec) * time.Second).Format(time.RFC3339Nano),
			"sessionId": sid, "message": map[string]any{"content": content}})
		return string(b)
	}
	lines := rec(1, "user", "ship the fix") + "\n" +
		rec(2, "assistant", []map[string]any{{"type": "tool_use", "id": "c1", "name": "Bash", "input": map[string]any{"command": "go test ./..."}}}) + "\n"
	if err := os.WriteFile(filepath.Join(dir, sid+".jsonl"), []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	return base
}

func TestPaneTimelineMergesTranscriptAndDaemonEvents(t *testing.T) {
	const sid = "0f0f0f0f-2222-4333-8444-555555555555"
	tlTranscript(t, sid)
	rec := timeline.NewRecorder(10)
	rec.Add("tl-p1", timeline.Event{Kind: timeline.KindAttention, Decision: "on", Summary: "prompt"})
	snap := domain.PaneSnapshot{ID: "tl-p1", Meta: map[string]string{metaClaudeSessionID: sid}}

	res := paneTimeline(snap, rec, 0, 0)
	if res.Source != timeline.SourceClaude || res.Session != sid || res.Note != "" {
		t.Fatalf("result = %+v", res)
	}
	var kinds []string
	for _, e := range res.Events {
		kinds = append(kinds, e.Source+"/"+e.Kind)
	}
	if got := strings.Join(kinds, " "); got != "claude/prompt claude/tool_call rysh/attention" {
		t.Fatalf("events = %s", got)
	}
	if res.Next != res.Events[2].At {
		t.Errorf("next_since = %d, want the newest event's time %d", res.Next, res.Events[2].At)
	}
	// since and limit window the merged feed.
	if w := paneTimeline(snap, rec, res.Events[1].At, 1); len(w.Events) != 1 || w.Events[0].Kind != timeline.KindAttention {
		t.Errorf("windowed = %+v", w.Events)
	}
}

func TestPaneTimelineWithoutATranscriptSaysWhy(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	rec := timeline.NewRecorder(10)
	rec.Add("tl-p2", timeline.Event{Kind: timeline.KindAttention, Decision: "on"})
	for _, tc := range []struct {
		meta map[string]string
		note string
	}{
		{nil, "no claude session"},
		{map[string]string{metaClaudeSessionID: "*"}, "no claude session"},
		{map[string]string{metaClaudeSessionID: "../../etc/passwd"}, "no claude session"},
		{map[string]string{metaClaudeSessionID: "0f0f0f0f-3333-4333-8444-555555555555"}, "transcript not found"},
	} {
		res := paneTimeline(domain.PaneSnapshot{ID: "tl-p2", Meta: tc.meta}, rec, 0, 0)
		if res.Source != timeline.SourceRysh || !strings.Contains(res.Note, tc.note) || len(res.Events) != 1 {
			t.Errorf("meta %v: %+v", tc.meta, res)
		}
	}
}

// The pane records the approvals the daemon held and its attention edges.
func TestPaneRecordsDaemonTimelineEvents(t *testing.T) {
	r := newAttentionRig(t)
	r.p.id = "tl-pane-hooks"
	timeline.Daemon.Forget(r.p.id)
	r.p.noteApprovalRequest(&msg.MsgApprovalRequest{RequestID: "req-1", ToolCallID: "call-9", Type: msg.ApprovalTypeDestructive, Description: "delete the build dir"})
	r.p.noteApprovalResponse(&msg.MsgApprovalResponse{RequestID: "other", Decision: msg.DecisionYes})
	r.p.noteApprovalResponse(&msg.MsgApprovalResponse{RequestID: "req-1", Decision: msg.DecisionYes})
	r.p.applyPromptAttention(true)
	r.p.applyPromptAttention(false)

	var got []string
	for _, e := range timeline.Daemon.Events(r.p.id) {
		got = append(got, e.Kind+":"+e.Decision+":"+e.By+":"+e.CallID)
	}
	want := "approval:pending:rysh:call-9 attention:on:: approval:yes:user:call-9 attention:off:: attention:on:: attention:off::"
	if strings.Join(got, " ") != want {
		t.Fatalf("daemon events:\n got %s\nwant %s", strings.Join(got, " "), want)
	}
	if e := timeline.Daemon.Events(r.p.id)[0]; !strings.Contains(e.Summary, "delete the build dir") {
		t.Errorf("approval summary = %q", e.Summary)
	}
	timeline.Daemon.Forget(r.p.id)
}

// The web door refuses a request it cannot answer before it looks anything up.
func TestWebTimelineRefusesBadRequests(t *testing.T) {
	fn := webTimeline(nil, nil)
	for _, body := range []string{`{}`, `{"pane_id":"  "}`, `not json`, `{"pane_id":"p","since":-1}`, `{"pane_id":"p","limit":-5}`} {
		if _, code, _ := fn(json.RawMessage(body)); code != "bad_request" {
			t.Errorf("%s: code %q, want bad_request", body, code)
		}
	}
}

// The watch fingerprint follows the pane's claude session files; a remote
// pane has none (its screen frames touch it).
func TestTimelineFingerprint(t *testing.T) {
	const sid = "0f0f0f0f-6666-4777-8888-999999999999"
	tlTranscript(t, sid)
	snap := domain.PaneSnapshot{ID: "tl-fp", Meta: map[string]string{metaClaudeSessionID: sid}}
	a := timelineFingerprint(snap)
	if !strings.HasPrefix(a, sid+":") || len(a) <= len(sid)+1 {
		t.Fatalf("fingerprint = %q", a)
	}
	path := claudeTranscriptPath(sid)
	fh, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fh.WriteString("{}\n")
	fh.Close()
	if timelineFingerprint(snap) == a {
		t.Error("an append to the transcript did not change the fingerprint")
	}
	if timelineFingerprint(domain.PaneSnapshot{ID: mirrorPaneID(remoteHostShareID("h", "t"), "p"), Meta: snap.Meta}) != "" {
		t.Error("a remote pane has a local fingerprint")
	}
	if timelineFingerprint(domain.PaneSnapshot{ID: "x", Meta: map[string]string{metaClaudeSessionID: "*"}}) != "" {
		t.Error("a bad session id has a fingerprint")
	}
	timelineWatchTouch("anything") // nil-safe before any web server is wired
}
