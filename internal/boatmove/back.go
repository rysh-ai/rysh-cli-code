// SPDX-License-Identifier: Apache-2.0

package boatmove

// PANE-HANDOFF (rysh-0.2.30): the way back. A pane moved to Boat (BP) comes
// back to this machine, or to another one, with its conversation: the
// sandbox's work tree and the session transcript are packed in the sandbox
// (PackScript), pulled in parts, unpacked here (Unpack), checked against what
// the move sent (Manifest, PlanBack) and only then written (Apply,
// PlaceTranscript).
//
// Two rules hold the whole way: a session never forks (the local transcript
// must be the one the move sent, and the sandbox's must continue it), and
// nothing the move would refuse to send is ever written here (secret-looking
// paths, .rysh/, .git/, symlinks that leave the tree, non-regular files).
// The sandbox is the untrusted side (security-lead-rysh-code, F0 asks): its
// paths are refused, never cleaned; its writes land through os.Root, so a
// link swapped in after the plan is never written through; its sizes are
// capped; and its transcript lines are cut to known kinds and keys, so no
// setting, grant or queued prompt of the sandbox's session acts here.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// Manifest is what a move leaves on this machine for the way back: the
// sent files' hashes and the transcript's, never any content.
type Manifest struct {
	SessionID  string `json:"session_id"`
	Cwd        string `json:"cwd"`
	Sandbox    string `json:"sandbox"`
	RemotePane string `json:"remote_pane"`
	// Files maps each sent path to "sha256:<hex>" (a file) or "link:<target>"
	// (an in-tree symlink).
	Files            map[string]string `json:"files"`
	Transcript       string            `json:"transcript"`
	TranscriptSHA256 string            `json:"transcript_sha256"`
	TranscriptBytes  int64             `json:"transcript_bytes"`
}

// Manifest hashes what the plan sends.
func (p Plan) Manifest() (Manifest, error) {
	m := Manifest{SessionID: p.SessionID, Cwd: p.Cwd, Transcript: p.Transcript, Files: map[string]string{}}
	for _, rel := range p.Files {
		mark, err := fileMark(filepath.Join(p.Cwd, filepath.FromSlash(rel)))
		if err != nil {
			return Manifest{}, fmt.Errorf("%s: %w", rel, err)
		}
		m.Files[rel] = mark
	}
	b, err := os.ReadFile(p.Transcript)
	if err != nil {
		return Manifest{}, fmt.Errorf("the session's transcript: %w", err)
	}
	m.TranscriptSHA256, m.TranscriptBytes = sha256Mark(b), int64(len(b))
	return m, nil
}

