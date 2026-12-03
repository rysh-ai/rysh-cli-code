// SPDX-License-Identifier: Apache-2.0

package actors

// E7-ART: HTML artifacts an agent writes into its pane's workspace
// (design out/e7-art-design.md; security-lead ledger 488, I-5).
//
// An agent writes <pane root>/.rysh/artifacts/<name>.html. This file is the ONE
// reader every surface uses — `##artifact list|open`, the embedded web UI's
// GET /api/panes/:id/artifacts[/:name] (via WebArtifactRead, injected into
// web.Server because web cannot import actors), and the share relay's
// artifact / artifact_list ops (file_browse.go). The checks, in order:
//
//   - the name matches ^[a-z0-9][a-z0-9._-]{0,79}\.html$ — never a path;
//   - the dir and the file resolve through the pane root with
//     resolveSandboxedPath (lexical check, EvalSymlinks, re-check,
//     policy.CheckFS on both forms);
//   - a symlinked .rysh/artifacts dir or a symlinked artifact is refused;
//   - the file is Lstat'ed regular, opened with O_NOFOLLOW where the platform
//     has it, and the open handle is re-checked to be that same regular file
//     (os.SameFile — the Windows guard, like cmd/rysh/connect_file.go);
//   - at most artifactMaxSize bytes: cap+1 are read and an over-cap file is
//     refused, never truncated.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	// artifactMaxSize is the largest artifact served (5 MiB).
	artifactMaxSize = 5 * 1024 * 1024
	// artifactDirRel is the artifacts dir, relative to the pane root.
	artifactDirRel = ".rysh/artifacts"
)

