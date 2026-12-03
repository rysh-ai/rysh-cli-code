// SPDX-License-Identifier: Apache-2.0

package boatmove

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const sid2 = "1a2b3c4d-5e6f-4a7b-8c9d-0e1f2a3b4c5d"

// fleetFixture: repo A (two panes, one in a subdirectory, both claude), repo
// B (one shell pane), and transcripts for both claude sessions.
func fleetFixture(t *testing.T) (panes []FleetPaneIn, projects string) {
	t.Helper()
	a, projects := fixture(t)
	write(t, filepath.Join(projects, "-other", sid2+".jsonl"), `{"type":"user","n":2}`+"\n")
	b := t.TempDir()
	run(t, b, "init", "-q")
	write(t, filepath.Join(b, "b.go"), "package b\n")
	run(t, b, "add", "b.go")
	run(t, b, "commit", "-q", "-m", "init")
	panes = []FleetPaneIn{
		{Key: "p1", Title: "lead", Kind: "claude", SessionID: sid, Cwd: a, Lane: "l1", Fleet: map[string]string{"fleet.role": "manager", "fleet.unit": "u1", "fleet.comm": "x"}},
		{Key: "p2", Title: "docs", Kind: "claude", SessionID: sid2, Cwd: filepath.Join(a, "docs"), Lane: "l1"},
		{Key: "p3", Title: "sh", Kind: "shell", Cwd: b, Lane: "l2"},
	}
	return panes, projects
}