func sha256Mark(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// fileMark is a path's manifest value: a file's sha256 or an in-tree link's
// target; "" when nothing is there.
func fileMark(full string) (string, error) {
	fi, err := os.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		t, err := os.Readlink(full)
		if err != nil {
			return "", err
		}
		return "link:" + filepath.ToSlash(t), nil
	}
	if !fi.Mode().IsRegular() {
		return "other:" + fi.Mode().Type().String(), nil
	}
	f, err := openNoFollow(full)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// sandboxIDRe mirrors internal/hosted's run id rule.
var sandboxIDRe = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

func manifestPath(dir, sandbox string) (string, error) {
	if !sandboxIDRe.MatchString(sandbox) {
		return "", fmt.Errorf("sandbox id %q is not valid", sandbox)
	}
	return filepath.Join(dir, sandbox+".json"), nil
}

// SaveManifest keeps m owner-only under dir, named by its sandbox.
func SaveManifest(dir string, m Manifest) error {
	p, err := manifestPath(dir, m.Sandbox)
	if err != nil {
		return err
	}
	if err := privfile.MkdirAll(dir); err != nil {
		return err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return privfile.WriteFile(p, b)
}

// LoadManifest reads the manifest a move to sandbox left under dir.
func LoadManifest(dir, sandbox string) (Manifest, error) {
	p, err := manifestPath(dir, sandbox)
	if err != nil {
		return Manifest{}, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("the move's record %s: %w", p, err)
	}
	if m.Sandbox != sandbox || !sessionIDRe.MatchString(m.SessionID) || m.Files == nil {
		return Manifest{}, fmt.Errorf("the move's record %s is not for sandbox %s", p, sandbox)
	}
	return m, nil
}

// RemoveManifest drops the record of a move that came back.
func RemoveManifest(dir, sandbox string) error {
	p, err := manifestPath(dir, sandbox)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// maxBackFile, maxBackBytes and maxBackEntries cap what a way back unpacks:
// one tree file, and the whole archive (the move's own totals); vars so tests
// can lower them.
var (
	maxBackFile    int64 = MaxFile
	maxBackBytes         = maxSeedBytes
	maxBackEntries       = maxSeedEntries
)

// BackTranscriptMember is the transcript's name in the way-back archive; the
// work tree's files are under BackTreePrefix.
const (
	BackTranscriptMember = "transcript.jsonl"
	BackTreePrefix       = "work/"
)

// PackScript packs a sandbox for the way back. Run as
// `sh -c PackScript sh <part bytes>` with the session id (or an empty line:
// the only session there) on stdin, so no caller text is in an argv. <home>
// is the sandbox user's own $HOME: /home/user in a Firecracker Boat guest,
// /home/rysh in a Docker runner. It snapshots the transcript, tars
// <home>/work (without the seed's .rysh-move/ and the guest session's .rysh/,
// whose logs change while tar reads them; the way back never takes either)
// and the snapshot, splits the archive into <home>/.rysh-back/part.* and
// prints "home <home>", "session <id>", one "part <name> <sha256>" per part
// and "transcript <bytes> <sha256>" (the snapshot's).
const PackScript = `set -eu
umask 077
IFS= read -r sid || true
home=${HOME:-}
case $home in /?*) ;; *) echo "the sandbox user has no home" >&2; exit 2 ;; esac
n=$1
case $n in ''|*[!0-9]*) echo "part size: not a number" >&2; exit 2 ;; esac
work=$(realpath -- "$home/work")
proj=$home/.claude/projects/$(printf %s "$work" | tr -c 'A-Za-z0-9' '-')
if [ -z "$sid" ]; then
  set -- "$proj"/*.jsonl
  if [ "$#" != 1 ] || [ ! -f "$1" ]; then echo "not exactly one session in the sandbox" >&2; exit 4; fi
  sid=${1##*/}
  sid=${sid%.jsonl}
fi
case $sid in ''|*[!0-9a-fA-F-]*) echo "session id: not valid" >&2; exit 2 ;; esac
t=$proj/$sid.jsonl
if [ ! -f "$t" ] || [ -L "$t" ]; then echo "the session is not in the sandbox" >&2; exit 3; fi
sum() { if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi; }
d=$home/.rysh-back
rm -rf -- "$d"
mkdir -m 700 -- "$d" "$d/s"
cp -- "$t" "$d/s/transcript.jsonl"
COPYFILE_DISABLE=1 tar -czf "$d/b.tgz" --exclude=work/.rysh-move --exclude=work/.rysh -C "$home" work -C "$d/s" transcript.jsonl
split -b "$n" -a 3 "$d/b.tgz" "$d/part."
rm -f -- "$d/b.tgz"
printf 'home %s\n' "$home"
printf 'session %s\n' "$sid"
for f in "$d"/part.*; do printf 'part %s %s\n' "${f##*/}" "$(sum < "$f" | cut -d' ' -f1)"; done
printf 'transcript %s %s\n' "$(wc -c < "$d/s/transcript.jsonl" | tr -d ' ')" "$(sum < "$d/s/transcript.jsonl" | cut -d' ' -f1)"
`

// CheckScript prints the live transcript's line of PackScript's output, so a
// session that moved on during the download is seen. Run as
// `sh -c CheckScript sh` with the session id on stdin, in the same home.
const CheckScript = `set -eu
IFS= read -r sid || true
home=${HOME:-}
case $home in /?*) ;; *) echo "the sandbox user has no home" >&2; exit 2 ;; esac
case $sid in ''|*[!0-9a-fA-F-]*) echo "session id: not valid" >&2; exit 2 ;; esac
work=$(realpath -- "$home/work")
t=$home/.claude/projects/$(printf %s "$work" | tr -c 'A-Za-z0-9' '-')/$sid.jsonl
if [ ! -f "$t" ] || [ -L "$t" ]; then echo "the session is not in the sandbox" >&2; exit 3; fi
sum() { if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi; }
printf 'transcript %s %s\n' "$(wc -c < "$t" | tr -d ' ')" "$(sum < "$t" | cut -d' ' -f1)"
`

// Pack is PackScript's output.
type Pack struct {
	SessionID string
	// Home is the sandbox user's home the pack ran in: the parts are under
	// <Home>/.rysh-back/.
	Home string
	// Parts are the part files' names, in order, with their sha256.
	Parts      []string
	PartSHA256 []string
	// Transcript is the transcript's line ("<bytes> <sha256>").
	Transcript string
}

var (
	// packHomeRe is a plain absolute path; its elements are checked apart.
	packHomeRe = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
	partNameRe = regexp.MustCompile(`^part\.[a-z]{3}$`)
	sha256Re   = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digitsRe   = regexp.MustCompile(`^[0-9]{1,15}$`)
)

// sandboxText keeps sandbox text short in an error or a refusal, with no
// control character (an escape sequence never reaches the pane).
func sandboxText(s string) string {
	if len(s) > 80 {
		s = strings.ToValidUTF8(s[:80], "") + "…"
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return '?'
		}
		return r
	}, s)
}

func transcriptLine(f []string) (string, bool) {
	if len(f) == 3 && f[0] == "transcript" && digitsRe.MatchString(f[1]) && sha256Re.MatchString(f[2]) {
		return f[1] + " " + f[2], true
	}
	return "", false
}

// ParsePack reads PackScript's output.
func ParsePack(out string) (Pack, error) {
	var p Pack
	for i, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		f := strings.Split(line, " ")
		if t, ok := transcriptLine(f); ok && p.Transcript == "" {
			p.Transcript = t
			continue
		}
		switch {
		case i == 0 && len(f) == 2 && f[0] == "home" && packHome(f[1]):
			p.Home = f[1]
		case len(f) == 2 && f[0] == "session" && p.SessionID == "":
			p.SessionID = f[1]
		case len(f) == 3 && f[0] == "part" && partNameRe.MatchString(f[1]) && sha256Re.MatchString(f[2]):
			p.Parts = append(p.Parts, f[1])
			p.PartSHA256 = append(p.PartSHA256, f[2])
		default:
			return Pack{}, fmt.Errorf("the sandbox's pack printed %q", sandboxText(line))
		}
	}
	if p.Home == "" {
		return Pack{}, errors.New("the sandbox's pack named no home")
	}
	if !sessionIDRe.MatchString(p.SessionID) {
		return Pack{}, errors.New("the sandbox's pack named no valid session")
	}
	if len(p.Parts) == 0 || p.Transcript == "" {
		return Pack{}, errors.New("the sandbox's pack named no parts or no transcript")
	}
	return p, nil
}

