// SPDX-License-Identifier: Apache-2.0

// Package boatmove plans moving an agent pane into a Boat sandbox (BP, "Run
// this pane in Boat"; contract root out/cli-core-bp-contract.md v2): what
// leaves the machine, shown before anything is sent, and the seed parts.
//
// What goes: the git-tracked files of the pane's repository plus untracked
// files that are not ignored, and the agent's session transcript. What never
// goes: secret-looking files, the project's .rysh/ state, .git (its config can
// hold credential URLs), symlinks that leave the tree, and any non-regular file.
package boatmove

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// MaxFile is the largest single file sent: a part (100 MiB compressed) must
// hold it even when gzip cannot shrink it.
const MaxFile = 96 << 20

// maxSeedBytes and maxSeedEntries are boat-api's totals for one seed, all
// parts together (contract A, rysh-server 3b29520d); vars so tests can lower
// them. The transcript counts as one entry and its bytes.
var (
	maxSeedBytes   int64 = 2 << 30
	maxSeedEntries       = 100000
)

var sessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Plan is what a move would send.
type Plan struct {
	Cwd       string
	Kind      string
	SessionID string
	// Files are paths relative to Cwd, in the order they are packed.
	Files []string
	Bytes int64
	// Refused names each path not sent, with why.
	Refused []string
	// Transcript is the local transcript file; it goes as TranscriptInSeed.
	Transcript      string
	TranscriptBytes int64
	// digest is what the plan's files were when it was built (Digest).
	digest string
}

// TranscriptInSeed is where the transcript sits in the seed; the server moves
// it into the agent's own store (contract B).
func TranscriptInSeed(sessionID string) string { return ".rysh-move/" + sessionID + ".jsonl" }

// secretDirs are path segments whose whole subtree stays on the machine,
// at any depth (case-insensitive): credential stores and rysh's own state.
var secretDirs = map[string]bool{".rysh": true, ".ssh": true, ".aws": true, ".gnupg": true, ".kube": true, ".docker": true, ".azure": true, ".config/gcloud": true}

// secretBases are exact file names (case-insensitive) that hold credentials.
var secretBases = map[string]bool{
	".env": true, ".envrc": true, ".netrc": true, ".npmrc": true, ".pypirc": true, ".git-credentials": true,
	"credentials.json": true, "credentials": true, ".htpasswd": true, "service-account.json": true,
}

// secretExts are file extensions (case-insensitive) that hold keys or state.
var secretExts = []string{".pem", ".key", ".p12", ".pfx", ".ppk", ".jks", ".keystore", ".kdbx", ".env", ".tfstate", ".tfstate.backup", ".ovpn", ".secret", ".secrets"}

// sourceExts are code and docs: a file NAMED like credentials there is code
// about them, not them.
var sourceExts = []string{".go", ".ts", ".tsx", ".js", ".jsx", ".py", ".rb", ".rs", ".java", ".kt", ".swift", ".c", ".h", ".cc", ".cpp", ".cs", ".php", ".md", ".rst", ".txt.md"}

// refused reports whether a repository path looks like it holds a secret.
func refused(rel string) bool {
	low := strings.ToLower(filepath.ToSlash(rel))
	segs := strings.Split(low, "/")
	for i, seg := range segs[:len(segs)-1] {
		if secretDirs[seg] || (i+1 < len(segs) && secretDirs[seg+"/"+segs[i+1]]) {
			return true
		}
	}
	base := segs[len(segs)-1]
	switch {
	case secretBases[base], strings.HasPrefix(base, ".env."),
		strings.HasPrefix(base, "id_rsa"), strings.HasPrefix(base, "id_ed25519"), strings.HasPrefix(base, "id_ecdsa"), strings.HasPrefix(base, "id_dsa"):
		return true
	}
	for _, e := range secretExts {
		if strings.HasSuffix(base, e) {
			return true
		}
	}
	stem := strings.TrimSuffix(base, path.Ext(base))
	if stem == "secrets" || stem == "secret" {
		return true // secrets.yaml, secrets.yml, secrets.json, secret.toml …
	}
	if strings.Contains(base, "credential") {
		for _, e := range sourceExts {
			if strings.HasSuffix(base, e) {
				return false
			}
		}
		return true
	}
	return false
}

