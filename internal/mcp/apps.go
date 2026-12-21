// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"sync"
	"time"
)

// MCP-APPS (T3-REST G6): a server tool whose _meta names a ui:// resource has
// an interactive UI (the MCP Apps extension, io.modelcontextprotocol/ui). The
// desktop app opens one through the web API: rysh reads the resource FIRST,
// so a UI it will not show runs no tool, then calls the tool and hands both
// back. The app renders the document in its own sandboxed frame; that frame's
// tool calls come back here and reach its own server's tools only. Nothing
// here gives the frame a credential: the server's auth stays in its client.
// Each open returns an app id; the frame's calls name it, so a call reaches
// the server of an app the desktop opened and no other (security-lead 16141).

// AppMIMEType is the MCP Apps resource type.
const AppMIMEType = "text/html;profile=mcp-app"

// appExtension is the MCP Apps extension id rysh advertises at initialize.
const appExtension = "io.modelcontextprotocol/ui"

const (
	// appMaxHTML bounds an app's UI document.
	appMaxHTML = 2 << 20
	// appMaxArgs bounds the arguments an app call carries.
	appMaxArgs = 64 << 10
	// appMaxResult bounds a tool result handed to an app.
	appMaxResult = 1 << 20
	// appMaxOpen bounds the open app ids; the oldest is dropped past it.
	appMaxOpen = 32
	// appOpenTTL is how long an app id calls tools after its open.
	appOpenTTL = time.Hour
)

// ErrAppNotFound: no connected server or tool by that name.
var ErrAppNotFound = errors.New("not found")

// ErrAppRefused: the server, tool, arguments or UI is not one rysh opens.
var ErrAppRefused = errors.New("refused")

// uiURIPattern: a ui:// URI with no space, quote or control character.
var uiURIPattern = regexp.MustCompile(`^ui://[A-Za-z0-9._~!$&'()*+,;=:@%/-]{1,500}$`)

// AppTool is a connected server's tool that has an interactive UI.
type AppTool struct {
	Server      string `json:"server"`
	Tool        string `json:"tool"`
	Description string `json:"description,omitempty"`
	Resource    string `json:"resource"`
}

// AppView is an opened MCP App: its UI and the tool call that opened it.
type AppView struct {
	App      string          `json:"app"`
	Server   string          `json:"server"`
	Tool     string          `json:"tool"`
	Resource string          `json:"resource"`
	HTML     string          `json:"html"`
	Input    json.RawMessage `json:"input"`
	Result   json.RawMessage `json:"result"`
}

// UIResource is the tool's ui:// resource (_meta.ui.resourceUri, or the older
// _meta["ui/resourceUri"]), or "" when it has none or names anything else.
func (t Tool) UIResource() string {
	if len(t.Meta) == 0 {
		return ""
	}
	var m struct {
		UI     json.RawMessage `json:"ui"`
		Legacy any             `json:"ui/resourceUri"`
	}
	if json.Unmarshal(t.Meta, &m) != nil {
		return ""
	}
	var ui struct {
		ResourceURI any `json:"resourceUri"`
	}
	_ = json.Unmarshal(m.UI, &ui)
	u, _ := ui.ResourceURI.(string)
	if u == "" {
		u, _ = m.Legacy.(string)
	}
	if !uiURIPattern.MatchString(u) {
		return ""
	}
	return u
}

// Apps lists the connected servers' tools with a UI, by server then tool.
func (m *Manager) Apps() []AppTool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []AppTool{}
	for name, st := range m.servers {
		if !st.connected || st.client == nil {
			continue
		}
		for _, r := range st.registered {
			if r.ui != "" {
				out = append(out, AppTool{Server: name, Tool: r.remote, Description: r.description, Resource: r.ui})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Server != out[j].Server {
			return out[i].Server < out[j].Server
		}
		return out[i].Tool < out[j].Tool
	})
	return out
}

// appServer is a connected server's client, tools and definition.
func (m *Manager) appServer(server string) (*Client, []registeredTool, ServerDef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.servers[server]
	if st == nil || !st.connected || st.client == nil {
		return nil, nil, ServerDef{}, fmt.Errorf("no connected MCP server %q: %w", server, ErrAppNotFound)
	}
	return st.client, append([]registeredTool(nil), st.registered...), st.def, nil
}

// appArgs checks an app call's arguments: a JSON object, at most appMaxArgs.
func appArgs(args json.RawMessage) (json.RawMessage, error) {
	a := bytes.TrimSpace(args)
	if len(a) == 0 || string(a) == "null" {
		return json.RawMessage(`{}`), nil
	}
	if len(a) > appMaxArgs {
		return nil, fmt.Errorf("arguments over %d bytes: %w", appMaxArgs, ErrAppRefused)
	}
	var obj map[string]json.RawMessage
	if a[0] != '{' || json.Unmarshal(a, &obj) != nil {
		return nil, fmt.Errorf("arguments must be a JSON object: %w", ErrAppRefused)
	}
	return json.RawMessage(a), nil
}

// appOpens maps open app ids to their server, oldest first.
type appOpens struct {
	mu    sync.Mutex
	ids   map[string]appOpen
	order []string
}

type appOpen struct {
	server string
	at     time.Time
}

// add records a new app id for server.
func (a *appOpens) add(server string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("app id: %w", err)
	}
	id := hex.EncodeToString(b[:])
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ids == nil {
		a.ids = map[string]appOpen{}
	}
	for len(a.order) >= appMaxOpen {
		delete(a.ids, a.order[0])
		a.order = a.order[1:]
	}
	a.ids[id] = appOpen{server: server, at: time.Now()}
	a.order = append(a.order, id)
	return id, nil
}