// packHome: the pack's home, its first line only, is a plain absolute path of
// at most 200 bytes with no . or .. element (the parts are read from under
// it; the local side never derives a path from it).
func packHome(h string) bool {
	if len(h) > 200 || !packHomeRe.MatchString(h) {
		return false
	}
	for _, e := range strings.Split(h[1:], "/") {
		if e == "." || e == ".." {
			return false
		}
	}
	return true
}

// ParseCheck reads CheckScript's output: the transcript's line.
func ParseCheck(out string) (string, error) {
	if t, ok := transcriptLine(strings.Split(strings.TrimRight(out, "\n"), " ")); ok {
		return t, nil
	}
	return "", fmt.Errorf("the sandbox's session check printed %q", sandboxText(out))
}

// Staged is a way-back archive unpacked on this machine, not yet applied.
type Staged struct {
	Dir        string // the tree's files, by their path
	Transcript string // the transcript file
	// Links are the tree's in-tree symlinks, path to target.
	Links map[string]string
	// Refused names each archive member never written here, with why.
	Refused []string
}

// backRel is an archive member's path in the tree, or why it is refused. It
// never cleans a path: a member that is not already clean is refused.
func backRel(name string, dir bool) (rel, why string) {
	if !strings.HasPrefix(name, BackTreePrefix) {
		return "", "not in the work tree"
	}
	rel = strings.TrimPrefix(name, BackTreePrefix)
	if dir {
		rel = strings.TrimSuffix(rel, "/")
	}
	if rel == "" {
		return "", ""
	}
	if strings.ContainsAny(rel, "\\:\x00") {
		return "", "a path with a backslash, a drive or a NUL"
	}
	for _, seg := range strings.Split(rel, "/") {
		switch strings.ToLower(seg) {
		case "", ".", "..":
			return "", "a path with an empty, . or .. part"
		case ".git":
			return "", "git's own state (.git/)"
		case ".rysh":
			return "", "rysh's own state (.rysh/)"
		case ".rysh-move":
			return "", "the seed's own files"
		}
	}
	if refused(rel) {
		return "", "looks like a secret or a credential store"
	}
	return rel, ""
}