// artifactNamePattern: the file name including ".html". No slash, no leading
// dot or dash, lower case only, at most 80 characters before ".html".
var artifactNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}\.html$`)

// artifactEntry is one row of a list.
type artifactEntry struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	MTime string `json:"mtime"` // RFC 3339, UTC
}

// artifactDoc is one artifact read in full.
type artifactDoc struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	HTML string `json:"html"`
}

func validArtifactName(name string) bool { return artifactNamePattern.MatchString(name) }

// artifactDir resolves <root>/.rysh/artifacts through the sandbox and refuses
// a symlinked dir. exists is false (and code "") when there is no dir yet.
func artifactDir(root string) (dir string, exists bool, code, message string) {
	realRoot, err := canonicalize(root)
	if err != nil {
		return "", false, "io_error", "pane root is unavailable"
	}
	lexical := filepath.Join(realRoot, filepath.FromSlash(artifactDirRel))
	st, err := os.Lstat(lexical)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, "", ""
	}
	if err != nil {
		return "", false, "io_error", "artifacts dir is unreadable"
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return "", false, "denied", "the artifacts dir is a symlink"
	}
	if !st.IsDir() {
		return "", false, "denied", "the artifacts dir is not a directory"
	}
	abs, _, code, message := resolveSandboxedPath(realRoot, artifactDirRel, false)
	if code != "" {
		return "", false, code, message
	}
	return abs, true, "", ""
}

// readArtifact reads one artifact; code is "" on success, else one of
// invalid_name, not_found, denied, too_large, io_error.
func readArtifact(root, name string) (artifactDoc, string, string) {
	if !validArtifactName(name) {
		return artifactDoc{}, "invalid_name", "artifact names are [a-z0-9][a-z0-9._-]{0,79}.html"
	}
	dir, exists, code, message := artifactDir(root)
	if code != "" {
		return artifactDoc{}, code, message
	}
	if !exists {
		return artifactDoc{}, "not_found", "no such artifact"
	}
	// The policy check (lexical + resolved) for the file itself.
	if _, _, code, message := resolveSandboxedPath(root, artifactDirRel+"/"+name, false); code != "" {
		return artifactDoc{}, code, message
	}
	data, size, code, message := readArtifactFile(filepath.Join(dir, name))
	if code != "" {
		return artifactDoc{}, code, message
	}
	return artifactDoc{Name: name, Size: size, HTML: string(data)}, "", ""
}

// readArtifactFile is the no-follow, regular-only, capped read of one file.
func readArtifactFile(p string) ([]byte, int64, string, string) {
	st, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, "not_found", "no such artifact"
	}
	if err != nil {
		return nil, 0, "io_error", "artifact is unreadable"
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return nil, 0, "denied", "the artifact is a symlink"
	}
	if !st.Mode().IsRegular() {
		return nil, 0, "denied", "the artifact is not a regular file"
	}
	if st.Size() > artifactMaxSize {
		return nil, 0, "too_large", fmt.Sprintf("artifact is larger than %d bytes", artifactMaxSize)
	}
	f, err := os.OpenFile(p, os.O_RDONLY|artifactNoFollow, 0)
	if err != nil {
		return nil, 0, "denied", "the artifact could not be opened safely"
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil || !fst.Mode().IsRegular() || !os.SameFile(st, fst) {
		return nil, 0, "denied", "the artifact changed while it was read"
	}
	data, err := io.ReadAll(io.LimitReader(f, artifactMaxSize+1))
	if err != nil {
		return nil, 0, "io_error", "artifact is unreadable"
	}
	if len(data) > artifactMaxSize {
		return nil, 0, "too_large", fmt.Sprintf("artifact is larger than %d bytes", artifactMaxSize)
	}
	return data, int64(len(data)), "", ""
}

// listArtifacts lists the regular, name-valid, policy-visible artifacts,
// sorted by name. No artifacts dir is an empty list.
func listArtifacts(root string) ([]artifactEntry, string, string) {
	dir, exists, code, message := artifactDir(root)
	if code != "" {
		return nil, code, message
	}
	out := []artifactEntry{}
	if !exists {
		return out, "", ""
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, "io_error", "artifacts dir is unreadable"
	}
	for _, e := range ents {
		name := e.Name()
		if !validArtifactName(name) || !e.Type().IsRegular() {
			continue
		}
		p := filepath.Join(dir, name)
		// The policy check (lexical + resolved): a denied artifact is hidden.
		if _, _, code, _ := resolveSandboxedPath(root, artifactDirRel+"/"+name, false); code != "" {
			continue
		}
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		out = append(out, artifactEntry{Name: name, Size: st.Size(), MTime: st.ModTime().UTC().Format(time.RFC3339Nano)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, "", ""
}

// marshalArtifactJSON encodes v without HTML escaping (the html field would
// otherwise grow six-fold on every <, > and &; it is JSON either way, and the
// viewer puts it only into srcdoc). No trailing newline.
func marshalArtifactJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// ---------------------------------------------------------------------------
// ##artifact
// ---------------------------------------------------------------------------

// handleArtifactCommand runs ##artifact for the pane it was typed in.
func (w *WorkspaceActor) handleArtifactCommand(out *strings.Builder, paneID string, args []string) error {
	if strings.TrimSpace(paneID) == "" {
		fmt.Fprint(out, "artifact: no active pane\n")
		return errors.New("artifact: no active pane")
	}
	if len(args) > 0 {
		switch args[0] {
		case "publish", "unpublish", "published", "comments":
			// CW-N1: the share half. A send goes through the courier, which asks
			// the workspace for a snapshot, so it runs off the mailbox.
			share := w.ownPaneShare(paneID)
			if args[0] == "comments" && len(args) > 1 && args[1] == "send" && share != "" {
				cfg, pub := w.cfg, w.pub
				go func() {
					var b strings.Builder
					_ = runArtifactShareCommand(context.Background(), &b, cfg, pub, artifactPublishes, paneID, share, args)
					if pub != nil {
						_ = pub.SendPaneRyshOutput(paneID, b.String())
					}
				}()
				fmt.Fprint(out, "[rysh] sending the queued comments to the agent\n")
				return nil
			}
			return runArtifactShareCommand(context.Background(), out, w.cfg, w.pub, artifactPublishes, paneID, share, args)
		}
	}
	root := ""
	if snap := w.paneSnapshotByID(paneID); snap != nil {
		root = artifactPaneRoot(*snap)
	}
	if root == "" {
		fmt.Fprint(out, "artifact: could not resolve the pane's working directory\n")
		return errors.New("artifact: no pane root")
	}
	return runArtifactCommand(out, w.pub, paneID, root, args)
}

// artifactPaneRoot is the pane root every artifact surface resolves against:
// the same resolution as the file browser (live cwd, then startup dir).
func artifactPaneRoot(p domain.PaneSnapshot) string {
	return resolvePaneRoot(p.ShellPID, p.StartupDir)
}

// runArtifactCommand is the handler body, free of the actor so it is tested
// against a real directory and a real bus.
func runArtifactCommand(out *strings.Builder, pub *msg.NATSPublisher, paneID, root string, args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "list", "ls":
	case "open":
		if len(args) != 2 {
			fmt.Fprint(out, "usage: ##artifact open <name>.html\n")
			return errors.New("artifact open: name required")
		}
		name := args[1]
		if !validArtifactName(name) {
			fmt.Fprint(out, "artifact: invalid name (use [a-z0-9][a-z0-9._-]{0,79}.html, no path)\n")
			return errors.New("artifact open: invalid name")
		}
		if _, code, m := readArtifact(root, name); code != "" {
			fmt.Fprintf(out, "artifact %s: %s (%s)\n", name, code, m)
			return fmt.Errorf("artifact open: %s", code)
		}
		if pub == nil {
			fmt.Fprint(out, "artifact: no bus\n")
			return errors.New("artifact open: no bus")
		}
		if err := pub.Send(msg.T("pane", paneID, "artifact", "open"), &msg.MsgArtifactOpen{PaneID: paneID, Name: name}); err != nil {
			fmt.Fprintf(out, "artifact: could not open %s: %v\n", name, err)
			return err
		}
		fmt.Fprintf(out, "[rysh] opened artifact %s\n", name)
		return nil
	default:
		fmt.Fprint(out, "usage: ##artifact [list [--json]] | open <name>.html | unpublish <name>.html | published | comments [send|drop] [<name>.html|all]\n")
		return fmt.Errorf("artifact: unknown subcommand %q", sub)
	}

	asJSON := false
	for _, a := range args[min(1, len(args)):] {
		if a == "--json" {
			asJSON = true
		}
	}
	list, code, m := listArtifacts(root)
	if code != "" {
		fmt.Fprintf(out, "artifact list: %s (%s)\n", code, m)
		return fmt.Errorf("artifact list: %s", code)
	}
	if asJSON {
		b, _ := json.Marshal(map[string]any{"artifacts": list})
		out.Write(b)
		return nil
	}
	if len(list) == 0 {
		fmt.Fprintf(out, "no artifacts in %s\n", artifactDirRel)
		return nil
	}
	for _, e := range list {
		fmt.Fprintf(out, "  %-40s %9d  %s\n", e.Name, e.Size, e.MTime)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Embedded web UI entry point (web.Server.SetArtifactReader)
// ---------------------------------------------------------------------------

// WebArtifactRead serves the web API: op "list" -> {artifacts:[…]}, op "read"
// -> {name,size,html}. The pane is looked up in the workspace snapshot.
func WebArtifactRead(pub *msg.NATSPublisher, op, paneID, name string) (any, string, string) {
	pane, ok := findWorkspacePane(pub, paneID)
	if !ok {
		return nil, "pane_not_found", "pane not found in workspace"
	}
	root := artifactPaneRoot(pane)
	if root == "" {
		return nil, "io_error", "could not resolve the pane root"
	}
	return artifactOp(root, op, name)
}

// artifactOp is the op switch shared by the web API and the share relay.
func artifactOp(root, op, name string) (any, string, string) {
	switch op {
	case "list":
		list, code, m := listArtifacts(root)
		if code != "" {
			return nil, code, m
		}
		return map[string]any{"artifacts": list}, "", ""
	case "read":
		doc, code, m := readArtifact(root, name)
		if code != "" {
			return nil, code, m
		}
		return doc, "", ""
	default:
		return nil, "io_error", "unknown op: " + op
	}
}

// webArtifactReader returns the closure injected into the embedded web server.
func (w *WorkspaceActor) webArtifactReader() func(op, paneID, name string) (any, string, string) {
	pub := w.pub
	return func(op, paneID, name string) (any, string, string) {
		return WebArtifactRead(pub, op, paneID, name)
	}
}
