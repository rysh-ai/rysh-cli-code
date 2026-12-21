// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// PANE-HANDOFF (rysh-0.2.30): ##boat back against a fake v1 sandbox API.
// The order is the safety: nothing here is written and the sandbox is not
// stopped until every part is in, matches its sha256, the session has not
// moved on in the sandbox, and the plan has no conflict.

const (
	backSBX  = "aaaa000000000001"
	backTurn = `{"type":"assistant","text":"from boat"}` + "\n"
)

type fakeBack struct {
	status  string
	home    string            // the sandbox user's home, as the pack prints it
	parts   map[string][]byte // name -> bytes, as the sandbox holds them
	served  map[string][]byte // what GET answers, when it differs (a corrupt part)
	pack    string            // pack stdout; empty: built from parts
	packRC  int
	check   string
	session string
	tline   string
	getErr  error
	calls   []string
	execs   []hosted.SandboxExecRequest
	gets    []string
	stopped int
}

func (f *fakeBack) SandboxPanes(context.Context, string) ([]hosted.Pane, error) {
	f.calls = append(f.calls, "panes")
	return []hosted.Pane{{ID: "11111111-2222-4333-8444-555555555555", Status: f.status}}, nil
}

func (f *fakeBack) SandboxExec(_ context.Context, _ string, r hosted.SandboxExecRequest) (hosted.SandboxExecResult, error) {
	f.execs = append(f.execs, r)
	if len(r.Argv) > 2 && r.Argv[2] == boatmove.PackScript {
		f.calls = append(f.calls, "pack")
		if f.pack != "" || f.packRC != 0 {
			return hosted.SandboxExecResult{ExitCode: f.packRC, Stdout: f.pack}, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "home %s\n", f.home)
		fmt.Fprintf(&b, "session %s\n", f.session)
		for _, n := range []string{"part.aaa", "part.aab"} {
			h := sha256.Sum256(f.parts[n])
			fmt.Fprintf(&b, "part %s %s\n", n, hex.EncodeToString(h[:]))
		}
		fmt.Fprintf(&b, "transcript %s\n", f.tline)
		return hosted.SandboxExecResult{Stdout: b.String()}, nil
	}
	f.calls = append(f.calls, "check")
	c := f.check
	if c == "" {
		c = "transcript " + f.tline + "\n"
	}
	return hosted.SandboxExecResult{Stdout: c}, nil
}

func (f *fakeBack) SandboxGetFile(_ context.Context, _ string, p string) ([]byte, error) {
	f.calls = append(f.calls, "get")
	f.gets = append(f.gets, p)
	if f.getErr != nil {
		return nil, f.getErr
	}
	name, ok := strings.CutPrefix(p, f.home+"/.rysh-back/")
	if !ok {
		return nil, errors.New("no such file")
	}
	if b, ok := f.served[name]; ok {
		return b, nil
	}
	b, ok := f.parts[name]
	if !ok {
		return nil, errors.New("no such file")
	}
	return b, nil
}

func (f *fakeBack) SandboxStop(context.Context, string) (hosted.Sandbox, error) {
	f.calls = append(f.calls, "stop")
	f.stopped++
	return hosted.Sandbox{ID: backSBX, State: "stopped"}, nil
}

// backFixture: a moved BP plan (repo with main.go, transcript "{}\n"), its
// manifest, and a fake sandbox that changed main.go and continued the
// session; its archive is split in two parts.
func backFixture(t *testing.T) (boatmove.Plan, boatmove.Manifest, *fakeBack) {
	t.Helper()
	plan := bpPlan(t)
	m, err := plan.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	m.Sandbox, m.RemotePane = backSBX, "11111111-2222-4333-8444-555555555555"
	transcript := "{}\n" + backTurn
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for name, body := range map[string]string{"work/main.go": "package main\n// from boat\n", boatmove.BackTranscriptMember: transcript} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = zw.Close()
	all := buf.Bytes()
	h := sha256.Sum256([]byte(transcript))
	f := &fakeBack{
		status:  "idle",
		home:    "/home/rysh",
		session: bpSID,
		parts:   map[string][]byte{"part.aaa": all[:len(all)/2], "part.aab": all[len(all)/2:]},
		tline:   strconv.Itoa(len(transcript)) + " " + hex.EncodeToString(h[:]),
	}
	return plan, m, f
}

func backReq(plan boatmove.Plan, m *boatmove.Manifest) boatBackReq {
	return boatBackReq{Sandbox: backSBX, SessionID: bpSID, Dir: plan.Cwd, Manifest: m}
}