// Unpack unpacks the archive r into staging (a new directory). A member that
// must not be written here is listed in Refused; an archive over the caps,
// or with a second transcript, is refused whole.
func Unpack(r io.Reader, staging string) (Staged, error) {
	if err := os.Mkdir(staging, 0o700); err != nil {
		return Staged{}, err
	}
	s := Staged{Dir: filepath.Join(staging, "tree"), Links: map[string]string{}}
	if err := os.Mkdir(s.Dir, 0o700); err != nil {
		return Staged{}, err
	}
	zr, err := gzip.NewReader(r)
	if err != nil {
		return Staged{}, fmt.Errorf("the archive from the sandbox: %w", err)
	}
	tr := tar.NewReader(zr)
	var total int64
	entries := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil && !(errors.Is(err, tar.ErrInsecurePath) && h != nil) {
			return Staged{}, fmt.Errorf("the archive from the sandbox: %w", err)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			continue // archive metadata, not a member
		}
		if entries++; entries > maxBackEntries {
			return Staged{}, fmt.Errorf("the sandbox's tree has more than %d files: nothing was taken", maxBackEntries)
		}
		if h.Typeflag == tar.TypeReg {
			if total += h.Size; total > maxBackBytes {
				return Staged{}, fmt.Errorf("the sandbox's tree is more than %s: nothing was taken", size(maxBackBytes))
			}
		}
		if h.Name == BackTranscriptMember {
			if h.Typeflag != tar.TypeReg || h.Size > MaxFile || s.Transcript != "" {
				return Staged{}, errors.New("the archive's session transcript is not one regular file under the cap")
			}
			s.Transcript = filepath.Join(staging, "transcript.jsonl")
			if err := copyOut(s.Transcript, tr, h.Size, 0o600); err != nil {
				return Staged{}, err
			}
			continue
		}
		rel, why := backRel(h.Name, h.Typeflag == tar.TypeDir)
		if why != "" {
			s.Refused = append(s.Refused, fmt.Sprintf("%s (%s)", sandboxText(h.Name), why))
			continue
		}
		if rel == "" {
			continue // the work tree itself
		}
		switch h.Typeflag {
		case tar.TypeDir:
			// Directories come with their files.
		case tar.TypeSymlink:
			if filepath.IsAbs(h.Linkname) || strings.HasPrefix(h.Linkname, "/") || strings.ContainsAny(h.Linkname, "\\:\x00") || !inTree(rel, h.Linkname) {
				s.Refused = append(s.Refused, fmt.Sprintf("%s (a symlink that leaves the tree)", sandboxText(h.Name)))
				continue
			}
			if _, err := os.Lstat(filepath.Join(s.Dir, filepath.FromSlash(rel))); err == nil || s.Links[rel] != "" {
				return Staged{}, fmt.Errorf("the archive has %s twice", sandboxText(h.Name))
			}
			s.Links[rel] = h.Linkname
		case tar.TypeReg:
			if h.Size > maxBackFile {
				s.Refused = append(s.Refused, fmt.Sprintf("%s (larger than %s)", sandboxText(h.Name), size(maxBackFile)))
				continue
			}
			full := filepath.Join(s.Dir, filepath.FromSlash(rel))
			if _, err := os.Lstat(full); err == nil || s.Links[rel] != "" {
				return Staged{}, fmt.Errorf("the archive has %s twice", sandboxText(h.Name))
			}
			if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
				return Staged{}, fmt.Errorf("%s: %w", sandboxText(h.Name), bareErr(err))
			}
			perm := os.FileMode(0o600)
			if h.Mode&0o111 != 0 {
				perm = 0o700
			}
			if err := copyOut(full, tr, h.Size, perm); err != nil {
				return Staged{}, fmt.Errorf("%s: %w", sandboxText(h.Name), bareErr(err))
			}
		default:
			s.Refused = append(s.Refused, fmt.Sprintf("%s (not a regular file)", sandboxText(h.Name)))
		}
	}
	return s, nil
}