// Build plans a move of an agent pane whose repository is cwd. claudeProjects
// is claude's projects directory, searched by session id (the file name is
// unambiguous; its folder naming is claude's own and is not guessed).
func Build(cwd, kind, sessionID, claudeProjects string) (Plan, error) {
	if kind != "claude" {
		// codex keeps its sessions elsewhere; it joins when its store is known.
		return Plan{}, fmt.Errorf("only a claude pane can move for now (this pane runs %q)", kind)
	}
	if !sessionIDRe.MatchString(sessionID) {
		return Plan{}, errors.New("the pane's session id is not a valid id")
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return Plan{}, err
	}
	// DM-1: the tree a move sends sits in a repository whose top is neither
	// the home directory nor the filesystem root.
	if _, _, err := worktreeOf(abs); err != nil {
		return Plan{}, err
	}
	p := Plan{Cwd: abs, Kind: kind, SessionID: sessionID}

	if p.Transcript, p.TranscriptBytes, err = findTranscript(claudeProjects, sessionID); err != nil {
		return Plan{}, err
	}
	if p.Files, p.Refused, p.Bytes, err = listTree(abs); err != nil {
		return Plan{}, err
	}
	// The server's totals for one seed (all parts): refuse here, before any
	// upload, rather than a 413 half way through the move.
	if err := checkTotals(p.Bytes+p.TranscriptBytes, len(p.Files)+1, "this tree"); err != nil {
		return Plan{}, err
	}
	p.digest = p.computeDigest()
	return p, nil
}

// findTranscript finds a claude session's transcript by its id.
func findTranscript(claudeProjects, sessionID string) (string, int64, error) {
	matches, _ := filepath.Glob(filepath.Join(claudeProjects, "*", sessionID+".jsonl"))
	if len(matches) != 1 {
		return "", 0, fmt.Errorf("the session's transcript was not found (%d matches)", len(matches))
	}
	fi, err := os.Lstat(matches[0])
	if err != nil || !fi.Mode().IsRegular() {
		return "", 0, errors.New("the session's transcript is not a regular file")
	}
	if fi.Size() > MaxFile {
		return "", 0, fmt.Errorf("the session's transcript is larger than %d MiB", MaxFile>>20)
	}
	return matches[0], fi.Size(), nil
}

// checkTotals refuses what is over the server's totals for one seed.
func checkTotals(bytes int64, entries int, what string) error {
	if bytes > maxSeedBytes {
		return fmt.Errorf("%s is %s, more than the %s Boat takes in one move; ignore what it does not need (.gitignore) and try again", what, size(bytes), size(maxSeedBytes))
	}
	if entries > maxSeedEntries {
		return fmt.Errorf("%s has %d files, more than the %d Boat takes in one move; ignore what it does not need (.gitignore) and try again", what, entries, maxSeedEntries)
	}
	return nil
}

// listTree lists what a move sends from the repository at abs: the files in
// pack order, the refusals with why, and the files' bytes.
func listTree(abs string) (files, refusedPaths []string, total int64, err error) {
	// safegit (GT-1): a repository's own .git/config could name a command for
	// git to run on this listing (core.fsmonitor, hooks, a pager); all off.
	cmd := safegit.Command(context.Background(), "-C", abs, "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Env = safegit.Environ(append(os.Environ(), "GIT_OPTIONAL_LOCKS=0"))
	out, err := cmd.Output()
	if err != nil {
		return nil, nil, 0, fmt.Errorf("%s is not a git repository (a move sends the repository's files)", abs)
	}
	seen := map[string]bool{}
	rysh := false
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel == "" || seen[rel] {
			continue
		}
		seen[rel] = true
		switch {
		case rel == ".rysh" || strings.HasPrefix(rel, ".rysh/"):
			rysh = true
			continue
		case refused(rel):
			refusedPaths = append(refusedPaths, rel+" (looks like a secret or a credential store)")
			continue
		}
		full := filepath.Join(abs, filepath.FromSlash(rel))
		fi, err := os.Lstat(full)
		if err != nil {
			continue // listed but gone (a deleted tracked file)
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := os.Readlink(full)
			if err != nil || filepath.IsAbs(target) || !inTree(rel, target) {
				refusedPaths = append(refusedPaths, rel+" (a symlink that leaves the repository)")
				continue
			}
		case !fi.Mode().IsRegular():
			refusedPaths = append(refusedPaths, rel+" (not a regular file)")
			continue
		case fi.Size() > MaxFile:
			refusedPaths = append(refusedPaths, fmt.Sprintf("%s (larger than %d MiB)", rel, MaxFile>>20))
			continue
		default:
			total += fi.Size()
		}
		files = append(files, rel)
	}
	if rysh {
		refusedPaths = append(refusedPaths, ".rysh/ (rysh's own state for this workspace)")
	}
	sort.Strings(files)
	return files, refusedPaths, total, nil
}

// inTree reports whether a relative symlink target, resolved from the link's
// directory, stays inside the repository.
func inTree(rel, target string) bool {
	joined := path.Clean(path.Join(path.Dir(rel), filepath.ToSlash(target)))
	return joined != ".." && !strings.HasPrefix(joined, "../")
}

// previewCap is how many paths the preview lists before it counts the rest.
const previewCap = 200