// server is the server an open app id is bound to.
func (a *appOpens) server(id string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	o, ok := a.ids[id]
	if !ok || time.Since(o.at) > appOpenTTL {
		return "", false
	}
	return o.server, true
}

// OpenApp reads a UI tool's resource, then calls the tool with args. The
// view's App id is what the app's own tool calls name.
func (m *Manager) OpenApp(ctx context.Context, server, tool string, args json.RawMessage) (*AppView, error) {
	args, err := appArgs(args)
	if err != nil {
		return nil, err
	}
	c, tools, def, err := m.appServer(server)
	if err != nil {
		return nil, err
	}
	ui, known := "", false
	for _, r := range tools {
		if r.remote == tool {
			ui, known = r.ui, true
		}
	}
	if !known {
		return nil, fmt.Errorf("%s has no tool %q: %w", server, tool, ErrAppNotFound)
	}
	if ui == "" {
		return nil, fmt.Errorf("%s/%s has no app UI: %w", server, tool, ErrAppRefused)
	}
	if def.RequiresApproval {
		return nil, fmt.Errorf("%s needs approval for each tool call; it opens no app: %w", server, ErrAppRefused)
	}
	html, err := c.readAppResource(ctx, ui)
	if err != nil {
		return nil, err
	}
	id, err := m.apps.add(server)
	if err != nil {
		return nil, err
	}
	slog.Info("mcp app call", "server", server, "tool", tool, "op", "open")
	res, err := c.callToolRaw(ctx, tool, args)
	if err != nil {
		return nil, err
	}
	return &AppView{App: id, Server: server, Tool: tool, Resource: ui, HTML: html, Input: args, Result: res}, nil
}

// CallAppTool is a tools/call from the open app app: a tool of the server it
// was opened on, and not on a server whose tools need approval (the app calls
// on its own).
func (m *Manager) CallAppTool(ctx context.Context, app, tool string, args json.RawMessage) (json.RawMessage, error) {
	args, err := appArgs(args)
	if err != nil {
		return nil, err
	}
	server, ok := m.apps.server(app)
	if !ok {
		return nil, fmt.Errorf("no open app %q: %w", app, ErrAppNotFound)
	}
	c, tools, def, err := m.appServer(server)
	if err != nil {
		return nil, err
	}
	known := false
	for _, r := range tools {
		known = known || r.remote == tool
	}
	if !known {
		return nil, fmt.Errorf("%s has no tool %q: %w", server, tool, ErrAppNotFound)
	}
	if def.RequiresApproval {
		return nil, fmt.Errorf("%s needs approval for each tool call; an app cannot call it: %w", server, ErrAppRefused)
	}
	slog.Info("mcp app call", "server", server, "tool", tool, "op", "call")
	return c.callToolRaw(ctx, tool, args)
}

// readAppResource reads a ui:// resource: one text entry for that URI, of the
// MCP Apps type, at most appMaxHTML.
func (c *Client) readAppResource(ctx context.Context, uri string) (string, error) {
	raw, _ := json.Marshal(map[string]string{"uri": uri})
	resp, err := c.t.roundTrip(ctx, jsonrpcRequest{ID: c.id(), Method: "resources/read", Params: raw})
	if err != nil {
		return "", fmt.Errorf("resources/read %s: %w", uri, err)
	}
	var res struct {
		Contents []struct {
			URI      string  `json:"uri"`
			MIMEType string  `json:"mimeType"`
			Text     *string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		return "", fmt.Errorf("resources/read result: %w", err)
	}
	if len(res.Contents) != 1 {
		return "", fmt.Errorf("%s: want one document, got %d: %w", uri, len(res.Contents), ErrAppRefused)
	}
	d := res.Contents[0]
	switch {
	case d.URI != uri:
		return "", fmt.Errorf("%s: the server answered for %q: %w", uri, d.URI, ErrAppRefused)
	case d.MIMEType != AppMIMEType:
		return "", fmt.Errorf("%s is %q, not an MCP App (%s): %w", uri, d.MIMEType, AppMIMEType, ErrAppRefused)
	case d.Text == nil:
		return "", fmt.Errorf("%s has no text document: %w", uri, ErrAppRefused)
	case len(*d.Text) > appMaxHTML:
		return "", fmt.Errorf("%s is over %d bytes: %w", uri, appMaxHTML, ErrAppRefused)
	}
	return *d.Text, nil
}

// callToolRaw is tools/call returning the whole result (structuredContent
// included), at most appMaxResult.
func (c *Client) callToolRaw(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	raw, _ := json.Marshal(callToolParams{Name: name, Arguments: args})
	resp, err := c.t.roundTrip(ctx, jsonrpcRequest{ID: c.id(), Method: "tools/call", Params: raw})
	if err != nil {
		return nil, fmt.Errorf("tools/call %s: %w", name, err)
	}
	if len(resp.Result) > appMaxResult {
		return nil, fmt.Errorf("%s answered over %d bytes: %w", name, appMaxResult, ErrAppRefused)
	}
	if !json.Valid(resp.Result) || len(bytes.TrimSpace(resp.Result)) == 0 || bytes.TrimSpace(resp.Result)[0] != '{' {
		return nil, fmt.Errorf("%s answered no result object: %w", name, ErrAppRefused)
	}
	return resp.Result, nil
}
