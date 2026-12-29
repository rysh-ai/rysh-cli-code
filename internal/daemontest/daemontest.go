// SPDX-License-Identifier: Apache-2.0

// Package daemontest boots a real rysh daemon for tests.
//
// Almost every test in this tree exercises a handler by calling it directly,
// which is fast and right for logic but blind to a whole class of defect: the
// path from `rysh <verb>` through NATS into a live WorkspaceActor and back.
// Design 021's exit-status work found five handlers that reported success when
// they should have failed, and NOT ONE of them was catchable that way — they
// were paths where a named target does not exist, or where a handler delegates
// to a `handleCLI*`, prints its error and drops it. They were found by a human
// running ~50 commands against a daemon by hand, which is not a regression test.
//
// This package is that sweep, automated.
//
// # Isolation
//
// A test daemon must never touch the sessions a developer is actually using.
// Three things guarantee that, and all three matter:
//
//   - Every session gets its own temp directory holding its own
//     rysh.config.yaml. rysh state is project-local and derived from the config
//     file's location, so the session registry, the KV buckets and the
//     JetStream data all land inside that directory and vanish with it.
//   - The NATS port is 0, i.e. kernel-assigned. Two test daemons — or a test
//     daemon and a developer's — can never collide on a fixed port.
//   - Session names carry the pid and a counter, so a crashed run cannot leave
//     a record that a later run adopts.
//
// # Nothing outlives its test
//
// A test daemon is a detached process, so it outlives the test binary unless
// something stops it — and t.Cleanup and Main's teardown never run when the
// binary dies on a -timeout panic, a signal or SIGKILL. That left 13 dt-*
// daemons running for up to 24 days (0.2.19 TL). So:
//
//   - stop() kills a daemon that `rysh stop` did not stop (by its recorded
//     PID, after checking its start time, as TerminateDaemon does), and says
//     so: Fresh fails the test whose daemon outlived it.
//   - Main stops every live session on SIGINT/SIGTERM and shortly before
//     -test.timeout would panic.
//   - Each session directory names the test process that owns it. The first
//     build in a test binary sweeps sessions whose owner process is gone — the
//     SIGKILL case. A directory without an owner file (an older run's) is never
//     touched.
//
// # Cost
//
// The package runs in about 40 seconds: ~8s to build the binary once, ~12s
// booting daemons, and ~14s of CLI round-trips at roughly 150ms each. That is
// in line with internal/actors and is the price of testing the real path, so it
// runs in the default `go test ./...` rather than hiding behind a build tag —
// a suite nobody runs catches nothing. `go test -short` skips it for quick
// local iteration.
//
// Booting a daemon costs a second or two, so the default is one shared session
// per test binary (Shared), reused by every test that only needs to ASK the
// daemon things. A test that mutates the workspace in a way others would notice
// takes its own with Fresh.
//
// # What this does NOT cover
//
// The daemon is a separate process, so `go test -race` instruments the test
// binary and not the daemon. A data race inside the WorkspaceActor is invisible
// here — that is what the in-process tests in internal/actors are for. These
// tests check behaviour across the wire, not memory safety behind it.
package daemontest

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// bootTimeout bounds daemon spawn plus registry readiness.
const bootTimeout = 30 * time.Second

// execTimeout bounds a single CLI invocation against a running daemon.
const execTimeout = 30 * time.Second

// Session is a running rysh daemon and the CLI binary that drives it.
type Session struct {
	// Name is the session name, unique to this test process.
	Name string
	// Dir is the temp directory holding the session's config and all its state.
	Dir string
	// Config is the absolute path of the session's rysh.config.yaml.
	Config string
	// Bin is the rysh binary under test.
	Bin string
}

var (
	binOnce sync.Once
	binPath string
	binErr  error

	sharedOnce sync.Once
	shared     *Session
	sharedErr  error

	nameCounter atomic64

	liveMu sync.Mutex
	live   []*Session // started and not yet stopped, oldest first
)

// ownerFileName holds "<pid> <start>" of the test process that owns a session
// directory, so a later run can tell an orphan from a session in use.
const ownerFileName = "daemontest-owner"

// processStart is session.ProcessStart; tests replace it.
var processStart = session.ProcessStart