func TestBoatBackRefusesWhileTheBoatAgentWorks(t *testing.T) {
	plan, m, f := backFixture(t)
	f.status = "working"
	_, err := boatBack(context.Background(), f, backReq(plan, &m))
	if err == nil || !strings.Contains(err.Error(), "working") {
		t.Fatalf("want a refusal naming the working agent, got %v", err)
	}
	if strings.Join(f.calls, ",") != "panes" {
		t.Fatalf("calls %v: nothing may be packed or stopped while the agent works", f.calls)
	}
	if b, _ := os.ReadFile(filepath.Join(plan.Cwd, "main.go")); string(b) != "package main\n" {
		t.Fatal("the tree was written")
	}
}

func TestBoatBackBringsTheSessionHome(t *testing.T) {
	plan, m, f := backFixture(t)
	res, err := boatBack(context.Background(), f, backReq(plan, &m))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ","); got != "panes,pack,get,get,check,stop" {
		t.Fatalf("calls %s: the sandbox stops last, after every part and the session check", got)
	}
	pack := f.execs[0]
	want := []string{"sh", "-c", boatmove.PackScript, "sh", strconv.Itoa(boatBackPart)}
	if strings.Join(pack.Argv, "\x00") != strings.Join(want, "\x00") || pack.Stdin != bpSID+"\n" {
		t.Fatalf("pack exec argv %q stdin %q", pack.Argv, pack.Stdin)
	}
	for _, e := range f.execs {
		for _, a := range e.Argv {
			if strings.Contains(a, bpSID) {
				t.Fatalf("the session id is in an argv (%q): it goes on stdin only", a)
			}
		}
	}
	for _, g := range f.gets {
		if !strings.HasPrefix(g, f.home+"/.rysh-back/part.") {
			t.Fatalf("GET %s: only the pack's parts are read", g)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(plan.Cwd, "main.go")); string(b) != "package main\n// from boat\n" {
		t.Fatalf("main.go = %q", b)
	}
	if b, _ := os.ReadFile(m.Transcript); string(b) != "{}\n"+backTurn || res.Transcript != m.Transcript || res.SessionID != bpSID {
		t.Fatalf("transcript %q at %s, session %s", b, res.Transcript, res.SessionID)
	}
}

// A Boat guest on Firecracker (the Lenovo dev Boat) runs as user with home
// /home/user, a Docker runner as rysh with /home/rysh: the way back takes the
// home the sandbox user has, from the pack, and never names one itself.
func TestBoatBackUsesTheSandboxUsersHome(t *testing.T) {
	plan, m, f := backFixture(t)
	f.home = "/home/user"
	if _, err := boatBack(context.Background(), f, backReq(plan, &m)); err != nil {
		t.Fatalf("a /home/user guest: %v (calls %v, GETs %q)", err, f.calls, f.gets)
	}
	if got := strings.Join(f.calls, ","); got != "panes,pack,get,get,check,stop" {
		t.Fatalf("calls %s", got)
	}
	for _, e := range f.execs {
		for _, a := range e.Argv[min(len(e.Argv), 3):] {
			if strings.HasPrefix(a, "/") {
				t.Fatalf("exec argv %q names a path: the guest's own $HOME is the home", e.Argv)
			}
		}
	}
	for _, g := range f.gets {
		if !strings.HasPrefix(g, "/home/user/.rysh-back/part.") {
			t.Fatalf("GET %s: the parts are under the home the pack printed", g)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(plan.Cwd, "main.go")); string(b) != "package main\n// from boat\n" {
		t.Fatalf("main.go = %q", b)
	}
}

// Every refusal leaves this machine as it was and the sandbox running: the
// session is still whole in one place.
func TestBoatBackNeverStopsTheSandboxWhenItRefuses(t *testing.T) {
	// The control: the same fixture, untouched, comes back and stops once.
	plan, m, f := backFixture(t)
	if _, err := boatBack(context.Background(), f, backReq(plan, &m)); err != nil || f.stopped != 1 {
		t.Fatalf("control: %v, stopped %d", err, f.stopped)
	}
	for name, tc := range map[string]struct {
		setup func(plan boatmove.Plan, f *fakeBack)
		local string // main.go here after the refusal
	}{
		"a conflict here": {func(p boatmove.Plan, _ *fakeBack) {
			_ = os.WriteFile(filepath.Join(p.Cwd, "main.go"), []byte("package main\n// local\n"), 0o644)
		}, "package main\n// local\n"},
		"the session moved on in the sandbox": {func(_ boatmove.Plan, f *fakeBack) { f.check = "transcript 999 " + strings.Repeat("0", 64) + "\n" }, "package main\n"},
		"a corrupt part":                      {func(_ boatmove.Plan, f *fakeBack) { f.served = map[string][]byte{"part.aab": []byte("xx")} }, "package main\n"},
		"a download fails":                    {func(_ boatmove.Plan, f *fakeBack) { f.getErr = errors.New("502") }, "package main\n"},
		"the pack fails":                      {func(_ boatmove.Plan, f *fakeBack) { f.packRC = 3 }, "package main\n"},
	} {
		plan, m, f := backFixture(t)
		tc.setup(plan, f)
		before, _ := os.ReadFile(m.Transcript)
		_, err := boatBack(context.Background(), f, backReq(plan, &m))
		if err == nil {
			t.Errorf("%s: want an error", name)
		}
		if f.stopped != 0 {
			t.Errorf("%s: the sandbox was stopped", name)
		}
		if b, _ := os.ReadFile(filepath.Join(plan.Cwd, "main.go")); string(b) != tc.local {
			t.Errorf("%s: main.go = %q, want %q", name, b, tc.local)
		}
		if after, _ := os.ReadFile(m.Transcript); !bytes.Equal(before, after) {
			t.Errorf("%s: the local transcript changed", name)
		}
	}
}

// Another machine: no manifest, a new directory, and the sandbox's only
// session (the id comes from the pack, an empty line on stdin).
func TestBoatBackIntoANewDirectoryFindsTheSession(t *testing.T) {
	_, _, f := backFixture(t)
	projects := t.TempDir()
	dir := filepath.Join(t.TempDir(), "w")
	res, err := boatBack(context.Background(), f, boatBackReq{Sandbox: backSBX, Dir: dir, Projects: projects})
	if err != nil {
		t.Fatal(err)
	}
	if f.execs[0].Stdin != "\n" || res.SessionID != bpSID {
		t.Fatalf("stdin %q session %q", f.execs[0].Stdin, res.SessionID)
	}
	abs, _ := filepath.Abs(dir)
	if want := filepath.Join(projects, boatmove.ProjectDirName(abs), bpSID+".jsonl"); res.Transcript != want {
		t.Fatalf("transcript at %s, want %s", res.Transcript, want)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "main.go")); string(b) != "package main\n// from boat\n" || f.stopped != 1 {
		t.Fatalf("main.go %q stopped %d", b, f.stopped)
	}
	_, _, f2 := backFixture(t)
	f2.session = "x; rm -rf ~"
	if _, err := boatBack(context.Background(), f2, boatBackReq{Sandbox: backSBX, Dir: filepath.Join(t.TempDir(), "w"), Projects: t.TempDir()}); err == nil || f2.stopped != 0 {
		t.Fatalf("an invalid session id from the sandbox: %v, stopped %d", err, f2.stopped)
	}
}

