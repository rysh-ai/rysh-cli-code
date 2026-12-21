// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	sharedtools "github.com/rysh-ai/rysh-cli-shared/tools"
)

// MCP-APPS: a connected server's tool with _meta.ui.resourceUri has an
// interactive UI (the MCP Apps extension). rysh reads the ui:// resource,
// calls the tool, and hands both to the desktop app, which renders the UI in
// its own sandboxed frame. An open app may call tools of its own server only.

const chartHTML = `<!doctype html><html><body><div id=chart></div><script>/* app */</script></body></html>`

type appFake struct {
	mu        sync.Mutex
	calls     []callToolParams
	reads     []string
	initCaps  json.RawMessage
	resources map[string]map[string]any // uri -> the contents entry the server answers with
}

func newAppFake() *appFake {
	return &appFake{resources: map[string]map[string]any{
		"ui://charts/main":   {"uri": "ui://charts/main", "mimeType": AppMIMEType, "text": chartHTML},
		"ui://charts/legacy": {"uri": "ui://charts/legacy", "mimeType": AppMIMEType, "text": "<p>legacy</p>"},
		"ui://charts/plain":  {"uri": "ui://charts/plain", "mimeType": "text/html", "text": "<p>not an app</p>"},
		"ui://charts/other":  {"uri": "ui://charts/somewhere-else", "mimeType": AppMIMEType, "text": "<p>x</p>"},
		"ui://charts/huge":   {"uri": "ui://charts/huge", "mimeType": AppMIMEType, "text": strings.Repeat("a", appMaxHTML+1)},
		"ui://charts/blob":   {"uri": "ui://charts/blob", "mimeType": AppMIMEType, "blob": "PGI+aGk8L2I+"},
	}}
}

var appTools = []Tool{
	{Name: "show_chart", Description: "Show a chart.", Meta: json.RawMessage(`{"ui":{"resourceUri":"ui://charts/main"}}`)},
	{Name: "legacy_view", Description: "Old key.", Meta: json.RawMessage(`{"ui/resourceUri":"ui://charts/legacy"}`)},
	{Name: "get_data", Description: "Data for the chart."},
	{Name: "web_view", Meta: json.RawMessage(`{"ui":{"resourceUri":"https://evil.example/ui"}}`)},
	{Name: "wrong_mime", Meta: json.RawMessage(`{"ui":{"resourceUri":"ui://charts/plain"}}`)},
	{Name: "other_uri", Meta: json.RawMessage(`{"ui":{"resourceUri":"ui://charts/other"}}`)},
	{Name: "huge_view", Meta: json.RawMessage(`{"ui":{"resourceUri":"ui://charts/huge"}}`)},
	{Name: "blob_view", Meta: json.RawMessage(`{"ui":{"resourceUri":"ui://charts/blob"}}`)},
}

func (f *appFake) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req jsonrpcMessage
		if json.Unmarshal(body, &req) != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if req.Method == notificationInitialized {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		resp := &jsonrpcMessage{JSONRPC: "2.0", ID: req.ID}
		switch req.Method {
		case "initialize":
			var p struct {
				Capabilities json.RawMessage `json:"capabilities"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.initCaps = p.Capabilities
			f.mu.Unlock()
			resp.Result = mustJSON(initializeResult{ProtocolVersion: ProtocolVersion, ServerInfo: implementation{Name: "charts", Version: "1"}})
		case "tools/list":
			resp.Result = mustJSON(toolsListResult{Tools: appTools})
		case "tools/call":
			var p callToolParams
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.calls = append(f.calls, p)
			f.mu.Unlock()
			resp.Result = mustJSON(map[string]any{
				"content":           []contentBlock{{Type: "text", Text: p.Name + " done"}},
				"structuredContent": map[string]any{"points": []int{1, 2, 3}},
			})
		case "resources/read":
			var p struct {
				URI string `json:"uri"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.reads = append(f.reads, p.URI)
			f.mu.Unlock()
			if c, ok := f.resources[p.URI]; ok {
				resp.Result = mustJSON(map[string]any{"contents": []any{c}})
			} else {
				resp.Error = &rpcError{Code: -32002, Message: "resource not found"}
			}
		default:
			resp.Error = &rpcError{Code: -32601, Message: "method not found"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}
}

func (f *appFake) seen() ([]callToolParams, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]callToolParams(nil), f.calls...), append([]string(nil), f.reads...)
}