// Binary builds cmd/rysh once per test process and returns the path.
//
// It builds rather than reusing an installed rysh on purpose: the point is to
// test THIS tree, and a stale binary on PATH would quietly test something else.
func Binary(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() {
		if _, err := exec.LookPath("go"); err != nil {
			binErr = fmt.Errorf("no go toolchain to build the daemon with: %w", err)
			return
		}
		// Built into the OS temp dir, not t.TempDir(): the binary outlives the
		// test that happened to trigger the build.
		dir, err := os.MkdirTemp("", "rysh-daemontest-bin-")
		if err != nil {
			binErr = err
			return
		}
		out := filepath.Join(dir, "rysh")
		if runtime.GOOS == "windows" {
			out += ".exe"
		}
		cmd := exec.Command("go", "build", "-o", out, "./cmd/rysh")
		cmd.Dir = moduleRoot()
		// GOWORK=off: rysh-cli is deliberately outside go.work (see CLAUDE.md),
		// so a workspace-aware build resolves the wrong rysh-shared.
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if combined, err := cmd.CombinedOutput(); err != nil {
			binErr = fmt.Errorf("build cmd/rysh: %w\n%s", err, combined)
			return
		}
		binPath = out
		if n := sweep(out); n > 0 {
			fmt.Fprintf(os.Stderr, "daemontest: stopped %d session(s) left by test processes that are gone\n", n)
		}
	})
	if binErr != nil {
		t.Skipf("daemontest (SKIP, NOT a pass): %v", binErr)
	}
	return binPath
}

// Main runs a package's tests and then stops the shared session, if one was
// booted. A package that uses Shared must call it:
//
//	func TestMain(m *testing.M) { os.Exit(daemontest.Main(m)) }
//
// Without it the shared daemon outlives the test binary. Nothing would break —
// its name and port are unique and its state is in a temp directory — but a
// stray daemon per test run is exactly the kind of litter that makes people
// stop running a suite.
func Main(m *testing.M) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	// A -timeout panic and a signal both skip every cleanup below, so stop
	// the sessions first. The watchdog fires shortly before the panic; tests
	// still running then were going to time out anyway.
	if f := flag.Lookup("test.timeout"); f != nil {
		if g, ok := f.Value.(flag.Getter); ok {
			if d, ok := g.Get().(time.Duration); ok && watchdogDelay(d) > 0 {
				w := time.AfterFunc(watchdogDelay(d), func() {
					fmt.Fprintln(os.Stderr, "daemontest: -test.timeout is near: stopping every test daemon")
					stopAll()
				})
				defer w.Stop()
			}
		}
	}
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		if _, ok := <-sigs; ok {
			stopAll()
			os.Exit(130)
		}
	}()

	code := m.Run()
	stopAll()
	if binPath != "" {
		os.RemoveAll(filepath.Dir(binPath))
	}
	return code
}

// Shared returns the session shared by every test in this binary, booting it on
// first use. Use it for anything that only reads.
func Shared(t *testing.T) *Session {
	t.Helper()
	requireSupported(t)
	bin := Binary(t)
	sharedOnce.Do(func() {
		shared, sharedErr = start(bin, "shared", "")
	})
	if sharedErr != nil {
		t.Fatalf("daemontest: boot shared session: %v", sharedErr)
	}
	return shared
}

// Fresh boots a session used only by this test and stops it when the test ends.
// Use it when the test mutates the workspace in a way another test would see.
func Fresh(t *testing.T) *Session {
	t.Helper()
	requireSupported(t)
	bin := Binary(t)
	s, err := start(bin, strings.ToLower(sanitize(t.Name())), "")
	if err != nil {
		t.Fatalf("daemontest: boot session: %v", err)
	}
	t.Cleanup(func() { s.stopOrFail(t) })
	return s
}

// FreshWithConfig is Fresh with extra top-level YAML appended to the session's
// rysh.config.yaml (e.g. a `notify:` section). It must not repeat a key the
// base config already sets (rysh, nats, provider).
func FreshWithConfig(t *testing.T, extraYAML string) *Session {
	t.Helper()
	requireSupported(t)
	bin := Binary(t)
	s, err := start(bin, strings.ToLower(sanitize(t.Name())), extraYAML)
	if err != nil {
		t.Fatalf("daemontest: boot session: %v", err)
	}
	t.Cleanup(func() { s.stopOrFail(t) })
	return s
}

// FreshWithBinary is Fresh on a given rysh binary — an older release for an
// upgrade test (BinaryAt). Later commands use that binary until UseBinary
// switches them.
func FreshWithBinary(t *testing.T, bin string) *Session {
	t.Helper()
	requireSupported(t)
	s, err := start(bin, strings.ToLower(sanitize(t.Name())), "")
	if err != nil {
		t.Fatalf("daemontest: start session on %s: %v", bin, err)
	}
	t.Cleanup(func() { s.stopOrFail(t) })
	return s
}

