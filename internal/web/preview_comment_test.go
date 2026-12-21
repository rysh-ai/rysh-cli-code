// SPDX-License-Identifier: Apache-2.0

package web

// PREVIEW-2: POST /api/panes/:id/comment {x, y, note} turns a click on a
// preview pane's page into one prompt for that pane's agent (the source pane),
// by the ##ansa prompt route. It is the owner's act: the owner door only, never
// a device, whatever its scopes; only a preview pane (##preview, profile
// preview-<port>); and the crop is saved owner-only under the workspace.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// commentBrowser is a fake preview browser: the element under any click is a
// button at (10, 10, 20x10) on a 50x50 screen.
type commentBrowser struct{ shot string }

func (b commentBrowser) Do(action string, params json.RawMessage) (json.RawMessage, string, error) {
	switch {
	case action == "execute_js" && strings.Contains(string(params), "elementFromPoint"):
		return json.RawMessage(`{"result":"{\"url\":\"http://127.0.0.1:5173/cart\",\"selector\":\"button#buy\",\"text\":\"Buy now\",\"x\":10,\"y\":10,\"w\":20,\"h\":10,\"dpr\":1}"}`), "", nil
	case action == "execute_js": // the frame probe
		return json.RawMessage(`{"result":"{\"url\":\"http://127.0.0.1:5173/cart\",\"title\":\"t\",\"w\":50,\"h\":50}"}`), "", nil
	case action == "screenshot":
		return nil, b.shot, nil
	}
	return nil, "", nil
}
func (commentBrowser) Close() {}

func pngB64(t *testing.T, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

// fakeAnsa answers MsgAnsaRoute requests on the ansa inbox and records them.
func fakeAnsa(t *testing.T, nc *nats.Conn) func() []msg.MsgAnsaRoute {
	t.Helper()
	var mu sync.Mutex
	var got []msg.MsgAnsaRoute
	_, err := nc.Subscribe(msg.AnsaInboxSubject(), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagAnsaRoute || env.ReplyTo == "" {
			return
		}
		var r msg.MsgAnsaRoute
		_ = json.Unmarshal(env.Payload, &r)
		mu.Lock()
		got = append(got, r)
		mu.Unlock()
		payload, _ := json.Marshal(msg.MsgAnsaRouteResult{OK: true, TargetPaneID: r.To})
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagAnsaRouteResult, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatal(err)
	}
	return func() []msg.MsgAnsaRoute {
		mu.Lock()
		defer mu.Unlock()
		return append([]msg.MsgAnsaRoute(nil), got...)
	}
}

func postComment(t *testing.T, door int, pane, token string, hdr http.Header, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/panes/%s/comment", door, pane), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header[k] = v
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestCommentEndpointOwnerOnly(t *testing.T) {
	nc := startInProcessNATS(t)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	dir := t.TempDir()
	if _, err := SaveCredentials(dir, "halil", "s3cret"); err != nil {
		t.Fatal(err)
	}
	x := &reachFixture{dir: dir, private: freePort(t), shared: freePort(t)}
	x.s = NewServer(x.private, "reach", pub, nc, pub.Codecs())
	x.s.SetHost("127.0.0.1")
	x.s.SetControl(true)
	x.s.TrackCredentialsRef(ProjectCredentials(dir))
	ws := t.TempDir()
	x.s.SetWorkspaceInfo(ws, "ws")
	x.s.browserReg = browserpane.New()
	shot := pngB64(t, 50, 50)
	x.s.webPaneLaunch = func(string, string) (browserpane.Browser, error) { return commentBrowser{shot: shot}, nil }
	if err := x.s.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = x.s.Stop() })
	waitForHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/health", x.private))
	if err := x.s.StartShared("127.0.0.1", x.shared); err != nil {
		t.Fatalf("StartShared: %v", err)
	}
	waitForHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/health", x.shared))
	routes := fakeAnsa(t, nc)

	// p1 previews a pane dev server (##preview); p2 is a plain web pane.
	x.s.webPaneOpen("p1", "http://127.0.0.1:5173/", "preview-5173")
	x.s.webPaneOpen("p2", "https://example.test/", "default")

	body := `{"x":15,"y":12,"note":"make it green"}`
	owner := controlSecretHeaders()
	full := x.approved(t, allRemoteScopes...)
	for _, c := range []struct {
		name  string
		door  int
		pane  string
		token string
		hdr   http.Header
		body  string
		want  int
	}{
		{"no login", x.shared, "p1", "", nil, body, http.StatusUnauthorized},
		{"a device with every scope", x.shared, "p1", full.Token, nil, body, http.StatusForbidden},
		{"owner, a pane with no web pane open", x.private, "p9", "", owner, body, http.StatusNotFound},
		{"owner, a web pane that is not a preview", x.private, "p2", "", owner, body, http.StatusConflict},
		{"owner, no note", x.private, "p1", "", owner, `{"x":15,"y":12,"note":"  "}`, http.StatusBadRequest},
		{"owner, a point off the page", x.private, "p1", "", owner, `{"x":-3,"y":12,"note":"n"}`, http.StatusBadRequest},
	} {
		if code, out := postComment(t, c.door, c.pane, c.token, c.hdr, c.body); code != c.want {
			t.Errorf("%s: comment = %d %s, want %d", c.name, code, out, c.want)
		}
	}
	if got := routes(); len(got) != 0 {
		t.Fatalf("refused comments routed %d prompts: %+v", len(got), got)
	}

	code, out := postComment(t, x.private, "p1", "", owner, body)
	if code != http.StatusOK {
		t.Fatalf("owner comment on the preview = %d %s, want 200", code, out)
	}
	got := routes()
	if len(got) != 1 || got[0].To != "p1" || got[0].Mode != msg.AnsaModePrompt {
		t.Fatalf("routed %+v, want one prompt to the source pane p1", got)
	}
	for _, want := range []string{"make it green", "button#buy", "BEGIN PAGE CONTENT "} {
		if !strings.Contains(got[0].Text, want) {
			t.Fatalf("prompt lacks %q:\n%s", want, got[0].Text)
		}
	}
	shots, _ := filepath.Glob(filepath.Join(ws, ".rysh", "preview-comments", "*.png"))
	if len(shots) != 1 || !strings.Contains(got[0].Text, shots[0]) {
		t.Fatalf("crops saved %v; want one, named in the prompt", shots)
	}
	if fi, err := os.Stat(shots[0]); err != nil || fi.Mode().Perm()&0o077 != 0 {
		t.Fatalf("crop %s mode = %v (%v), want owner-only", shots[0], fi.Mode().Perm(), err)
	}
}
