// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// MCP-APPS: the desktop app lists the connected servers' UI tools, opens one
// (its ui:// document + the tool result) and relays the open app's tool calls
// to its own server. Opening and calling run tools, so they need control mode.

const testAppID = "0123456789abcdef0123456789abcdef"

type mcpAppsCall struct {
	op, server, tool, args string
}

type fakeMCPApps struct {
	mu    sync.Mutex
	calls []mcpAppsCall
	code  string
}

func (f *fakeMCPApps) fn(_ context.Context, op, server, tool string, args json.RawMessage) (any, string, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, mcpAppsCall{op, server, tool, string(args)})
	if f.code != "" {
		return nil, f.code, "the server said no"
	}
	switch op {
	case "list":
		return map[string]any{"apps": []map[string]string{{"server": "charts", "tool": "show_chart", "resource": "ui://charts/main"}}}, "", ""
	case "open":
		return map[string]any{"app": testAppID, "server": server, "tool": tool, "resource": "ui://charts/main", "html": "<p>app</p>", "input": args, "result": json.RawMessage(`{"content":[]}`)}, "", ""
	default:
		return map[string]any{"result": json.RawMessage(`{"content":[{"type":"text","text":"ok"}]}`)}, "", ""
	}
}

func (f *fakeMCPApps) seen() []mcpAppsCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]mcpAppsCall(nil), f.calls...)
}

func mcpPost(r http.Handler, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestMCPAppsList(t *testing.T) {
	s, _, r := newControlTestServer(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/control/mcp-apps", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("list without a backend: %d", w.Code)
	}
	f := &fakeMCPApps{}
	s.SetMCPApps(f.fn)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/control/mcp-apps", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"show_chart"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if got := f.seen(); len(got) != 1 || got[0].op != "list" {
		t.Errorf("backend calls = %+v", got)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", w.Header())
	}
}

// open names a server and tool; call names the app id an open returned (an
// app reaches its own server only, security-lead 16141 LOW-1).
func TestMCPAppsOpenAndCall(t *testing.T) {
	s, _, r := newControlTestServer(t)
	f := &fakeMCPApps{}
	s.SetMCPApps(f.fn)
	open, call := "/api/control/mcp-apps/open", "/api/control/mcp-apps/call"
	goodOpen := `{"server":"charts","tool":"show_chart","args":{"q":1}}`
	goodCall := `{"app":"` + testAppID + `","tool":"get_data"}`
	if w := mcpPost(r, open, goodOpen); w.Code != http.StatusForbidden {
		t.Errorf("open without control mode: %d", w.Code)
	}
	if w := mcpPost(r, call, goodCall); w.Code != http.StatusForbidden {
		t.Errorf("call without control mode: %d", w.Code)
	}
	s.SetControl(true)
	big := strings.Repeat("x", 70<<10)
	for path, bads := range map[string][]string{
		open: {
			`{"server":"a b","tool":"show_chart"}`,
			`{"server":"","tool":"show_chart"}`,
			`{"server":"charts","tool":""}`,
			`{"server":"charts","tool":"x;y"}`,
			`{"server":"charts","tool":"show_chart","args":[1]}`,
			`{"server":"charts","tool":"show_chart","args":"x"}`,
			`{"server":"charts","tool":"show_chart","extra":1}`,
			`{"server":"charts","tool":"show_chart","app":"` + testAppID + `"}`,
			`{"server":"charts","tool":"show_chart","args":{"a":"` + big + `"}}`,
			`nope`,
		},
		call: {
			`{"server":"charts","tool":"get_data"}`,
			`{"app":"charts","tool":"get_data"}`,
			`{"app":"` + strings.ToUpper(testAppID) + `","tool":"get_data"}`,
			`{"app":"` + testAppID + `0","tool":"get_data"}`,
			`{"app":"","tool":"get_data"}`,
			`{"app":"` + testAppID + `","tool":"x;y"}`,
			`{"app":"` + testAppID + `","tool":"get_data","args":[1]}`,
			`{"app":"` + testAppID + `","tool":"get_data","args":{"a":"` + big + `"}}`,
			`nope`,
		},
	} {
		for _, bad := range bads {
			if w := mcpPost(r, path, bad); w.Code != http.StatusBadRequest {
				t.Errorf("%s %.70s: %d, want 400", path, bad, w.Code)
			}
		}
	}
	if got := f.seen(); len(got) != 0 {
		t.Fatalf("a refused request reached the backend: %+v", got)
	}

	w := mcpPost(r, open, goodOpen)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"html":"<p>app</p>"`) || !strings.Contains(w.Body.String(), testAppID) {
		t.Fatalf("open: %d %s", w.Code, w.Body.String())
	}
	w = mcpPost(r, call, goodCall)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"result"`) {
		t.Fatalf("call: %d %s", w.Code, w.Body.String())
	}
	got := f.seen()
	if len(got) != 2 || got[0] != (mcpAppsCall{"open", "charts", "show_chart", `{"q":1}`}) || got[1] != (mcpAppsCall{"call", testAppID, "get_data", `{}`}) {
		t.Fatalf("backend calls = %+v", got)
	}

	for code, want := range map[string]int{"refused": http.StatusConflict, "not_found": http.StatusNotFound, "io_error": http.StatusBadGateway} {
		f.code = code
		if w := mcpPost(r, open, goodOpen); w.Code != want {
			t.Errorf("backend %s: %d, want %d", code, w.Code, want)
		}
	}
}
