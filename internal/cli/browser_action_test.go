// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func inProcessClient(t *testing.T) *Client {
	t.Helper()
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	t.Cleanup(ns.Shutdown)
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded nats not ready")
	}
	nc, err := nats.Connect(nats.DefaultURL, nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	codecs := msg.DefaultCodecRegistry()
	return &Client{nc: nc, pub: msg.NewNATSPublisher(nc, codecs), codecs: codecs}
}

// BrowserAction (design 120 B-3, `rysh mcp serve` browser tools) publishes a
// browser_action on the pane's request subject and returns the answer to ITS
// request id only; nobody answering is a visible error, not a hang.
func TestBrowserActionWaitsForItsOwnAnswer(t *testing.T) {
	c := inProcessClient(t)
	var seen []string
	if _, err := c.Subscribe(msg.T("pane", "p1", "browser", "request"), func(v interface{}) {
		req, ok := v.(*msg.MsgBrowserActionRequest)
		if !ok {
			return
		}
		seen = append(seen, req.RequestID+" "+req.Action+" "+string(req.Params))
		_ = c.pub.Send(msg.T("pane", "p1", "browser", "response"), &msg.MsgBrowserActionResponse{RequestID: "someone-else", Success: true})
		_ = c.pub.Send(msg.T("pane", "p1", "browser", "response"), &msg.MsgBrowserActionResponse{RequestID: req.RequestID, Success: true, Result: json.RawMessage(`{"text":"hi"}`)})
	}); err != nil {
		t.Fatal(err)
	}
	resp, err := browserAction(c, "p1", "get_text", json.RawMessage(`{"selector":"h1"}`), 3*time.Second)
	if err != nil {
		t.Fatalf("browserAction: %v", err)
	}
	if !resp.Success || resp.RequestID == "someone-else" || !strings.Contains(string(resp.Result), "hi") {
		t.Fatalf("got %+v, want this request's answer", resp)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], " get_text ") || !strings.Contains(seen[0], `"selector":"h1"`) || strings.HasPrefix(seen[0], " ") {
		t.Fatalf("request on the bus = %q, want one get_text with a request id", seen)
	}

	start := time.Now()
	if _, err := browserAction(c, "p-none", "get_text", nil, 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), "no browser") {
		t.Fatalf("no executor = %v, want a visible no-browser error", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("no executor waited far past the timeout")
	}
}
