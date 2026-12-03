// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
)

// HF-2h (security-lead ledger 500): email_attach is a contact agent's tool, so
// it reads only inside the workspace, as the contact-sandboxed bash does. A
// host path, a ../ escape or a symlink out of the workspace never reaches a
// draft; with no workspace it attaches nothing.
func TestContactEmailAttachStaysInTheWorkspace(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(root, "ws")
	host := filepath.Join(root, "home")
	for _, d := range []string{filepath.Join(ws, "sub"), host} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(host, "id_ed25519")
	if err := os.WriteFile(secret, []byte("hf2h-host-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "sub", "report.txt"), []byte("hf2h-report"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(ws, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(host, filepath.Join(ws, "dirlink")); err != nil {
		t.Fatal(err)
	}

	attach := func(tool *EmailAttachTool, path string) (*ToolOutput, *channels.Draft) {
		t.Helper()
		id := tool.drafts.Create("email", "a@example.com", "s", "b", "")
		params, _ := json.Marshal(EmailAttachParams{DraftID: id, FilePath: path})
		out, err := tool.Execute(context.Background(), params)
		if err != nil {
			t.Fatalf("Execute(%q): %v", path, err)
		}
		d, _ := tool.drafts.Get(id)
		return out, d
	}
	tool := NewEmailAttachTool(channels.NewDraftStore(), ws)
	for name, path := range map[string]string{
		"host absolute path":   secret,
		"../ escape":           filepath.Join(ws, "..", "home", "id_ed25519"),
		"relative ../ escape":  "../home/id_ed25519",
		"symlink out":          filepath.Join(ws, "link"),
		"dir symlink out":      filepath.Join(ws, "dirlink", "id_ed25519"),
		"the workspace itself": ws,
	} {
		out, d := attach(tool, path)
		if out.ErrorKind != ErrKindPermissionDenied {
			t.Errorf("%s: ErrorKind = %q (%s), want %q", name, out.ErrorKind, out.Error, ErrKindPermissionDenied)
		}
		if len(d.Attachments) != 0 || strings.Contains(out.Content+out.Error, "hf2h-host-secret") {
			t.Errorf("%s: the host file reached the draft", name)
		}
	}
	for _, path := range []string{filepath.Join(ws, "sub", "report.txt"), "sub/report.txt"} {
		out, d := attach(tool, path)
		if out.Error != "" || len(d.Attachments) != 1 || string(d.Attachments[0].Data) != "hf2h-report" {
			t.Errorf("workspace file %q: %s, attachments %d", path, out.Error, len(d.Attachments))
		}
	}
	t.Chdir(root) // so the relative "ws" names a real workspace dir
	for _, bad := range []string{"", "ws"} {
		out, d := attach(NewEmailAttachTool(channels.NewDraftStore(), bad), "sub/report.txt")
		if out.ErrorKind != ErrKindPermissionDenied || len(d.Attachments) != 0 {
			t.Errorf("workspace %q: attached without a usable workspace (%s)", bad, out.Error)
		}
	}
}