// Preview is what the user is shown before consenting: every path that
// leaves (up to previewCap, then a count), the refusals, the whole-transcript
// warning and the plan's digest, which --yes must repeat. Never any content.
func (p Plan) Preview() []string {
	lines := []string{
		fmt.Sprintf("from %s: %d files, %s (git-tracked + untracked not ignored; .git is not sent)", p.Cwd, len(p.Files), size(p.Bytes)),
	}
	for i, f := range p.Files {
		if i == previewCap {
			lines = append(lines, fmt.Sprintf("  … and %d more", len(p.Files)-previewCap))
			break
		}
		lines = append(lines, "  "+f)
	}
	lines = append(lines,
		fmt.Sprintf("the WHOLE %s session transcript (%s): everything the agent read or printed goes with it, file contents and command output included", p.Kind, size(p.TranscriptBytes)))
	if len(p.Refused) > 0 {
		lines = append(lines, fmt.Sprintf("not sent (%d):", len(p.Refused)))
		for _, r := range p.Refused {
			lines = append(lines, "  "+r)
		}
	}
	lines = append(lines, "plan "+p.Digest())
	return lines
}

// Digest identifies exactly what this plan sends: each file's path, size and
// modification time, and the transcript's. A move runs only with the digest
// the user was shown, so nothing changed or added since the preview goes.
func (p Plan) Digest() string { return p.digest }

// Changed reports whether a file or the transcript of the plan changed since
// it was built.
func (p Plan) Changed() bool { return p.computeDigest() != p.digest }

// computeDigest reads the planned files' state now; Build stores it.
func (p Plan) computeDigest() string {
	h := sha256.New()
	for _, f := range p.Files {
		hashStat(h, f, filepath.Join(p.Cwd, filepath.FromSlash(f)))
	}
	hashStat(h, TranscriptInSeed(p.SessionID), p.Transcript)
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// hashStat adds a file's name, size, modification time and mode to h.
func hashStat(h io.Writer, name, full string) {
	fi, err := os.Lstat(full)
	if err != nil {
		fmt.Fprintf(h, "%s\x00missing\x00", name)
		return
	}
	fmt.Fprintf(h, "%s\x00%d\x00%d\x00%o\x00", name, fi.Size(), fi.ModTime().UnixNano(), fi.Mode())
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// WriteParts packs the plan into gzip'd tars of at most budget uncompressed
// file bytes each (a file is never split; one larger than the budget is a
// part of its own) and hands each to emit in order. The transcript goes last,
// at TranscriptInSeed.
func (p Plan) WriteParts(budget int64, emit func(part int, r io.Reader) error) error {
	entries := treeEntries(p.Cwd, p.Files)
	entries = append(entries, entry{"", p.Transcript, TranscriptInSeed(p.SessionID)})
	return writeParts(entries, budget, emit)
}

// entry is one file of a seed: its path in the tree (empty for a transcript),
// where it is on this machine, and its name in the seed.
type entry struct{ rel, full, name string }

func treeEntries(dir string, files []string) []entry {
	var entries []entry
	for _, rel := range files {
		entries = append(entries, entry{rel, filepath.Join(dir, filepath.FromSlash(rel)), rel})
	}
	return entries
}

func writeParts(entries []entry, budget int64, emit func(part int, r io.Reader) error) error {
	part := 0
	var buf bytes.Buffer
	var zw *gzip.Writer
	var tw *tar.Writer
	var used int64
	open := func() {
		buf.Reset()
		zw = gzip.NewWriter(&buf)
		tw = tar.NewWriter(zw)
		used = 0
	}
	flush := func() error {
		if err := tw.Close(); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		if err := emit(part, bytes.NewReader(buf.Bytes())); err != nil {
			return err
		}
		part++
		return nil
	}
	open()
	for _, e := range entries {
		fi, err := os.Lstat(e.full)
		if err != nil {
			return fmt.Errorf("%s: %w", e.name, err)
		}
		if used > 0 && used+fi.Size() > budget {
			if err := flush(); err != nil {
				return err
			}
			open()
		}
		h := &tar.Header{Name: e.name, Mode: 0o644, ModTime: fi.ModTime(), Format: tar.FormatPAX}
		if fi.Mode()&fs.ModeSymlink != 0 {
			target, err := os.Readlink(e.full)
			if err != nil || filepath.IsAbs(target) || !inTree(e.rel, target) {
				return fmt.Errorf("%s: a symlink that leaves the repository", e.name)
			}
			h.Typeflag, h.Linkname = tar.TypeSymlink, filepath.ToSlash(target)
			if err := tw.WriteHeader(h); err != nil {
				return err
			}
			continue
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s: not a regular file", e.name)
		}
		if fi.Mode()&0o111 != 0 {
			h.Mode = 0o755
		}
		h.Typeflag, h.Size = tar.TypeReg, fi.Size()
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		f, err := openNoFollow(e.full)
		if err != nil {
			return fmt.Errorf("%s: %w", e.name, err)
		}
		if ofi, err := f.Stat(); err != nil || !ofi.Mode().IsRegular() || ofi.Size() != fi.Size() {
			f.Close()
			return fmt.Errorf("%s changed while it was packed", e.name)
		}
		n, err := io.Copy(tw, io.LimitReader(f, fi.Size()))
		f.Close()
		if err != nil {
			return err
		}
		if n != fi.Size() {
			return fmt.Errorf("%s changed while it was packed", e.name)
		}
		used += n
	}
	return flush()
}