// UseBinary points every later command at bin — the new build in an upgrade
// test, which then restarts the session the way an installed upgrade does.
func (s *Session) UseBinary(bin string) { s.Bin = bin }

// WaitReady blocks until the daemon answers again, e.g. after a restart.
func (s *Session) WaitReady(t *testing.T) {
	t.Helper()
	if err := s.waitReady(); err != nil {
		t.Fatal(err)
	}
}

// BinaryAt builds cmd/rysh as it was at a git ref of this repository — a
// previous release — against rysh-shared at sharedVersion from the local
// module cache, the way the release build pins it. Offline by construction
// (GOPROXY=off): a version that is not cached skips the test rather than
// fetching. The source is a `git archive` in a temp dir, so no worktree is
// registered and the repository is not touched.
func BinaryAt(t *testing.T, ref, sharedVersion string) string {
	t.Helper()
	key := ref + "@" + sharedVersion
	refBinsMu.Lock()
	defer refBinsMu.Unlock()
	if bin, ok := refBins[key]; ok {
		return bin
	}
	// Built once per test process, like Binary, into the OS temp dir.
	dir, err := os.MkdirTemp("", "rysh-daemontest-ref-")
	if err != nil {
		t.Fatal(err)
	}
	root := moduleRoot()
	tarball := filepath.Join(dir, "src.tar")
	if out, err := safegit.Command(context.Background(), "-C", root, "archive", "--format=tar", "-o", tarball, ref).CombinedOutput(); err != nil {
		t.Skipf("daemontest: git archive %s: %v\n%s", ref, err, out)
	}
	if out, err := exec.Command("tar", "-xf", tarball, "-C", dir).CombinedOutput(); err != nil {
		t.Fatalf("untar %s: %v\n%s", ref, err, out)
	}
	// Go's own environment only: the go-macmini overlay exports a -modfile
	// for THIS checkout, which must not leak into the archived one.
	env := append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOPROXY=off",
		"GOPRIVATE=github.com/rysh-ai/*", "GOTOOLCHAIN=local")
	editArgs := []string{"mod", "edit", "-dropreplace=github.com/rysh-ai/rysh-cli-shared",
		"-require=github.com/rysh-ai/rysh-cli-shared@" + sharedVersion}
	if sharedRef, ok := strings.CutPrefix(sharedVersion, "ref:"); ok {
		// rysh-shared at a commit with no published tag (a dev build, like
		// the daemon the founder ran 11-03..11-12): archived from the sibling
		// checkout and used by path.
		sharedDir := filepath.Join(dir, "rysh-shared-src")
		if err := os.MkdirAll(sharedDir, 0o755); err != nil {
			t.Fatal(err)
		}
		sharedTar := filepath.Join(dir, "shared.tar")
		if out, err := safegit.Command(context.Background(), "-C", filepath.Join(root, "..", "rysh-shared"), "archive", "--format=tar", "-o", sharedTar, sharedRef).CombinedOutput(); err != nil {
			t.Skipf("daemontest: git archive rysh-shared %s: %v\n%s", sharedRef, err, out)
		}
		if out, err := exec.Command("tar", "-xf", sharedTar, "-C", sharedDir).CombinedOutput(); err != nil {
			t.Fatalf("untar rysh-shared %s: %v\n%s", sharedRef, err, out)
		}
		editArgs = []string{"mod", "edit", "-replace=github.com/rysh-ai/rysh-cli-shared=./rysh-shared-src"}
	}
	edit := exec.Command("go", editArgs...)
	edit.Dir, edit.Env = dir, env
	if out, err := edit.CombinedOutput(); err != nil {
		t.Fatalf("go mod edit at %s: %v\n%s", ref, err, out)
	}
	bin := filepath.Join(dir, "rysh-at-ref")
	build := exec.Command("go", "build", "-o", bin, "./cmd/rysh")
	build.Dir, build.Env = dir, env
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("daemontest: build %s against rysh-shared %s (offline): %v\n%s", ref, sharedVersion, err, out)
	}
	refBins[key] = bin
	return bin
}

var (
	refBinsMu sync.Mutex
	refBins   = map[string]string{}
)

// stopOrFail stops a test's own session and fails the test when its daemon
// outlived the stop: a leak is a defect of that test, reported where it starts.
func (s *Session) stopOrFail(t *testing.T) {
	if err := s.stop(); err != nil {
		t.Errorf("daemontest: %v", err)
	}
}