func TestFleetGroupsPanesByWorktree(t *testing.T) {
	panes, projects := fleetFixture(t)
	f, err := BuildFleet("work", panes, []string{"p1"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Roots) != 2 {
		t.Fatalf("roots %d, want 2 (one per worktree)", len(f.Roots))
	}
	if f.Panes[0].Root != f.Panes[1].Root || f.Panes[0].Root == f.Panes[2].Root {
		t.Fatalf("pane roots %d %d %d: panes of one worktree share a root", f.Panes[0].Root, f.Panes[1].Root, f.Panes[2].Root)
	}
	if f.Panes[0].CwdRel != "" || f.Panes[1].CwdRel != "docs" {
		t.Fatalf("cwd in root: %q %q", f.Panes[0].CwdRel, f.Panes[1].CwdRel)
	}
	// FL1-1: BP's refused list applies to every root, and the preview names
	// each refusal under its root.
	pv := strings.Join(f.Preview(), "\n")
	for _, w := range []string{".env", "deploy/key.pem", ".rysh/", "not sent"} {
		if !strings.Contains(pv, w) {
			t.Errorf("preview misses %q:\n%s", w, pv)
		}
	}
	if strings.Contains(pv, "FAKE") {
		t.Fatal("the preview showed a file's content")
	}
}

func TestFleetSendsTranscriptsOnlyForPickedPanes(t *testing.T) {
	panes, projects := fleetFixture(t)
	f, err := BuildFleet("work", panes, []string{"p1"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	if f.Panes[0].Transcript == "" || f.Panes[1].Transcript != "" {
		t.Fatalf("transcripts: p1 %q p2 %q; only the picked pane's goes", f.Panes[0].Transcript, f.Panes[1].Transcript)
	}
	pv := strings.Join(f.Preview(), "\n")
	// FL1-2: the pick shows its size and what a transcript can hold; an
	// unpicked agent is told it starts a new session.
	for _, w := range []string{"p1", "transcript", "bytes", "anything pasted", "p2", "NEW session"} {
		if !strings.Contains(pv, w) {
			t.Errorf("preview misses %q:\n%s", w, pv)
		}
	}
	names := seedEntries(t, f)
	if !names[TranscriptInSeed(sid)] || names[TranscriptInSeed(sid2)] {
		t.Fatalf("seed: %v; only the picked transcript goes", names)
	}
	a := f.RootName(f.Panes[0].Root)
	if names[a+"/.env"] || names[a+"/deploy/key.pem"] {
		t.Fatalf("a refused file is in the seed: %v", names)
	}
	if _, err := BuildFleet("work", panes, []string{"p9"}, projects); err == nil {
		t.Fatal("a pick that names no pane of the fleet was accepted")
	}
	if _, err := BuildFleet("work", panes, []string{"p3"}, projects); err == nil {
		t.Fatal("a transcript pick on a shell pane was accepted")
	}
	all, err := BuildFleet("work", panes, []string{"all"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	if all.Panes[0].Transcript == "" || all.Panes[1].Transcript == "" {
		t.Fatal("all did not pick every agent pane")
	}
}

func TestFleetDigestTiesFilesPanesAndPicks(t *testing.T) {
	panes, projects := fleetFixture(t)
	f1, err := BuildFleet("work", panes, []string{"p1"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	same, _ := BuildFleet("work", panes, []string{"p1"}, projects)
	if f1.Digest() == "" || same.Digest() != f1.Digest() {
		t.Fatalf("digest not stable: %q %q", f1.Digest(), same.Digest())
	}
	pick, _ := BuildFleet("work", panes, []string{"p1", "p2"}, projects)
	fewer, _ := BuildFleet("work", panes[:2], []string{"p1"}, projects)
	if pick.Digest() == f1.Digest() || fewer.Digest() == f1.Digest() {
		t.Fatal("the digest did not change with the picks or the panes")
	}
	write(t, filepath.Join(panes[2].Cwd, "b.go"), "package b // changed\n")
	changed, _ := BuildFleet("work", panes, []string{"p1"}, projects)
	if changed.Digest() == f1.Digest() {
		t.Fatal("the digest did not change with a file")
	}
}

func TestFleetCaps(t *testing.T) {
	panes, projects := fleetFixture(t)
	many := append([]FleetPaneIn(nil), panes...)
	for len(many) <= MaxFleetPanes {
		p := panes[2]
		p.Key = "s" + string(rune('a'+len(many)))
		many = append(many, p)
	}
	if _, err := BuildFleet("work", many, nil, projects); err == nil || !strings.Contains(err.Error(), "panes") {
		t.Fatalf("over the pane cap: %v", err)
	}
	// The seed totals are for the whole fleet: all roots and transcripts.
	f, err := BuildFleet("work", panes, []string{"all"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	defer func(b int64, e int) { maxSeedBytes, maxSeedEntries = b, e }(maxSeedBytes, maxSeedEntries)
	maxSeedBytes, maxSeedEntries = f.Bytes()-1, 1<<20
	if _, err := BuildFleet("work", panes, []string{"all"}, projects); err == nil {
		t.Fatal("a fleet over the total bytes was accepted")
	}
	maxSeedBytes, maxSeedEntries = f.Bytes(), f.Entries()-1
	if _, err := BuildFleet("work", panes, []string{"all"}, projects); err == nil {
		t.Fatal("a fleet over the total entries was accepted")
	}
	maxSeedEntries = f.Entries()
	if _, err := BuildFleet("work", panes, []string{"all"}, projects); err != nil {
		t.Fatalf("a fleet at the totals was refused: %v", err)
	}
}

func TestFleetRefusesWhatCannotMove(t *testing.T) {
	panes, projects := fleetFixture(t)
	bad := append([]FleetPaneIn(nil), panes...)
	bad[1].Kind = "codex"
	if _, err := BuildFleet("work", bad, nil, projects); err == nil || !strings.Contains(err.Error(), "p2") {
		t.Fatalf("a codex pane: %v (want the pane named)", err)
	}
	bad = append([]FleetPaneIn(nil), panes...)
	bad[0].SessionID = "x; rm -rf ~"
	if _, err := BuildFleet("work", bad, nil, projects); err == nil {
		t.Fatal("a bad session id was accepted")
	}
	bad = append([]FleetPaneIn(nil), panes...)
	bad[2].Cwd = t.TempDir() // not a git repository
	if _, err := BuildFleet("work", bad, nil, projects); err == nil {
		t.Fatal("a pane outside any repository was accepted")
	}
	// FL1-5 (security-lead): an unreadable pane directory comes as "", which
	// must not resolve to the daemon's own directory.
	for _, i := range []int{0, 2} {
		bad = append([]FleetPaneIn(nil), panes...)
		bad[i].Cwd = ""
		if _, err := BuildFleet("work", bad, nil, projects); err == nil || !strings.Contains(err.Error(), bad[i].Key) {
			t.Errorf("pane %s with no directory: %v (want it refused, named)", bad[i].Key, err)
		}
	}
	// FL1-6: two agent panes on one session would resume it twice.
	bad = append([]FleetPaneIn(nil), panes...)
	bad[1].SessionID = bad[0].SessionID
	if _, err := BuildFleet("work", bad, nil, projects); err == nil || !strings.Contains(err.Error(), "p2") {
		t.Errorf("two panes on one session: %v (want it refused, named)", err)
	}
	// boat-api takes a pane cwd of letters, digits, . _ - and / only, and an
	// agent cwd of at most 512 bytes: refused here, before any upload.
	long := strings.Repeat("d", 200) + "/" + strings.Repeat("e", 200) + "/" + strings.Repeat("f", 200)
	for _, dir := range []string{"my notes", "caf\u00e9", long} {
		bad = append([]FleetPaneIn(nil), panes...)
		bad[1].Cwd = filepath.Join(panes[0].Cwd, filepath.FromSlash(dir))
		if err := os.MkdirAll(bad[1].Cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		if _, err := BuildFleet("work", bad, nil, projects); err == nil || !strings.Contains(err.Error(), "p2") {
			t.Errorf("pane in %q: %v (want it refused, named)", dir[:min(len(dir), 12)], err)
		}
	}
	if _, err := BuildFleet("work", nil, nil, projects); err == nil {
		t.Fatal("an empty fleet was accepted")
	}
	dup := append([]FleetPaneIn(nil), panes...)
	dup[1].Key = "p1"
	if _, err := BuildFleet("work", dup, nil, projects); err == nil {
		t.Fatal("two panes with one key were accepted")
	}
}

// M-4 + the bounded doc: only the allowed fields, no owner/member/share, the
// fleet meta cut to its allow-list, under the size cap.
func TestFleetLayoutIsBoundedAndCarriesNoOwnerField(t *testing.T) {
	panes, projects := fleetFixture(t)
	panes[0].Title = strings.Repeat("t", 4000)
	f, err := BuildFleet("work", panes, []string{"p1"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := f.Layout()
	if err != nil {
		t.Fatal(err)
	}
	if len(doc) > MaxLayoutBytes {
		t.Fatalf("layout %d bytes, cap %d", len(doc), MaxLayoutBytes)
	}
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		t.Fatal(err)
	}
	keys := func(v map[string]any) string {
		var ks []string
		for k := range v {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		return strings.Join(ks, ",")
	}
	if got := keys(m); got != "panes,tab" {
		t.Fatalf("layout keys %s", got)
	}
	ps := m["panes"].([]any)
	if len(ps) != 3 {
		t.Fatalf("panes %d", len(ps))
	}
	p0 := ps[0].(map[string]any)
	if got := keys(p0); got != "cwd,fleet,index,key,kind,lane,root,title,transcript" {
		t.Fatalf("pane keys %s", got)
	}
	// boat-api's strict layout parse takes the meta as role and unit.
	if fl := p0["fleet"].(map[string]any); keys(fl) != "role,unit" || fl["role"] != "manager" {
		t.Fatalf("fleet meta not cut to the allow-list: %v", fl)
	}
	if len(p0["title"].(string)) > maxLayoutString {
		t.Fatalf("title %d bytes, cap %d", len(p0["title"].(string)), maxLayoutString)
	}
	for _, bad := range []string{"owner", "member", "share", "argv", "env", "llm"} {
		if strings.Contains(strings.ToLower(string(doc)), `"`+bad) {
			t.Fatalf("layout carries %q:\n%s", bad, doc)
		}
	}
}

func seedEntries(t *testing.T, f Fleet) map[string]bool {
	t.Helper()
	names := map[string]bool{}
	err := f.WriteSeed(MaxFile, func(_ int, r io.Reader) error {
		zr, err := gzip.NewReader(r)
		if err != nil {
			return err
		}
		tr := tar.NewReader(zr)
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			names[h.Name] = true
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// boat-api (a): ONE seed per move; each root is a top-level <n>-<basename>/
// directory, so it unpacks to /home/rysh/work/<n>-<basename>; transcripts sit
// at the seed's top, where resume names them.
func TestFleetOneSeedPutsEachRootInItsOwnDir(t *testing.T) {
	panes, projects := fleetFixture(t)
	f, err := BuildFleet("work", panes, []string{"all"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	a, b := f.RootName(0), f.RootName(1)
	if !strings.HasPrefix(a, "1-") || !strings.HasPrefix(b, "2-") || a == b {
		t.Fatalf("root names %q %q", a, b)
	}
	names := seedEntries(t, f)
	for _, w := range []string{a + "/main.go", a + "/docs/readme.md", a + "/link.md", b + "/b.go", TranscriptInSeed(sid), TranscriptInSeed(sid2)} {
		if !names[w] {
			t.Errorf("seed misses %q: %v", w, names)
		}
	}
	if len(names) != f.Entries() {
		t.Fatalf("seed has %d entries, the plan %d", len(names), f.Entries())
	}
	for n := range names {
		if !strings.HasPrefix(n, a+"/") && !strings.HasPrefix(n, b+"/") && !strings.HasPrefix(n, ".rysh-move/") {
			t.Errorf("seed entry %q is outside every root", n)
		}
	}
}

// boat-api (b): one agent per agent pane (a shell pane is layout only), its
// cwd under its seeded root, resume only for a picked pane.
func TestFleetAgentsSitUnderTheirRoots(t *testing.T) {
	panes, projects := fleetFixture(t)
	f, err := BuildFleet("work", panes, []string{"p1"}, projects)
	if err != nil {
		t.Fatal(err)
	}
	ag := f.Agents("/home/rysh/work")
	if len(ag) != 2 {
		t.Fatalf("agents %+v, want p1 and p2", ag)
	}
	root := "/home/rysh/work/" + f.RootName(0)
	if ag[0].Key != "p1" || ag[0].Kind != "claude" || ag[0].Cwd != root {
		t.Fatalf("agent 0 %+v", ag[0])
	}
	if ag[0].SessionID != sid || ag[0].Transcript != TranscriptInSeed(sid) {
		t.Fatalf("agent 0 resume %+v", ag[0])
	}
	if ag[1].Key != "p2" || ag[1].Cwd != root+"/docs" || ag[1].SessionID != "" || ag[1].Transcript != "" {
		t.Fatalf("agent 1 %+v: an unpicked pane starts a new session", ag[1])
	}
}

// boat-api (c): the layout doc is capped at 16 KiB, and the largest fleet
// (every pane at the cap, every string at its cap) still fits.
func TestFleetLayoutFitsTheServerCap(t *testing.T) {
	if MaxLayoutBytes != 16<<10 {
		t.Fatalf("MaxLayoutBytes %d, the server takes 16 KiB", MaxLayoutBytes)
	}
	panes, projects := fleetFixture(t)
	long := strings.Repeat("\u00e9", 2000)
	var many []FleetPaneIn
	for i := 0; i < MaxFleetPanes; i++ {
		p := panes[2]
		p.Key = strings.Repeat("k", 63) + string(rune('a'+i))
		p.Title, p.Lane = long, long
		p.Fleet = map[string]string{"fleet.role": long, "fleet.unit": long}
		many = append(many, p)
	}
	f, err := BuildFleet(long, many, nil, projects)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := f.Layout()
	if err != nil || len(doc) > MaxLayoutBytes {
		t.Fatalf("layout %d bytes (%v), cap %d", len(doc), err, MaxLayoutBytes)
	}
}

// DM-1 (security-lead ledger 426): a dotfiles repository at $HOME would make
// a move pack the whole home minus .gitignore, so a repository whose top is
// $HOME, or the filesystem root, is refused for one pane and for a fleet.
func TestMoveRefusesARepositoryAtHomeOrRoot(t *testing.T) {
	panes, projects := fleetFixture(t)
	t.Setenv("HOME", panes[0].Cwd)
	if _, err := Build(panes[0].Cwd, "claude", sid, projects); err == nil || !strings.Contains(err.Error(), "home") {
		t.Errorf("one pane in a repository at $HOME: %v (want refused)", err)
	}
	if _, err := Build(filepath.Join(panes[0].Cwd, "docs"), "claude", sid, projects); err == nil {
		t.Error("a pane in a subdirectory of a repository at $HOME was accepted")
	}
	if _, err := BuildFleet("work", panes, nil, projects); err == nil || !strings.Contains(err.Error(), "p1") {
		t.Errorf("a fleet with panes in a repository at $HOME: %v (want refused, named)", err)
	}
	if err := refuseTop(string(filepath.Separator)); err == nil {
		t.Error("a repository at the filesystem root was accepted")
	}
	if err := refuseTop(panes[2].Cwd); err != nil {
		t.Errorf("an ordinary repository refused: %v", err)
	}
}

// A move hands over only what it sent: Changed tells the mover that a local
// agent kept working after the plan (a file or a transcript moved on), so
// the session would fork.
func TestPlanAndFleetChangedAfterBuild(t *testing.T) {
	repo, projects := fixture(t)
	p, err := Build(repo, "claude", sid, projects)
	if err != nil {
		t.Fatal(err)
	}
	if p.Changed() {
		t.Fatal("a fresh plan reports a change")
	}
	write(t, p.Transcript, `{"type":"user"}`+"\n"+`{"type":"assistant"}`+"\n")
	if !p.Changed() {
		t.Error("the transcript grew and the plan did not notice")
	}
	panes, fprojects := fleetFixture(t)
	f, err := BuildFleet("work", panes, []string{"p1"}, fprojects)
	if err != nil {
		t.Fatal(err)
	}
	if f.Changed() {
		t.Fatal("a fresh fleet reports a change")
	}
	write(t, filepath.Join(panes[0].Cwd, "main.go"), "package main\n\nfunc main() {}\n")
	if !f.Changed() {
		t.Error("a root file changed and the fleet did not notice")
	}
}
