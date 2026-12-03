// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// E7-ART (design out/e7-art-design.md, security-lead ledger 488): the one
// artifact reader every surface uses — ##artifact, the web API and the share
// relay's artifact ops.

func artifactTestRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".rysh", "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeArtifact(t *testing.T, root, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, ".rysh", "artifacts", name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactNameRefusals(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "x.htm", []byte("<p>x</p>"))
	bad := []string{"", "..", ".html", "a/b.html", "../a.html", "A.html", "x.htm", "x.html.txt",
		".hidden.html", "-a.html", "a b.html", "a\\b.html", strings.Repeat("a", 81) + ".html"}
	for _, n := range bad {
		if validArtifactName(n) {
			t.Errorf("validArtifactName(%q) = true, want false", n)
		}
		if _, code, _ := readArtifact(root, n); code != "invalid_name" {
			t.Errorf("readArtifact(%q) code = %q, want invalid_name", n, code)
		}
	}
	for _, n := range []string{"a.html", "report-1.v2_x.html", strings.Repeat("a", 80) + ".html"} {
		if !validArtifactName(n) {
			t.Errorf("validArtifactName(%q) = false, want true", n)
		}
	}
}

func TestArtifactReadOK(t *testing.T) {
	root := artifactTestRoot(t)
	body := []byte("<html><title><b>x</b></title><p>hi</p></html>")
	writeArtifact(t, root, "page.html", body)
	doc, code, m := readArtifact(root, "page.html")
	if code != "" {
		t.Fatalf("read: %s %s", code, m)
	}
	if doc.Name != "page.html" || doc.Size != int64(len(body)) || doc.HTML != string(body) {
		t.Fatalf("doc = %+v", doc)
	}
	if _, code, _ := readArtifact(root, "missing.html"); code != "not_found" {
		t.Errorf("missing artifact code = %q, want not_found", code)
	}
}

func TestArtifactSymlinkFileRefused(t *testing.T) {
	root := artifactTestRoot(t)
	if err := os.WriteFile(filepath.Join(root, "real.html"), []byte("<p>real</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real.html"), filepath.Join(root, ".rysh", "artifacts", "link.html")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if _, code, _ := readArtifact(root, "link.html"); code != "denied" {
		t.Fatalf("symlinked artifact code = %q, want denied", code)
	}
	list, code, m := listArtifacts(root)
	if code != "" {
		t.Fatalf("list: %s %s", code, m)
	}
	if len(list) != 0 {
		t.Fatalf("a symlinked artifact must not be listed: %+v", list)
	}
}

func TestArtifactSymlinkDirRefused(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "a.html"), []byte("<p>a</p>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".rysh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(root, ".rysh", "artifacts")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if _, code, _ := readArtifact(root, "a.html"); code != "denied" {
		t.Errorf("read through a symlinked artifacts dir code = %q, want denied", code)
	}
	if _, code, _ := listArtifacts(root); code != "denied" {
		t.Errorf("list of a symlinked artifacts dir code = %q, want denied", code)
	}
}

func TestArtifactSizeCap(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "exact.html", bytes.Repeat([]byte("a"), artifactMaxSize))
	writeArtifact(t, root, "over.html", bytes.Repeat([]byte("a"), artifactMaxSize+1))
	doc, code, m := readArtifact(root, "exact.html")
	if code != "" || doc.Size != artifactMaxSize || len(doc.HTML) != artifactMaxSize {
		t.Fatalf("exact cap: code=%q %s size=%d len=%d", code, m, doc.Size, len(doc.HTML))
	}
	doc, code, _ = readArtifact(root, "over.html")
	if code != "too_large" || doc.HTML != "" {
		t.Fatalf("over cap: code=%q len=%d, want too_large and no content", code, len(doc.HTML))
	}
}