// requireSupported skips where a rysh daemon cannot run, or where the caller
// asked for a quick pass.
func requireSupported(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("daemontest: -short skips the live-daemon suite (~40s)")
	}
	if runtime.GOOS == "windows" {
		// Design 085: native Windows panes run on ConPTY, but this live suite
		// has never been run on a Windows host (that test was waived for the
		// release, root-order-100 §4) and its helpers assume Unix processes.
		t.Skip("daemontest: the live-daemon suite is not run on native Windows (design 085)")
	}
}

// start writes an isolated config, spawns a detached daemon and waits for it to
// register.
func start(bin, label, extraYAML string) (*Session, error) {
	return startWith(bin, label, extraYAML, true)
}

// FreshUntrustedWithConfig is FreshWithConfig for a workspace whose config is
// NOT trusted on this machine (WT-3): what a cloned repository looks like.
func FreshUntrustedWithConfig(t *testing.T, extraYAML string) *Session {
	t.Helper()
	requireSupported(t)
	s, err := startWith(Binary(t), "untrusted", extraYAML, false)
	if err != nil {
		t.Fatalf("daemontest: start untrusted session: %v", err)
	}
	t.Cleanup(func() { s.stopOrFail(t) })
	return s
}

func startWith(bin, label, extraYAML string, trusted bool) (*Session, error) {
	dir, err := os.MkdirTemp("", "rysh-daemontest-")
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("dt-%d-%s-%d", os.Getpid(), label, nameCounter.next())

	cfgPath := filepath.Join(dir, "rysh.config.yaml")
	// port 0 asks the kernel for a free port, which is what makes concurrent
	// test daemons (and a developer's own) safe from each other. data_dir is
	// left empty so JetStream storage lands under this directory's .rysh.
	cfg := fmt.Sprintf(`rysh:
  session_name: %q
nats:
  mode: "embedded"
  port: 0
provider:
  name: "claude"
  api_key: ""
`, name) + extraYAML
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	// The test's own config, trusted as a user's would be (WT-3). The daemon
	// inherits RYSH_APPROVALS_FILE, so it reads the same temp file, never the
	// real ~/.rysh.
	if os.Getenv("RYSH_APPROVALS_FILE") == "" {
		_ = os.Setenv("RYSH_APPROVALS_FILE", filepath.Join(os.TempDir(), fmt.Sprintf("rysh-daemontest-approvals-%d", os.Getuid()), "approvals.json"))
	}
	// Nor does a test daemon send the A1 activation report.
	_ = os.Setenv("RYSH_NO_ACTIVATION", "1")
	// Row SK: nor does it install skills into the real HOME.
	_ = os.Setenv("RYSH_NO_SKILLS", "1")
	if trusted {
		if err := config.TrustWorkspace(filepath.Join(dir, ".rysh"), cfgPath); err != nil {
			os.RemoveAll(dir)
			return nil, fmt.Errorf("trust the test workspace: %w", err)
		}
	}

	if err := writeOwner(dir); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}

	s := &Session{Name: name, Dir: dir, Config: cfgPath, Bin: bin}
	register(s)

	// Through run, so a create that hangs is killed at execTimeout instead of
	// waiting with the test binary (a create client once survived its test).
	if out, code, err := s.run("create", name, "--detached"); err != nil || code != 0 {
		_ = s.stop()
		return nil, fmt.Errorf("create session: exit %d, %v\n%s", code, err, out)
	}

	if err := s.waitReady(); err != nil {
		_ = s.stop()
		return nil, err
	}
	return s, nil
}

