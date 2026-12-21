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
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// MEM-HOSTED (design 128 section 12): a hosted mate's memory. The facts live
// on rysh-server; here the remember tool only POSTs its input (and the mate's
// avatar id) to the family gateway (<RYSH_API_URL>/v1/tools/remember) with
// the container's gateway key, and the memory block for the prompt is read
// from <RYSH_API_URL>/v1/memory once per session and again after a write.
// Offered only to a pane whose agent profile names remember.

// RememberToolName is the heymates memory tool.
const RememberToolName = "remember"

const (
	memoryTimeout = 10 * time.Second
	// memoryBlockTimeout bounds the turn-start read (cli-core LOW-1); the
	// actor's recall step gives up at 2 s anyway.
	memoryBlockTimeout = 3 * time.Second
	// memoryAvatarTimeout bounds the pane's own meta lookup (cli-core LOW a).
	memoryAvatarTimeout = time.Second
	memoryMaxBody       = 64 << 10
)

// errMemoryDown is what the model sees when the gateway does not answer as
// expected: never the reply body, never the key.
const errMemoryDown = "memory is not answering just now; carry on without it"

// errMemoryOff answers a pane whose profile does not hold remember.
const errMemoryOff = "Nothing is kept in this turn."

// memGatewayPrefixes are the family gateway's paths (rysh-server mates
// GatewayPrefixes, both names).
var memGatewayPrefixes = []string{"/api/family/llm", "/api/mates/llm"}

// familyGatewayBase is apiURL when it is a family gateway: https (http only
// to a loopback host), no user info, query or fragment, the path one of the
// gateway prefixes. Else "".
func familyGatewayBase(apiURL string) string {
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
	for _, pre := range memGatewayPrefixes {
		if p == pre {
			return u.Scheme + "://" + u.Host + p
		}
	}
	return ""
}

// MemoryAvatar names the mate this pane is (its family.avatar_id meta) and
// whether its agent profile allows the remember tool.
type MemoryAvatar func() (avatarID string, on bool)

// PaneMemoryAvatar reads paneID's own meta on every call (a pane can be
// claimed by another avatar on a later apply).
func PaneMemoryAvatar(pub *msg.NATSPublisher, paneID string) MemoryAvatar {
	return func() (string, bool) {
		if pub == nil {
			return "", false
		}
		reply, err := pub.Request(msg.T("pane", paneID, "snapshot"), &msg.MsgGetPaneSnapshot{LayoutOnly: true, NoHistories: true}, memoryAvatarTimeout)
		if err != nil {
			return "", false
		}
		snap, ok := reply.(*msg.MsgPaneSnapshotReply)
		if !ok {
			return "", false
		}
		id := snap.Snapshot.Meta["family.avatar_id"] // familyapply.MetaAvatarID
		return id, id != "" && domain.AgentToolsAllow(snap.Snapshot.Meta, RememberToolName)
	}
}

// MemoryTools is a hosted mate's memory through the family gateway.
type MemoryTools struct {
	base     string
	key      string
	avatarOf MemoryAvatar
	client   *http.Client

	mu        sync.Mutex
	humanTurn map[string]bool // avatar id -> the current turn is the human's own (35150 H-1)
	turnSeq   uint64          // counts turn starts; a read writes the gate only for its own turn
}