func TestArtifactPolicyDeny(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "ok.html", []byte("<p>ok</p>"))
	writeArtifact(t, root, "secret.html", []byte("<p>secret</p>"))
	dir := filepath.Join(root, ".rysh")
	if err := os.WriteFile(filepath.Join(dir, policy.FileName), []byte("fs:\n  deny: [.rysh/artifacts/secret.html]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policy.SetActiveFS(nil) })
	policy.SetActiveFS(policy.Load(dir).ResolveFS(root))

	if _, code, m := readArtifact(root, "secret.html"); code != "denied" || !strings.Contains(m, "policy: ") {
		t.Errorf("denied artifact: code=%q msg=%q, want denied with a policy message", code, m)
	}
	if _, code, m := readArtifact(root, "ok.html"); code != "" {
		t.Errorf("allowed artifact: %s %s", code, m)
	}
	list, code, m := listArtifacts(root)
	if code != "" {
		t.Fatalf("list: %s %s", code, m)
	}
	if len(list) != 1 || list[0].Name != "ok.html" {
		t.Errorf("list must hide the denied artifact: %+v", list)
	}
}

func TestArtifactListSkipsInvalid(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "b.html", []byte("bb"))
	writeArtifact(t, root, "a.html", []byte("a"))
	writeArtifact(t, root, "notes.txt", []byte("x"))
	writeArtifact(t, root, ".dot.html", []byte("x"))
	writeArtifact(t, root, "-dash.html", []byte("x"))
	if err := os.MkdirAll(filepath.Join(root, ".rysh", "artifacts", "dir.html"), 0o755); err != nil {
		t.Fatal(err)
	}
	list, code, m := listArtifacts(root)
	if code != "" {
		t.Fatalf("list: %s %s", code, m)
	}
	if len(list) != 2 || list[0].Name != "a.html" || list[1].Name != "b.html" {
		t.Fatalf("list = %+v, want a.html then b.html", list)
	}
	if list[0].Size != 1 || list[1].Size != 2 || list[0].MTime == "" {
		t.Errorf("sizes/mtime = %+v", list)
	}
	if _, err := time.Parse(time.RFC3339Nano, list[0].MTime); err != nil {
		t.Errorf("mtime %q is not RFC 3339: %v", list[0].MTime, err)
	}
	if _, code, _ := readArtifact(root, "dir.html"); code != "denied" {
		t.Errorf("a directory named like an artifact: code=%q, want denied", code)
	}

	// No artifacts dir at all is an empty list, not an error.
	empty, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if list, code, _ := listArtifacts(empty); code != "" || len(list) != 0 {
		t.Errorf("no dir: list=%+v code=%q", list, code)
	}
}

// --- ##artifact open: publishes pane.<id>.artifact.open, only for a good name ---

func artifactTestNATS(t *testing.T, maxPayload int32) *nats.Conn {
	t.Helper()
	ns, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, DontListen: true, MaxPayload: maxPayload})
	if err != nil {
		t.Fatal(err)
	}
	ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("embedded nats not ready")
	}
	t.Cleanup(ns.Shutdown)
	nc, err := nats.Connect("", nats.InProcessServer(ns))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}

func TestArtifactOpenCommandPublishes(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "chart.html", []byte("<p>c</p>"))
	writeArtifact(t, root, "big.html", bytes.Repeat([]byte("a"), artifactMaxSize+1))
	nc := artifactTestNATS(t, 0)
	pub := msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())
	sub, err := nc.SubscribeSync(msg.T("pane", "*", "artifact", "open"))
	if err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()

	for _, args := range [][]string{{"open", "../x.html"}, {"open", "A.html"}, {"open", "missing.html"}, {"open", "big.html"}, {"open"}} {
		var out strings.Builder
		if err := runArtifactCommand(&out, pub, "pane-1", root, args); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
	_ = nc.Flush()
	if m, err := sub.NextMsg(200 * time.Millisecond); err == nil {
		t.Fatalf("a refused open published %s", m.Subject)
	}

	var out strings.Builder
	if err := runArtifactCommand(&out, pub, "pane-1", root, []string{"open", "chart.html"}); err != nil {
		t.Fatalf("open: %v (%s)", err, out.String())
	}
	m, err := sub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatalf("no artifact.open published: %v", err)
	}
	if m.Subject != msg.T("pane", "pane-1", "artifact", "open") {
		t.Errorf("subject = %q", m.Subject)
	}
	var env msg.NATSEnvelope
	if err := json.Unmarshal(m.Data, &env); err != nil || env.TypeTag != msg.TagArtifactOpen {
		t.Fatalf("envelope = %+v err=%v", env, err)
	}
	var note msg.MsgArtifactOpen
	if err := json.Unmarshal(env.Payload, &note); err != nil || note.PaneID != "pane-1" || note.Name != "chart.html" {
		t.Fatalf("payload = %+v err=%v", note, err)
	}
}

