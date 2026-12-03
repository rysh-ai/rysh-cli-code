// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
)

// EmailAttachTool adds a file attachment to an existing email draft.
//
// Its caller is a contact-driven agent (HF-2h, security-lead ledger 500), so
// it reads only inside the workspace, the reach the contact-sandboxed bash
// has: never a host file, a ../ escape or a symlink out of the workspace.
type EmailAttachTool struct {
	drafts    *channels.DraftStore
	workspace string
}

// EmailAttachParams holds the parameters for the email_attach tool.
type EmailAttachParams struct {
	DraftID  string `json:"draft_id"`
	FilePath string `json:"file_path"`
}

// NewEmailAttachTool creates a new EmailAttachTool that attaches files from
// the absolute workspace dir only. Without one it attaches nothing.
func NewEmailAttachTool(drafts *channels.DraftStore, workspace string) *EmailAttachTool {
	return &EmailAttachTool{drafts: drafts, workspace: workspace}
}

// Spec returns the tool specification.
func (t *EmailAttachTool) Spec() ToolSpec {
	schema := json.RawMessage(`{
  "type": "object",
  "properties": {
    "draft_id": {"type": "string", "description": "ID of the draft to attach the file to"},
    "file_path": {"type": "string", "description": "Path of the workspace file to attach (absolute, or relative to the workspace)"}
  },
  "required": ["draft_id", "file_path"]
}`)
	return ToolSpec{
		Name:             "email_attach",
		Description:      "Add a file attachment to an existing email draft. The file is read and embedded in the draft.",
		Parameters:       schema,
		RequiresApproval: false,
	}
}

// RequiresApproval returns false — attaching a file does not send anything.
func (t *EmailAttachTool) RequiresApproval(_ json.RawMessage) bool { return false }

// Execute reads a file and attaches it to an existing draft.
func (t *EmailAttachTool) Execute(ctx context.Context, params json.RawMessage) (*ToolOutput, error) {
	var p EmailAttachParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, fmt.Errorf("invalid email_attach params: %w", err)
	}
	if p.DraftID == "" || p.FilePath == "" {
		return ErrOutput(ErrKindValidation, "draft_id and file_path are required"), nil
	}

	data, refusal := t.readInWorkspace(p.FilePath)
	if refusal != nil {
		return refusal, nil
	}

	filename := filepath.Base(p.FilePath)
	contentType := mime.TypeByExtension(filepath.Ext(p.FilePath))
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	att := channels.Attachment{
		Filename:    filename,
		ContentType: contentType,
		Data:        data,
	}

	if err := t.drafts.AddAttachment(p.DraftID, att); err != nil {
		return ErrOutput(ErrKindInternal, err.Error()), nil
	}

	return &ToolOutput{
		Content: fmt.Sprintf("Attached %q (%s, %d bytes) to %s.", filename, contentType, len(data), p.DraftID),
		Metadata: map[string]string{
			"filename": filename,
			"size":     fmt.Sprintf("%d", len(data)),
		},
	}, nil
}

// readInWorkspace reads path from inside the workspace. os.OpenInRoot refuses
// any component, symlinks included, that leaves the workspace, so there is no
// check-then-read window for a link swapped in by the sandboxed bash.
func (t *EmailAttachTool) readInWorkspace(path string) ([]byte, *ToolOutput) {
	refuse := func(why string) ([]byte, *ToolOutput) {
		return nil, ErrOutputf(ErrKindPermissionDenied, "email_attach: %s; only workspace files can be attached", why)
	}
	if t.workspace == "" || !filepath.IsAbs(t.workspace) {
		return refuse("no workspace")
	}
	rel := path
	if filepath.IsAbs(path) {
		rel = ""
		roots := []string{t.workspace}
		if real, err := filepath.EvalSymlinks(t.workspace); err == nil {
			roots = append(roots, real)
		}
		for _, root := range roots {
			if r, err := filepath.Rel(root, filepath.Clean(path)); err == nil && filepath.IsLocal(r) {
				rel = r
				break
			}
		}
	}
	if !filepath.IsLocal(rel) {
		return refuse(fmt.Sprintf("%q is outside the workspace", path))
	}
	f, err := os.OpenInRoot(t.workspace, rel)
	if err != nil {
		return refuse(fmt.Sprintf("cannot open %q in the workspace", path))
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return refuse(fmt.Sprintf("%q is not a regular file", path))
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, ErrOutputf(ErrKindInternal, "read file failed: %v", err)
	}
	return data, nil
}