// newAppManager connects "charts" (the app fake), "weather" (the plain fake)
// and "gated" (an app fake whose tools need approval for every call).
func newAppManager(t *testing.T) (*Manager, *appFake, *appFake) {
	t.Helper()
	f, g := newAppFake(), newAppFake()
	charts := httptest.NewServer(f.handler())
	t.Cleanup(charts.Close)
	gated := httptest.NewServer(g.handler())
	t.Cleanup(gated.Close)
	weather := httptest.NewServer(newFakeServer().httpHandler())
	t.Cleanup(weather.Close)
	mgr := NewManager(sharedtools.NewToolRegistry(), t.TempDir())
	t.Cleanup(mgr.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, d := range []ServerDef{
		{Name: "charts", Transport: TransportHTTP, URL: charts.URL},
		{Name: "weather", Transport: TransportHTTP, URL: weather.URL},
		{Name: "gated", Transport: TransportHTTP, URL: gated.URL, RequiresApproval: true},
	} {
		if _, err := mgr.AddServer(ctx, d); err != nil {
			t.Fatalf("AddServer %s: %v", d.Name, err)
		}
	}
	return mgr, f, g
}

var appIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestToolUIResource(t *testing.T) {
	for _, c := range []struct {
		meta string
		want string
	}{
		{`{"ui":{"resourceUri":"ui://charts/main"}}`, "ui://charts/main"},
		{`{"ui/resourceUri":"ui://charts/legacy"}`, "ui://charts/legacy"},
		{`{"ui":{"resourceUri":"https://evil.example/ui"}}`, ""},
		{`{"ui":{"resourceUri":"ui://"}}`, ""},
		{`{"ui":{"resourceUri":"ui://a/` + strings.Repeat("b", 600) + `"}}`, ""},
		{`{"ui":{"resourceUri":"ui://a\nb"}}`, ""},
		{`{"ui":{"resourceUri":7}}`, ""},
		{``, ""},
	} {
		if got := (Tool{Name: "x", Meta: json.RawMessage(c.meta)}).UIResource(); got != c.want {
			t.Errorf("meta %.60s: UIResource = %q, want %q", c.meta, got, c.want)
		}
	}
}

func TestClientAdvertisesUIExtension(t *testing.T) {
	_, f, _ := newAppManager(t)
	f.mu.Lock()
	caps := f.initCaps
	f.mu.Unlock()
	var c struct {
		Extensions map[string]struct {
			MIMETypes []string `json:"mimeTypes"`
		} `json:"extensions"`
	}
	_ = json.Unmarshal(caps, &c)
	ui, ok := c.Extensions["io.modelcontextprotocol/ui"]
	if !ok || len(ui.MIMETypes) != 1 || ui.MIMETypes[0] != AppMIMEType {
		t.Fatalf("initialize capabilities = %s; want the ui extension with %s", caps, AppMIMEType)
	}
}

func TestAppsListsUITools(t *testing.T) {
	mgr, _, _ := newAppManager(t)
	var got []string
	for _, a := range mgr.Apps() {
		if a.Server != "charts" {
			continue
		}
		got = append(got, a.Server+"/"+a.Tool+" "+a.Resource)
	}
	want := []string{
		"charts/blob_view ui://charts/blob",
		"charts/huge_view ui://charts/huge",
		"charts/legacy_view ui://charts/legacy",
		"charts/other_uri ui://charts/other",
		"charts/show_chart ui://charts/main",
		"charts/wrong_mime ui://charts/plain",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("Apps =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestOpenApp(t *testing.T) {
	mgr, f, _ := newAppManager(t)
	v, err := mgr.OpenApp(context.Background(), "charts", "show_chart", json.RawMessage(`{"q":1}`))
	if err != nil {
		t.Fatalf("OpenApp: %v", err)
	}
	if v.Server != "charts" || v.Tool != "show_chart" || v.Resource != "ui://charts/main" || v.HTML != chartHTML || string(v.Input) != `{"q":1}` || !appIDPattern.MatchString(v.App) {
		t.Fatalf("view = %+v", v)
	}
	if !strings.Contains(string(v.Result), `"structuredContent"`) || !strings.Contains(string(v.Result), "show_chart done") {
		t.Errorf("result = %s; want the whole tools/call result", v.Result)
	}
	calls, reads := f.seen()
	if len(reads) != 1 || reads[0] != "ui://charts/main" || len(calls) != 1 || calls[0].Name != "show_chart" || string(calls[0].Arguments) != `{"q":1}` {
		t.Fatalf("calls %+v reads %v", calls, reads)
	}
	// No arguments is an empty object; every open gets its own app id.
	if w, err := mgr.OpenApp(context.Background(), "charts", "legacy_view", nil); err != nil || string(w.Input) != `{}` || w.App == v.App || !appIDPattern.MatchString(w.App) {
		t.Fatalf("legacy_view: %v %+v", err, w)
	}
}

func TestOpenAppRefusals(t *testing.T) {
	mgr, f, g := newAppManager(t)
	for name, c := range map[string]struct {
		server, tool, args string
	}{
		"unknown server":  {"nosuch", "show_chart", `{}`},
		"no ui":           {"charts", "get_data", `{}`},
		"https ui":        {"charts", "web_view", `{}`},
		"other server":    {"weather", "show_chart", `{}`},
		"args not object": {"charts", "show_chart", `[1]`},
		"args too big":    {"charts", "show_chart", `{"a":"` + strings.Repeat("x", appMaxArgs) + `"}`},
		"wrong mime":      {"charts", "wrong_mime", `{}`},
		"other uri":       {"charts", "other_uri", `{}`},
		"too large":       {"charts", "huge_view", `{}`},
		"blob only":       {"charts", "blob_view", `{}`},
		"approval server": {"gated", "show_chart", `{}`},
	} {
		if v, err := mgr.OpenApp(context.Background(), c.server, c.tool, json.RawMessage(c.args)); err == nil {
			t.Errorf("%s: opened %+v", name, v)
		}
	}
	// The UI is read before the tool runs: a refused app called no tool.
	if calls, _ := f.seen(); len(calls) != 0 {
		t.Errorf("a refused app called tools: %+v", calls)
	}
	// A server whose tools each need approval opens no app (security-lead 16141 MED-1).
	if calls, _ := g.seen(); len(calls) != 0 {
		t.Errorf("an approval server ran a tool: %+v", calls)
	}
}

// An app call names the app id its open returned: it reaches that app's own
// server and nothing else (security-lead 16141 LOW-1).
func TestCallAppToolOpenAppOnly(t *testing.T) {
	mgr, f, _ := newAppManager(t)
	v, err := mgr.OpenApp(context.Background(), "charts", "show_chart", nil)
	if err != nil {
		t.Fatalf("OpenApp: %v", err)
	}
	res, err := mgr.CallAppTool(context.Background(), v.App, "get_data", json.RawMessage(`{"range":"week"}`))
	if err != nil || !strings.Contains(string(res), "get_data done") {
		t.Fatalf("get_data: %v %s", err, res)
	}
	for name, c := range map[string]struct {
		app, tool, args string
	}{
		"tool of another server": {v.App, "get_weather", `{}`},
		"server name as app":     {"charts", "get_data", `{}`},
		"registered name":        {v.App, "charts_get_data", `{}`},
		"unknown app":            {strings.Repeat("a", 32), "get_data", `{}`},
		"no app":                 {"", "get_data", `{}`},
		"args not object":        {v.App, "get_data", `"x"`},
	} {
		if res, err := mgr.CallAppTool(context.Background(), c.app, c.tool, json.RawMessage(c.args)); err == nil {
			t.Errorf("%s: called, got %s", name, res)
		}
	}
	if calls, _ := f.seen(); len(calls) != 2 || calls[1].Name != "get_data" {
		t.Errorf("charts calls = %+v; want show_chart then get_data", calls)
	}
}

// Open app ids are bounded: the oldest is dropped past appMaxOpen.
func TestAppIDsBounded(t *testing.T) {
	mgr, _, _ := newAppManager(t)
	var ids []string
	for i := 0; i <= appMaxOpen; i++ {
		v, err := mgr.OpenApp(context.Background(), "charts", "legacy_view", nil)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		ids = append(ids, v.App)
	}
	if _, err := mgr.CallAppTool(context.Background(), ids[0], "get_data", nil); err == nil {
		t.Error("the oldest app id still calls")
	}
	if _, err := mgr.CallAppTool(context.Background(), ids[len(ids)-1], "get_data", nil); err != nil {
		t.Errorf("the newest app id: %v", err)
	}
}