// bareErr is a file error without its path: the path is sandbox text.
func bareErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// copyOut writes exactly n bytes of r to a new file at p.
func copyOut(p string, r io.Reader, n int64, perm os.FileMode) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, n); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// BackPlan is what a way back writes in Dir.
type BackPlan struct {
	Dir string
	// Take are written from the sandbox; Delete are removed here (gone in
	// the sandbox, unchanged here); Conflicts changed on both sides.
	Take, Delete, Conflicts []string
	Refused                 []string
	staged                  Staged
}

// stagedMarks is the sandbox's tree as manifest values.
func stagedMarks(s Staged) (map[string]string, error) {
	marks := map[string]string{}
	err := filepath.WalkDir(s.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(s.Dir, p)
		if err != nil {
			return err
		}
		m, err := fileMark(p)
		marks[filepath.ToSlash(rel)] = m
		return err
	})
	for rel, t := range s.Links {
		marks[rel] = "link:" + t
	}
	return marks, err
}

// underLink reports whether a parent of rel in dir is a symlink: nothing is
// written under one.
func underLink(dir, rel string) bool {
	segs := strings.Split(rel, "/")
	p := dir
	for _, seg := range segs[:len(segs)-1] {
		p = filepath.Join(p, seg)
		fi, err := os.Lstat(p)
		if err != nil {
			return false
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

// PlanBack plans the way back into dir. m is the move's manifest; nil means
// dir is a new directory on another machine (it must be empty or absent).
// It writes nothing.
func PlanBack(m *Manifest, dir string, s Staged) (BackPlan, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return BackPlan{}, err
	}
	b := BackPlan{Dir: abs, Refused: append([]string(nil), s.Refused...), staged: s}
	if err := checkSession(m, s); err != nil {
		return b, err
	}
	remote, err := stagedMarks(s)
	if err != nil {
		return b, err
	}
	if m == nil {
		if ents, err := os.ReadDir(abs); err == nil && len(ents) > 0 {
			return b, fmt.Errorf("%s is not empty: the way back to another machine goes into a new directory", abs)
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return b, err
		}
		for rel := range remote {
			b.Take = append(b.Take, rel)
		}
		sort.Strings(b.Take)
		return b, nil
	}
	paths := map[string]bool{}
	for rel := range m.Files {
		paths[rel] = true
	}
	for rel := range remote {
		paths[rel] = true
	}
	sorted := make([]string, 0, len(paths))
	for rel := range paths {
		sorted = append(sorted, rel)
	}
	sort.Strings(sorted)
	for _, rel := range sorted {
		sent, wasSent := m.Files[rel]
		there, isThere := remote[rel]
		if wasSent && isThere && sent == there {
			continue // unchanged in the sandbox: what is here stays
		}
		if underLink(abs, rel) {
			b.Refused = append(b.Refused, sandboxText(rel)+" (under a link here)")
			continue
		}
		here, err := fileMark(filepath.Join(abs, filepath.FromSlash(rel)))
		if err != nil {
			return b, fmt.Errorf("%s: %w", rel, err)
		}
		switch {
		case isThere && here == there:
			// Already the same here.
		case isThere && here == sent: // changed or new there, unchanged here ("" = absent on both sides of the move)
			b.Take = append(b.Take, rel)
		case !isThere && here == sent:
			b.Delete = append(b.Delete, rel)
		case !isThere && here == "":
			// Gone on both sides.
		default:
			b.Conflicts = append(b.Conflicts, rel)
		}
	}
	if len(b.Conflicts) > 0 {
		names := make([]string, len(b.Conflicts))
		for i, rel := range b.Conflicts {
			names[i] = sandboxText(rel)
		}
		return b, fmt.Errorf("changed both here and in the sandbox, so nothing was written: %s", strings.Join(names, ", "))
	}
	return b, nil
}

// checkSession refuses a way back that would fork the session: no session
// came back, the one here went on after the move, or the sandbox's does not
// continue it. It also refuses a transcript sanitize would refuse.
func checkSession(m *Manifest, s Staged) error {
	_, err := backTranscript(m, s)
	return err
}

// backTranscript is the transcript to file here: the moved one as it was,
// then the sandbox's lines after it, sanitized; for a new directory (m nil)
// all of the sandbox's lines, sanitized.
func backTranscript(m *Manifest, s Staged) ([]byte, error) {
	if s.Transcript == "" {
		return nil, errors.New("no session came back from the sandbox: resuming here would fork it; nothing was written")
	}
	remote, err := os.ReadFile(s.Transcript)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return sanitizeTranscript(remote)
	}
	local, err := os.ReadFile(m.Transcript)
	if err != nil || sha256Mark(local) != m.TranscriptSHA256 {
		return nil, errors.New("the session here went on after the move (its transcript changed): bringing the sandbox's back would fork it; nothing was written")
	}
	if !bytes.HasPrefix(remote, local) {
		return nil, errors.New("the sandbox's session does not continue the one moved from here: it would fork; nothing was written")
	}
	tail, err := sanitizeTranscript(remote[len(local):])
	if err != nil {
		return nil, err
	}
	return append(local, tail...), nil
}

// transcriptKinds are the conversation's own line kinds, kept; any other kind
// is the sandbox session's own state (permission mode, queued prompts, file
// history, costs) and is dropped, or refused when it is in the chain (uuid).
var transcriptKinds = map[string]bool{"user": true, "assistant": true, "system": true, "attachment": true, "summary": true}

// transcriptKeys are the keys a kept line keeps (an allowlist, security-lead
// r2): its place in the chain and its content. Anything else, a permission
// mode or grant, a queue, cron or wake-up field, a model or effort choice, or
// a key a later claude adds, is dropped.
var transcriptKeys = map[string]bool{
	"type": true, "uuid": true, "parentUuid": true, "logicalParentUuid": true, "leafUuid": true,
	"sessionId": true, "session_id": true, "timestamp": true, "cwd": true, "gitBranch": true, "version": true,
	"isSidechain": true, "userType": true, "entrypoint": true, "slug": true,
	"message": true, "content": true, "text": true, "summary": true, "attachment": true, "subtype": true, "level": true,
	"isMeta": true, "isCompactSummary": true, "isVisibleInTranscriptOnly": true, "compactMetadata": true,
	"toolUseResult": true, "sourceToolAssistantUUID": true, "sourceToolUseID": true, "promptId": true, "requestId": true,
	"isApiErrorMessage": true, "apiError": true, "error": true, "isAbortedMidStream": true,
	"interruptedMessageId": true, "refusedMessageId": true, "durationMs": true, "thinkingDurationMs": true,
}

// sanitizeTranscript cuts the sandbox's transcript lines to the kept kinds and
// keys. A line that is not a JSON object, or a chained line of a kind not
// known here, refuses the whole transcript.
func sanitizeTranscript(b []byte) ([]byte, error) {
	var out bytes.Buffer
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), MaxFile)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var o map[string]json.RawMessage
		if err := json.Unmarshal(line, &o); err != nil || o == nil {
			return nil, fmt.Errorf("the sandbox's transcript line %d is not a JSON object: refused", n)
		}
		var kind string
		_ = json.Unmarshal(o["type"], &kind)
		if !transcriptKinds[kind] {
			if _, chained := o["uuid"]; chained {
				return nil, fmt.Errorf("the sandbox's transcript line %d is a %q entry in the conversation, a kind not known here: refused", n, sandboxText(kind))
			}
			continue
		}
		cut := false
		for k := range o {
			if !transcriptKeys[k] {
				delete(o, k)
				cut = true
			}
		}
		if cut {
			nb, err := json.Marshal(o)
			if err != nil {
				return nil, err
			}
			line = nb
		}
		out.Write(line)
		out.WriteByte('\n')
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("the sandbox's transcript: %w", err)
	}
	return out.Bytes(), nil
}