func TestArtifactListCommand(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "a.html", []byte("aaa"))
	var out strings.Builder
	if err := runArtifactCommand(&out, nil, "pane-1", root, []string{"list", "--json"}); err != nil {
		t.Fatalf("list: %v", err)
	}
	var got struct {
		Artifacts []artifactEntry `json:"artifacts"`
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil || len(got.Artifacts) != 1 || got.Artifacts[0].Name != "a.html" || got.Artifacts[0].Size != 3 {
		t.Fatalf("list --json = %s (%v)", out.String(), err)
	}
	out.Reset()
	if err := runArtifactCommand(&out, nil, "pane-1", root, nil); err != nil || !strings.Contains(out.String(), "a.html") {
		t.Fatalf("default list: %v %q", err, out.String())
	}
}

// The ##artifact entry is in the table (dispatch + help).
func TestArtifactCommandRegistered(t *testing.T) {
	c, ok := ryshCommandIndex["artifact"]
	if !ok || c.run == nil || len(c.help) == 0 {
		t.Fatalf("##artifact missing from ryshCommands: %+v", c)
	}
}

// --- share relay ops (C4, I-6): artifact + artifact_list on the .fs subject ---

func artifactShareResponder(t *testing.T, nc *nats.Conn, root string, allow bool) string {
	t.Helper()
	u := &UpstreamShareActor{sharedRootFolder: root, remoteNC: nc}
	u.restrictions.AllowFileBrowse = allow
	subject := "test.share.fs"
	if _, err := nc.Subscribe(subject, func(m *nats.Msg) { u.handleFileBrowseRequest(m) }); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	return subject
}

func shareRequest(t *testing.T, nc *nats.Conn, subject string, req map[string]any) map[string]any {
	t.Helper()
	data, _ := json.Marshal(req)
	reply, err := nc.Request(subject, data, 5*time.Second)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(reply.Data, &got); err != nil {
		t.Fatalf("reply %q: %v", reply.Data, err)
	}
	return got
}

func TestShareArtifactOps(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "r.html", []byte("<b>r</b>"))
	nc := artifactTestNATS(t, 0)
	subject := artifactShareResponder(t, nc, root, true)

	got := shareRequest(t, nc, subject, map[string]any{"op": "artifact", "name": "r.html", "target_pane_id": "p1"})
	if got["name"] != "r.html" || got["size"] != float64(8) || got["html"] != "<b>r</b>" {
		t.Fatalf("artifact reply = %v", got)
	}
	got = shareRequest(t, nc, subject, map[string]any{"op": "artifact_list", "target_pane_id": "p1"})
	list, _ := got["artifacts"].([]any)
	if len(list) != 1 || list[0].(map[string]any)["name"] != "r.html" || list[0].(map[string]any)["mtime"] == nil {
		t.Fatalf("artifact_list reply = %v", got)
	}
	got = shareRequest(t, nc, subject, map[string]any{"op": "artifact", "name": "../r.html", "target_pane_id": "p1"})
	if got["error"] != "invalid_name" || got["html"] != nil {
		t.Fatalf("bad name reply = %v", got)
	}
}

func TestShareArtifactOpsDisabled(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "r.html", []byte("<b>r</b>"))
	nc := artifactTestNATS(t, 0)
	subject := artifactShareResponder(t, nc, root, false)
	for _, op := range []string{"artifact", "artifact_list"} {
		got := shareRequest(t, nc, subject, map[string]any{"op": op, "name": "r.html", "target_pane_id": "p1"})
		if got["error"] != "disabled" || got["html"] != nil || got["artifacts"] != nil {
			t.Errorf("%s with AllowFileBrowse=false = %v, want disabled", op, got)
		}
	}
}

// A reply over the NATS cap is an error, never truncated.
func TestShareArtifactOverNATSCap(t *testing.T) {
	root := artifactTestRoot(t)
	writeArtifact(t, root, "big.html", bytes.Repeat([]byte("a"), 128*1024))
	nc := artifactTestNATS(t, 64*1024)
	subject := artifactShareResponder(t, nc, root, true)
	got := shareRequest(t, nc, subject, map[string]any{"op": "artifact", "name": "big.html", "target_pane_id": "p1"})
	if got["error"] != "too_large" || got["html"] != nil {
		t.Fatalf("over-cap reply = %v", got)
	}
}
