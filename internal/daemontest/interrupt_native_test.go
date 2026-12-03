// SPDX-License-Identifier: Apache-2.0

package daemontest

// C6 (sprint 0.2.18, boat-api): the sandbox v1 interrupt route runs `##ansa interrupt <pane>`. Against a real
// daemon whose pane runs rysh's OWN agent, held on an approval, that interrupt must clear "needs you" and the held
// command must never run. The in-process tests passed with a fake turn status; the live sandbox (C6 run 3d) still
// showed needs_you after the interrupt, so this drives the real path: a mock model (OpenAI chat, loopback) asks for
// one bash call that needs approval.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func mockModel(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role string `json:"role"`
			} `json:"messages"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		w.Header().Set("Content-Type", "application/json")
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			w.WriteHeader(404)
			return
		}
		if req.Stream {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":{"message":"no stream"}}`)
			return
		}
		usage := `"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}`
		if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "tool" {
			_, _ = io.WriteString(w, `{"id":"c6","object":"chat.completion","model":"mock","choices":[{"index":0,"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],`+usage+`}`)
			return
		}
		args, _ := json.Marshal(map[string]string{"command": "touch " + marker})
		call, _ := json.Marshal(map[string]any{"id": "call_c6", "type": "function", "function": map[string]string{"name": "bash", "arguments": string(args)}})
		_, _ = io.WriteString(w, `{"id":"c6","object":"chat.completion","model":"mock","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[`+string(call)+`]},"finish_reason":"tool_calls"}],`+usage+`}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func paneState(t *testing.T, s *Session) (id string, needsYou bool, attention, raw string) {
	t.Helper()
	out, code := s.Exec(t, "##pane list --all --json")
	if code != 0 {
		t.Fatalf("pane list: exit %d\n%s", code, out)
	}
	var panes []struct {
		ID        string `json:"id"`
		NeedsYou  bool   `json:"needs_you"`
		Attention string `json:"attention"`
	}
	if i := strings.Index(out, "["); i >= 0 {
		_ = json.Unmarshal([]byte(out[i:strings.LastIndex(out, "]")+1]), &panes)
	}
	if len(panes) == 0 {
		t.Fatalf("no pane in %s", out)
	}
	return panes[0].ID, panes[0].NeedsYou, panes[0].Attention, out
}

func TestInterruptClearsANativeAgentsHeldApproval(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "c6-marker")
	mock := mockModel(t, marker)
	t.Setenv("RYSH_PROVIDER", "ollama")
	t.Setenv("RYSH_API_URL", mock.URL+"/v1")
	t.Setenv("RYSH_MODEL", "mock")
	t.Setenv("RYSH_GROUNDING", "off")
	s := Fresh(t)

	pane, _, _, _ := paneState(t, s)
	out, code := s.CLI(t, "prompt", "--session", s.Name, "--pane-id", pane, "--timeout", "30s", "--json", "--literal", "--", "please create the marker")
	if code != 3 {
		t.Fatalf("prompt: exit %d (want 3, gate-blocked)\n%s", code, out)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, ny, att, _ := paneState(t, s); ny && att == "approval" {
			break
		}
		if time.Now().After(deadline) {
			_, _, _, raw := paneState(t, s)
			t.Fatalf("needs_you never became approval:\n%s", raw)
		}
		time.Sleep(300 * time.Millisecond)
	}

	ansa, code := s.Exec(t, "##ansa interrupt "+pane)
	if code != 0 {
		t.Fatalf("##ansa interrupt: exit %d\n%s", code, ansa)
	}
	deadline = time.Now().Add(15 * time.Second)
	for {
		_, ny, _, raw := paneState(t, s)
		if !ny {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("needs_you still set 15 s after the interrupt\ninterrupt said:\n%s\npanes:\n%s", ansa, raw)
		}
		time.Sleep(300 * time.Millisecond)
	}
	time.Sleep(2 * time.Second)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the held command ran after the interrupt")
	}
}