// Apply writes the plan. Every write goes through os.Root on Dir: a link put
// in place of a file or a directory after the plan is replaced or refused,
// never written through. A file is written to a temp name and renamed over
// its path, so the path itself, link or not, is what is replaced.
func (b BackPlan) Apply() error {
	if len(b.Conflicts) > 0 {
		return errors.New("the plan has conflicts: nothing was written")
	}
	if err := os.MkdirAll(b.Dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(b.Dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, rel := range b.Take {
		name := filepath.FromSlash(rel)
		if dir := filepath.Dir(name); dir != "." {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
		}
		tmp := filepath.Join(filepath.Dir(name), ".rysh-back-"+randHex()+".tmp")
		if target, ok := b.staged.Links[rel]; ok {
			err = root.Symlink(filepath.FromSlash(target), tmp)
		} else {
			err = copyIntoRoot(root, tmp, filepath.Join(b.staged.Dir, name))
		}
		if err == nil {
			err = root.Rename(tmp, name)
		}
		if err != nil {
			_ = root.Remove(tmp)
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	for _, rel := range b.Delete {
		if err := root.Remove(filepath.FromSlash(rel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	return nil
}

func copyIntoRoot(root *os.Root, name, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if fi.Mode()&0o100 != 0 {
		perm = 0o755
	}
	out, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func randHex() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ProjectDirName is claude's projects folder name for the directory abs (the
// rule the sandbox's agent prepare uses: every byte not [A-Za-z0-9] is '-').
func ProjectDirName(abs string) string {
	b := []byte(abs)
	for i, c := range b {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9') {
			b[i] = '-'
		}
	}
	return string(b)
}

// PlaceTranscript puts the sandbox's transcript where claude resumes it: over
// the moved one (m), or, for a new directory (m nil), under claudeProjects
// for dir. It returns the path.
func PlaceTranscript(m *Manifest, claudeProjects, dir, sessionID string, s Staged) (string, error) {
	if !sessionIDRe.MatchString(sessionID) {
		return "", errors.New("the session id is not a valid id")
	}
	if m != nil && sessionID != m.SessionID {
		return "", fmt.Errorf("session %s is not the one moved from here (%s)", sessionID, m.SessionID)
	}
	data, err := backTranscript(m, s)
	if err != nil {
		return "", err
	}
	var dst string
	if m != nil {
		dst = m.Transcript
	} else {
		if found, _ := filepath.Glob(filepath.Join(claudeProjects, "*", sessionID+".jsonl")); len(found) > 0 {
			return "", fmt.Errorf("session %s is already on this machine (%s): a second copy would fork it", sessionID, found[0])
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		pd := filepath.Join(claudeProjects, ProjectDirName(abs))
		if err := privfile.MkdirAllOwnerOnly(pd); err != nil {
			return "", err
		}
		dst = filepath.Join(pd, sessionID+".jsonl")
	}
	if err := privfile.WriteFile(dst, data); err != nil {
		return "", err
	}
	return dst, nil
}
