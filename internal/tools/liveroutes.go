// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-shared/knowledge"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// ROUTE-P2 (hm-order-019): the routes mate's live stop tools for a hosted
// avatar. The Overspan key stays on rysh-server; here each tool only POSTs
// its parameters to the server's family gateway (<RYSH_API_URL>/v1/tools/
// <name>) with the container's own gateway key. Like the knowledge tools
// they are opt-in: offered only to a pane whose profile names them.

const (
	liveRouteTimeout = 60 * time.Second // the server may make two 20 s Overspan calls
	liveRouteMaxBody = 256 << 10
)

// errLiveRouteDown is the one error the model sees when the gateway does not
// answer as expected: never the reply body, never the key.
const errLiveRouteDown = "live stop data is not answering just now; answer from the transit notes and send the user to the official journey planner"

// gatewayPrefixes are the family gateway's paths (rysh-server mates
// GatewayPrefixes, both names).
var gatewayPrefixes = []string{"/api/family/llm", "/api/mates/llm"}

// liveGatewayBase is apiURL when it is a family gateway: https (http only to
// a loopback host), no user info, query or fragment, the path one of the
// gateway prefixes. Else "".
func liveGatewayBase(apiURL string) string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return ""
		}
	default:
		return ""
	}
	p := strings.TrimSuffix(u.Path, "/")
	for _, pre := range gatewayPrefixes {
		if p == pre {
			return u.Scheme + "://" + u.Host + p
		}
	}
	return ""
}

type liveRouteTool struct {
	spec   ToolSpec
	url    string
	key    string
	client *http.Client
}

// NewLiveRouteTools returns nearby_stops and line_stops bound to the family
// gateway at apiURL, or nil when apiURL is not a family gateway or there is
// no key.
func NewLiveRouteTools(apiURL, key string) []ToolExecutor {
	base := liveGatewayBase(apiURL)
	if base == "" || strings.TrimSpace(key) == "" {
		return nil
	}
	// The key never goes through an environment proxy (15521 MED-1, 16110).
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	client := &http.Client{
		Timeout:   liveRouteTimeout,
		Transport: tr,
		// The key goes to the gateway only: a redirect is answered, never followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var out []ToolExecutor
	for _, spec := range knowledge.LiveRouteToolSpecs() {
		out = append(out, &liveRouteTool{spec: spec, url: base + "/v1/tools/" + spec.Name, key: key, client: client})
	}
	return out
}

func (t *liveRouteTool) Spec() ToolSpec                        { return t.spec }
func (t *liveRouteTool) RequiresApproval(json.RawMessage) bool { return false }

func (t *liveRouteTool) Execute(ctx context.Context, params json.RawMessage) (*ToolOutput, error) {
	if len(bytes.TrimSpace(params)) == 0 {
		params = json.RawMessage(`{}`)
	}
	// SC-E9: the family gateway is a rysh server, so local-only mode sends nothing.
	if err := localonly.Check("heymates live route tools"); err != nil {
		return &ToolOutput{Error: err.Error(), ErrorKind: ErrKindPermissionDenied}, nil
	}
	down := &ToolOutput{Error: errLiveRouteDown, ErrorKind: ErrKindInternal}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url, bytes.NewReader(params))
	if err != nil {
		return down, nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.key)
	resp, err := t.client.Do(req)
	if err != nil {
		return down, nil
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, liveRouteMaxBody+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) > liveRouteMaxBody {
		return down, nil
	}
	var r struct {
		Text  *string `json:"text"`
		Error *string `json:"error"`
	}
	if json.Unmarshal(body, &r) != nil {
		return down, nil
	}
	switch {
	case r.Error != nil:
		return &ToolOutput{Error: *r.Error, ErrorKind: ErrKindValidation}, nil
	case r.Text != nil:
		return &ToolOutput{Content: *r.Text}, nil
	}
	return down, nil
}