func TestParseBoatBack(t *testing.T) {
	for _, tc := range []struct {
		args                []string
		pane, sandbox, into string
		bad                 bool
	}{
		{args: nil},
		{args: []string{"p1"}, pane: "p1"},
		{args: []string{backSBX, "--into", "/w"}, sandbox: backSBX, into: "/w"},
		{args: []string{backSBX, "--into=/w"}, sandbox: backSBX, into: "/w"},
		{args: []string{"--into", "/w"}, bad: true},
		{args: []string{"p1", "--into", "/w"}, bad: true},
		{args: []string{backSBX, "--into"}, bad: true},
		{args: []string{"p1", "p2"}, bad: true},
	} {
		pane, sandbox, into, err := parseBoatBack(tc.args)
		if tc.bad != (err != nil) || pane != tc.pane || sandbox != tc.sandbox || into != tc.into {
			t.Errorf("%q: pane %q sandbox %q into %q err %v", tc.args, pane, sandbox, into, err)
		}
	}
}

// After the way back the pane's link is cut, through the granted path, so the
// restart sweep owns its agent again.
func TestBoatBackCutsTheLink(t *testing.T) {
	nc := startInProcessNATS(t)
	w := &WorkspaceActor{pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())}
	w.cutBoatLink("bp-pane")
	time.Sleep(50 * time.Millisecond)
	for _, k := range []string{boatMetaSandbox, boatMetaPane} {
		if !takeReservedPaneMetaGrant("bp-pane", k, "") {
			t.Errorf("%s was not cleared through the granted path", k)
		}
	}
	if !resumableAgentPane(bpAgentPane("bp-pane", map[string]string{boatMetaSandbox: "", boatMetaPane: ""})) {
		t.Error("a pane whose link is cut is not resumed here")
	}
}

// A finished move keeps its manifest (owner-only) for the way back.
func TestBoatMoveKeepsTheManifestForTheWayBack(t *testing.T) {
	t.Setenv("RYSH_HOSTED_DIR", t.TempDir())
	plan := bpPlan(t)
	m, err := plan.Manifest()
	if err != nil {
		t.Fatal(err)
	}
	const pane = "11111111-2222-4333-8444-555555555555"
	if err := keepBoatManifest(m, boatMoveResult{Sandbox: hosted.Sandbox{ID: backSBX}, RemotePane: pane}); err != nil {
		t.Fatal(err)
	}
	dir, err := boatBackDir()
	if err != nil {
		t.Fatal(err)
	}
	got, err := boatmove.LoadManifest(dir, backSBX)
	if err != nil || got.Sandbox != backSBX || got.RemotePane != pane || got.SessionID != bpSID {
		t.Fatalf("kept manifest %+v, %v", got, err)
	}
}