// waitReady blocks until the daemon answers a command, so a test never races
// the boot. `##tab list` is the cheapest question that proves the whole chain —
// CLI, NATS, WorkspaceActor — is up.
func (s *Session) waitReady() error {
	deadline := time.Now().Add(bootTimeout)
	var last string
	for time.Now().Before(deadline) {
		out, code, err := s.run("exec", "--session", s.Name, "--", "##tab list")
		if err == nil && code == 0 {
			return nil
		}
		last = out
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("session %q did not become ready within %s; last output:\n%s", s.Name, bootTimeout, last)
}

// stop tears the session down: stop the daemon, delete the record, remove the
// directory. Each step is attempted whatever the last did — a test failure must
// not be compounded by a cleanup failure — but a leaked daemon would poison
// later runs, so a daemon still running after `rysh stop` is killed by its
// recorded PID (TerminateDaemon: only after its start time matches, so a
// recycled PID is never signalled). The error says a daemon outlived all that.
func (s *Session) stop() error {
	unregister(s)
	rec, recErr := s.record()
	_, _, _ = s.run("stop", s.Name)
	ours := recErr == nil && rec.PID > 0 && rec.PIDStart != 0
	if ours && sameProcess(rec) {
		_ = session.TerminateDaemon(rec, 3*time.Second)
	}
	_, _, _ = s.run("delete-session", s.Name)
	os.RemoveAll(s.Dir)
	if ours && sameProcess(rec) {
		return fmt.Errorf("session %s: daemon pid %d is still running after stop", s.Name, rec.PID)
	}
	return nil
}

// record reads the session's registry record: the daemon's PID and start time.
func (s *Session) record() (session.Record, error) {
	store, err := session.NewStore(config.LoadFrom(s.Config))
	if err != nil {
		return session.Record{}, err
	}
	return store.Get(s.Name)
}

// sameProcess reports that rec.PID is still the process that wrote rec.
func sameProcess(rec session.Record) bool {
	st, ok := session.ProcessStart(rec.PID)
	return ok && st == rec.PIDStart
}

func register(s *Session) {
	liveMu.Lock()
	defer liveMu.Unlock()
	live = append(live, s)
}

func unregister(s *Session) {
	liveMu.Lock()
	defer liveMu.Unlock()
	for i, l := range live {
		if l == s {
			live = append(live[:i], live[i+1:]...)
			return
		}
	}
}

func liveSessions() []*Session {
	liveMu.Lock()
	defer liveMu.Unlock()
	return append([]*Session(nil), live...)
}

// stopAll stops every session this process started and has not stopped.
func stopAll() {
	for _, s := range liveSessions() {
		if err := s.stop(); err != nil {
			fmt.Fprintf(os.Stderr, "daemontest: %v\n", err)
		}
	}
}

// watchdogDelay is when Main stops the sessions under a -test.timeout of d:
// 30 s before the panic, or at three quarters of a short timeout.
func watchdogDelay(d time.Duration) time.Duration {
	switch {
	case d <= 0:
		return 0
	case d >= 2*time.Minute:
		return d - 30*time.Second
	}
	return d * 3 / 4
}

// writeOwner stamps dir with this test process: its PID and start time.
// Without a start time it writes nothing: a PID alone cannot tell this process
// from a recycled one, and an unowned dir is never swept (qa TL F1).
func writeOwner(dir string) error {
	pid := os.Getpid()
	st, ok := processStart(pid)
	if !ok || st <= 0 {
		return nil
	}
	return os.WriteFile(filepath.Join(dir, ownerFileName), []byte(fmt.Sprintf("%d %d\n", pid, st)), 0o600)
}

// ownerAlive reports whether the test process that owns dir is still running.
// known is false for a directory without a readable owner file, which is never
// swept.
func ownerAlive(dir string) (alive, known bool) {
	data, err := os.ReadFile(filepath.Join(dir, ownerFileName))
	if err != nil {
		return false, false
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return false, false
	}
	pid, err1 := strconv.Atoi(f[0])
	start, err2 := strconv.ParseInt(f[1], 10, 64)
	if err1 != nil || err2 != nil || pid <= 0 || start <= 0 {
		return false, false
	}
	st, ok := processStart(pid)
	return ok && st == start, true
}

var sessionNameLine = regexp.MustCompile(`(?m)^\s*session_name:\s*"([^"]+)"`)

// sweep stops the sessions in the OS temp dir whose owning test process is
// gone, and returns how many. Another run's live sessions are left alone.
func sweep(bin string) int {
	dirs, _ := filepath.Glob(filepath.Join(os.TempDir(), "rysh-daemontest-*"))
	n := 0
	for _, dir := range dirs {
		if strings.HasPrefix(filepath.Base(dir), "rysh-daemontest-bin-") {
			continue
		}
		if alive, known := ownerAlive(dir); !known || alive {
			continue
		}
		cfgPath := filepath.Join(dir, "rysh.config.yaml")
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			continue
		}
		m := sessionNameLine.FindSubmatch(data)
		if m == nil || !strings.HasPrefix(string(m[1]), "dt-") {
			continue
		}
		s := &Session{Name: string(m[1]), Dir: dir, Config: cfgPath, Bin: bin}
		if err := s.stop(); err != nil {
			fmt.Fprintf(os.Stderr, "daemontest: sweep: %v\n", err)
		}
		n++
	}
	return n
}