// NewMemoryTools binds the memory tool and block to the family gateway at
// apiURL, or nil when apiURL is not a family gateway or there is no key.
func NewMemoryTools(apiURL, key string, avatarOf MemoryAvatar) *MemoryTools {
	base := familyGatewayBase(apiURL)
	if base == "" || strings.TrimSpace(key) == "" || avatarOf == nil {
		return nil
	}
	// The key never goes through an environment proxy (15521 MED-1).
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	return &MemoryTools{base: base, key: key, avatarOf: avatarOf, humanTurn: map[string]bool{},
		client: &http.Client{
			Timeout:   memoryTimeout,
			Transport: tr,
			// The key goes to the gateway only: a redirect is answered, never followed.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}}
}

// post sends body to path and returns the gateway's {"text"} / {"error"}.
func (m *MemoryTools) post(ctx context.Context, path string, body map[string]any) (text, refusal string, ok bool) {
	return m.postInto(ctx, path, body, nil)
}

// postInto is post that also decodes the answer into extra (nil = none).
func (m *MemoryTools) postInto(ctx context.Context, path string, body map[string]any, extra any) (text, refusal string, ok bool) {
	// SC-E9: the family gateway is a rysh server, so local-only mode sends
	// nothing; a failed read leaves the turn gate shut and remember refuses.
	if localonly.Check("heymates mate memory") != nil {
		return "", "", false
	}
	b, err := json.Marshal(body)
	if err != nil {
		return "", "", false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.base+path, bytes.NewReader(b))
	if err != nil {
		return "", "", false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.key)
	resp, err := m.client.Do(req)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	rb, err := io.ReadAll(io.LimitReader(resp.Body, memoryMaxBody+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(rb) > memoryMaxBody {
		return "", "", false
	}
	var r struct {
		Text  *string `json:"text"`
		Error *string `json:"error"`
	}
	if json.Unmarshal(rb, &r) != nil {
		return "", "", false
	}
	if extra != nil && json.Unmarshal(rb, extra) != nil {
		return "", "", false
	}
	switch {
	case r.Error != nil:
		return "", capRefusal(*r.Error), true
	case r.Text != nil:
		return *r.Text, "", true
	}
	return "", "", false
}

// memoryRefusalMax caps a gateway refusal shown to the model (15521 LOW-1).
const memoryRefusalMax = 500

func capRefusal(s string) string {
	if r := []rune(s); len(r) > memoryRefusalMax {
		return string(r[:memoryRefusalMax]) + "…"
	}
	return s
}

// Block is the pane's memory block for this turn (a recall provider): read
// at every turn start, so a forget, an API delete or a member join reaches
// the next turn (35150 H-2). The same read says whether the human's own
// message started the turn (35150 H-1); "" when the pane has no memory or
// the gateway does not answer, and then remember refuses this turn.
func (m *MemoryTools) Block(ctx context.Context, _ string) string {
	if m == nil {
		return ""
	}
	// The previous turn's answer ends here, before anything can fail: until
	// this turn's read comes back, remember is refused (15526 LOW-1, cli-core
	// MED), and a late read of an earlier turn never writes the gate.
	m.mu.Lock()
	m.turnSeq++
	seq := m.turnSeq
	m.humanTurn = map[string]bool{}
	m.mu.Unlock()
	aid, on := m.avatarOf()
	if !on {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, memoryBlockTimeout)
	defer cancel()
	text, turn, refusal, ok := m.read(ctx, aid)
	m.mu.Lock()
	if seq == m.turnSeq {
		m.humanTurn[aid] = ok && refusal == "" && turn == "user"
	}
	m.mu.Unlock()
	if !ok || refusal != "" {
		return ""
	}
	return text
}

// read is the turn-start memory read: the block and the turn kind.
func (m *MemoryTools) read(ctx context.Context, aid string) (text, turn, refusal string, ok bool) {
	var r struct {
		Turn string `json:"turn"`
	}
	text, refusal, ok = m.postInto(ctx, "/v1/memory", map[string]any{"avatar_id": aid}, &r)
	return text, r.Turn, refusal, ok
}

// rememberSpec is rysh-server's (internal/mates memory.go), word for word.
var rememberSpec = ToolSpec{
	Name: RememberToolName,
	Description: "Keep, change or forget a short fact about the user, for your later chats with them. " +
		"op add (default) keeps text; update changes the fact with id to text; forget removes the fact with id. " +
		"Ids are the [f-…] marks in What you remember. One fact per call, one line, at most 200 characters.",
	Parameters: json.RawMessage(`{"type":"object","properties":{` +
		`"op":{"type":"string","enum":["add","update","forget"]},` +
		`"text":{"type":"string","description":"the fact, one line"},` +
		`"id":{"type":"string","description":"the fact's id, as f-1a2b"}},"additionalProperties":false}`),
}

type rememberTool struct{ m *MemoryTools }

// Remember is the remember tool.
func (m *MemoryTools) Remember() ToolExecutor { return rememberTool{m: m} }

func (t rememberTool) Spec() ToolSpec                        { return rememberSpec }
func (t rememberTool) RequiresApproval(json.RawMessage) bool { return false }

func (t rememberTool) Execute(ctx context.Context, params json.RawMessage) (*ToolOutput, error) {
	var p struct {
		Op   string `json:"op,omitempty"`
		Text string `json:"text,omitempty"`
		ID   string `json:"id,omitempty"`
	}
	if len(bytes.TrimSpace(params)) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return &ToolOutput{Error: "parameters are not valid JSON", ErrorKind: ErrKindValidation}, nil
		}
	}
	aid, on := t.m.avatarOf()
	t.m.mu.Lock()
	human := t.m.humanTurn[aid]
	t.m.mu.Unlock()
	if !on || !human {
		return &ToolOutput{Error: errMemoryOff, ErrorKind: ErrKindValidation}, nil
	}
	body := map[string]any{"avatar_id": aid}
	for k, v := range map[string]string{"op": p.Op, "text": p.Text, "id": p.ID} {
		if v != "" {
			body[k] = v
		}
	}
	text, refusal, ok := t.m.post(ctx, "/v1/tools/remember", body)
	switch {
	case !ok:
		return &ToolOutput{Error: errMemoryDown, ErrorKind: ErrKindInternal}, nil
	case refusal != "":
		return &ToolOutput{Error: refusal, ErrorKind: ErrKindValidation}, nil
	}
	return &ToolOutput{Content: text}, nil
}