// run invokes the rysh binary against this session's config.
func (s *Session) run(args ...string) (string, int, error) {
	full := append([]string{"--config", s.Config}, args...)
	cmd := exec.Command(s.Bin, full...)
	cmd.Dir = s.Dir
	// A daemon that inherited the output pipe must not hold this call open.
	cmd.WaitDelay = 2 * time.Second

	done := make(chan struct{})
	var out []byte
	var err error
	go func() {
		out, err = cmd.CombinedOutput()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(execTimeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
		return string(out), -1, fmt.Errorf("timed out after %s: rysh %s", execTimeout, strings.Join(args, " "))
	}

	code := 0
	if err != nil {
		var ee *exec.ExitError
		if asExit(err, &ee) {
			code = ee.ExitCode()
		} else {
			return string(out), -1, err
		}
	}
	return string(out), code, nil
}

// Exec runs a "##" command and returns its output and exit code.
func (s *Session) Exec(t *testing.T, command string) (string, int) {
	t.Helper()
	out, code, err := s.run("exec", "--session", s.Name, "--", command)
	if err != nil {
		t.Fatalf("rysh exec %q: %v\n%s", command, err, out)
	}
	return out, code
}

// MustSucceed asserts a command exits 0, and returns its output.
func (s *Session) MustSucceed(t *testing.T, command string) string {
	t.Helper()
	out, code := s.Exec(t, command)
	if code != 0 {
		t.Errorf("%q exited %d, want 0 — a script would abort here under `set -e`.\n%s",
			command, code, indent(out))
	}
	return out
}

// MustFail asserts a command exits non-zero, and returns its output.
func (s *Session) MustFail(t *testing.T, command string) string {
	t.Helper()
	out, code := s.Exec(t, command)
	if code == 0 {
		t.Errorf("%q exited 0, want non-zero — a script would not notice this failed.\n%s",
			command, indent(out))
	}
	return out
}

// Script writes src to a .rysh file and runs it against this session, returning
// the combined output and exit code.
func (s *Session) Script(t *testing.T, src string, args ...string) (string, int) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.rysh")
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatalf("write script: %v", err)
	}
	// No --allow-attached: a test session is detached, so this exercises the
	// same guard a real script hits rather than routing around it.
	full := append([]string{"script", path, "--session", s.Name, "--"}, args...)
	out, code, err := s.run(full...)
	if err != nil {
		t.Fatalf("rysh script: %v\n%s", err, out)
	}
	return out, code
}

// CLI runs an arbitrary rysh subcommand against this session's config, for
// tests that drive a verb other than exec/script.
func (s *Session) CLI(t *testing.T, args ...string) (string, int) {
	t.Helper()
	out, code, err := s.run(args...)
	if err != nil {
		t.Fatalf("rysh %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out, code
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// moduleRoot finds the directory holding go.mod. It walks up from the working
// directory first: go test runs each package's tests in that package's
// directory, inside the module, whichever package uses the fixture. The source
// path of this file is the fallback only when it is absolute: under go test
// -trimpath it is module-relative and would name the package directory.
func moduleRoot() string {
	if wd, err := os.Getwd(); err == nil {
		if dir, ok := findGoMod(wd); ok {
			return dir
		}
	}
	if _, file, _, ok := runtime.Caller(0); ok && filepath.IsAbs(file) {
		if dir, ok := findGoMod(filepath.Dir(file)); ok {
			return dir
		}
	}
	return "."
}

// findGoMod walks up from dir, at most 10 levels, to a directory holding go.mod.
func findGoMod(dir string) (string, bool) {
	for i := 0; i < 10; i++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", false
}

// sanitize reduces a test name to something usable in a session name.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 24 {
		out = out[:24]
	}
	if out == "" {
		out = "test"
	}
	return out
}

// indent shifts command output right so it reads as evidence under a failure.
func indent(s string) string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return "    (no output)"
	}
	return "    " + strings.ReplaceAll(s, "\n", "\n    ")
}

func asExit(err error, target **exec.ExitError) bool {
	ee, ok := err.(*exec.ExitError)
	if ok {
		*target = ee
	}
	return ok
}

// atomic64 is a tiny counter; sync/atomic would do but this keeps the
// dependency surface of a test fixture at zero.
type atomic64 struct {
	mu sync.Mutex
	n  int64
}

func (a *atomic64) next() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.n++
	return a.n
}
