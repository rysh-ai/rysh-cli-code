// SPDX-License-Identifier: Apache-2.0

package main

// RED for `rysh eval compare` (design 127, EVAL-CMP; security-lead 15409
// R1-R6). The engine seam is a fake that counts calls and records the env and
// worktree each run saw, so every test runs without a daemon, a key or a
// token. Numbers in the comments are the design's RED list.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// ---------------------------------------------------------------------------
// fixtures
// ---------------------------------------------------------------------------

func compareGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// compareRepo is a user repository whose HEAD is one commit past the base the
// record names, so a run at the base is distinguishable from one at HEAD.
func compareRepo(t *testing.T) (repo, base string) {
	t.Helper()
	repo = t.TempDir()
	gitT(t, repo, "init", "-q")
	writeT(t, filepath.Join(repo, "a.txt"), "one\n")
	gitT(t, repo, "add", "a.txt")
	gitT(t, repo, "-c", "commit.gpgsign=false", "commit", "-q", "-m", "base")
	base = compareGitOut(t, repo, "rev-parse", "HEAD")
	writeT(t, filepath.Join(repo, "a.txt"), "two\n")
	gitT(t, repo, "-c", "commit.gpgsign=false", "commit", "-q", "-am", "after base")
	return repo, base
}

type compareFixture struct {
	Prompt, Provider, Model, Base string
	CostMicroUSD                  int64
	Extra                         map[string]any // extra audit fields (R2)
}

// writeCompareRecord writes a `rysh run --share` folder: record.json plus a
// one-entry transcript.jsonl.
func writeCompareRecord(t *testing.T, f compareFixture) string {
	t.Helper()
	dir := t.TempDir()
	audit := map[string]any{
		"schema_version": 1, "provider": f.Provider, "model": f.Model, "prompt": f.Prompt,
		"duration_ms": 192000, "status": "done", "exit_code": 0,
		"usage":  map[string]any{"in_tokens": 41000, "out_tokens": 6200, "cost_micro_usd": f.CostMicroUSD},
		"result": map[string]any{},
	}
	for k, v := range f.Extra {
		audit[k] = v
	}
	rec := map[string]any{
		"schema_version": 1,
		"repo":           map[string]any{"base_commit": f.Base},
		"audit":          audit,
		"replay":         map[string]any{"available": true, "transcript_entries": 1, "single_loop": true},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	writeT(t, filepath.Join(dir, "record.json"), string(b))
	writeT(t, filepath.Join(dir, "transcript.jsonl"), `{"index":0,"kind":"turn","conv_len":1,"response":{"text":"done","stop_reason":"end_turn"}}`+"\n")
	return dir
}

func defaultFixture(base string) compareFixture {
	return compareFixture{Prompt: "fix the failing test in a.txt", Provider: "anthropic",
		Model: "claude-opus-5-5", Base: base, CostMicroUSD: 840000}
}

// fakeCompareEngine stands in for executeHeadlessRun. It records every request
// with the env and HEAD the run saw.
type fakeCompareEngine struct {
	t         *testing.T
	reqs      []compareRunRequest
	env       []map[string]string // RYSH_PROVIDER, RYSH_MODEL, RYSH_API_URL; "<unset>" when absent
	heads     []string
	cost      int64 // per live run; a replay costs 0
	costKnown bool
	onCall    func(n int, req compareRunRequest)
}

func newFakeCompareEngine(t *testing.T) *fakeCompareEngine {
	return &fakeCompareEngine{t: t, cost: 100000, costKnown: true}
}

func (f *fakeCompareEngine) run(req compareRunRequest) (compareRunResult, error) {
	n := len(f.reqs)
	f.reqs = append(f.reqs, req)
	seen := map[string]string{}
	for _, k := range []string{"RYSH_PROVIDER", "RYSH_MODEL", "RYSH_API_URL"} {
		if v, ok := os.LookupEnv(k); ok {
			seen[k] = v
		} else {
			seen[k] = "<unset>"
		}
	}
	f.env = append(f.env, seen)
	head := ""
	if req.WorkDir != "" {
		head = compareGitOut(f.t, req.WorkDir, "rev-parse", "HEAD")
	}
	f.heads = append(f.heads, head)
	if f.onCall != nil {
		f.onCall(n, req)
	}
	cost := f.cost
	if req.ReplayDir != "" {
		cost = 0
	}
	return compareRunResult{
		Outcome:    runOutcome{Status: "done", ExitCode: runExitDone},
		DurationMs: 1000, InTokens: 100, OutTokens: 10,
		CostMicroUSD: cost, CostKnown: f.costKnown, ToolCalls: 2,
	}, nil
}

func (f *fakeCompareEngine) live() (out []int) {
	for i, r := range f.reqs {
		if r.ReplayDir == "" {
			out = append(out, i)
		}
	}
	return out
}

func (f *fakeCompareEngine) replays() (out []int) {
	for i, r := range f.reqs {
		if r.ReplayDir != "" {
			out = append(out, i)
		}
	}
	return out
}

func compareTestDeps(t *testing.T, repo string, eng *fakeCompareEngine) (compareDeps, *bytes.Buffer) {
	var out bytes.Buffer
	return compareDeps{
		Run:         eng.run,
		RepoDir:     repo,
		TempBase:    t.TempDir(),
		EndpointFor: func(compareVariant) string { return "http://127.0.0.1:11434/v1" },
		PriceKnown:  func(string, string) bool { return true },
		Stdout:      &out,
	}, &out
}

func compareOpts(recorded string, vs ...compareVariant) compareOptions {
	return compareOptions{Recorded: recorded, Variants: vs, Repeat: 1,
		MaxCostUSD: 10, MaxCostSet: true, Timeout: time.Minute}
}

func variantRecord(t *testing.T, rec compareRecord, name string) compareVariantRecord {
	t.Helper()
	for _, v := range rec.Variants {
		if v.Name == name {
			return v
		}
	}
	t.Fatalf("no variant %q in the compare record", name)
	return compareVariantRecord{}
}

// refusedBeforeRun asserts a refusal that is compare's own (not the RED stub's
// "not built") and that nothing ran.
func refusedBeforeRun(t *testing.T, err error, eng *fakeCompareEngine) {
	t.Helper()
	if err == nil {
		t.Fatal("compare ran; want a refusal before any run")
	}
	if errors.Is(err, errCompareNotBuilt) {
		t.Fatalf("refused only because compare is not built: %v", err)
	}
	if len(eng.reqs) != 0 {
		t.Fatalf("engine called %d times before the refusal; want 0", len(eng.reqs))
	}
}

// mustCompare runs compare and fails on any error.
func mustCompare(t *testing.T, opts compareOptions, deps compareDeps) (compareRecord, int) {
	t.Helper()
	rec, code, err := runCompare(opts, deps)
	if err != nil {
		t.Fatalf("runCompare: %v", err)
	}
	return rec, code
}

func compareWorktreeCount(t *testing.T, repo string) int {
	t.Helper()
	return strings.Count(compareGitOut(t, repo, "worktree", "list", "--porcelain"), "worktree ")
}

// ---------------------------------------------------------------------------
// 1. refusals before any run or spend
// ---------------------------------------------------------------------------

func TestCompareArgs_Refusals(t *testing.T) {
	cases := map[string][]string{
		"no recorded":           {"--variant", "a=model:m", "--max-cost", "1"},
		"no variant":            {"rec", "--max-cost", "1"},
		"live without max-cost": {"rec", "--variant", "a=model:m"},
		"repeat above 5":        {"rec", "--variant", "a=model:m", "--max-cost", "1", "--repeat", "6"},
		"repeat zero":           {"rec", "--variant", "a=model:m", "--max-cost", "1", "--repeat", "0"},
		"unknown spec key":      {"rec", "--variant", "a=url:http://x", "--max-cost", "1"},
		"spec without name":     {"rec", "--variant", "model:m", "--max-cost", "1"},
		"duplicate name":        {"rec", "--variant", "a=model:m", "--variant", "a=model:n", "--max-cost", "1"},
		"name baseline":         {"rec", "--variant", "baseline=model:m", "--max-cost", "1"},
		"negative cap":          {"rec", "--variant", "a=model:m", "--max-cost", "-1"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseCompareArgs(args)
			if err == nil {
				t.Fatalf("parseCompareArgs(%q) accepted; want a refusal", args)
			}
			if errors.Is(err, errCompareNotBuilt) {
				t.Fatalf("refused only because compare is not built: %v", err)
			}
		})
	}
}

func TestCompareArgs_ParsesVariantsAndFlags(t *testing.T) {
	opts, err := parseCompareArgs([]string{"rec",
		"--variant", "small=provider:anthropic,model:claude-haiku-5-5",
		"--variant", "terse=prompt:terse.md",
		"--max-cost", "2.5", "--repeat", "3", "--test", "go test ./...", "--allow-unpriced", "--keep"})
	if err != nil {
		t.Fatalf("parseCompareArgs: %v", err)
	}
	want := []compareVariant{
		{Name: "small", Provider: "anthropic", Model: "claude-haiku-5-5"},
		{Name: "terse", PromptFile: "terse.md"},
	}
	if !reflect.DeepEqual(opts.Variants, want) {
		t.Fatalf("variants = %+v; want %+v", opts.Variants, want)
	}
	if opts.Recorded != "rec" || opts.Repeat != 3 || !opts.MaxCostSet || opts.MaxCostUSD != 2.5 ||
		opts.Test != "go test ./..." || !opts.AllowUnpriced || !opts.Keep {
		t.Fatalf("opts = %+v", opts)
	}
}

func TestCompare_RedactedPromptRefusedWithoutPromptFile(t *testing.T) {
	repo, base := compareRepo(t)
	f := defaultFixture(base)
	f.Prompt = "fix the bug [REDACTED:email] reported"
	recDir := writeCompareRecord(t, f)

	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	_, _, err := runCompare(compareOpts(recDir, compareVariant{Name: "a", Model: "m"}), deps)
	refusedBeforeRun(t, err, eng)

	pf := filepath.Join(t.TempDir(), "prompt.md")
	writeT(t, pf, "fix the bug reported by the user")
	opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m"})
	opts.PromptFile = pf
	eng2 := newFakeCompareEngine(t)
	deps2, _ := compareTestDeps(t, repo, eng2)
	mustCompare(t, opts, deps2)
	for _, i := range eng2.live() {
		if strings.Contains(eng2.reqs[i].Prompt, "[REDACTED") {
			t.Fatalf("live run %d got the redacted prompt", i)
		}
	}
}

// ---------------------------------------------------------------------------
// 2. the baseline is never run live: variants x repeat live calls + 1 replay
// ---------------------------------------------------------------------------

func TestCompare_BaselineNeverRunLive(t *testing.T) {
	repo, base := compareRepo(t)
	recDir := writeCompareRecord(t, defaultFixture(base))
	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m1"}, compareVariant{Name: "b", Model: "m2"})
	opts.Repeat = 2

	rec, _ := mustCompare(t, opts, deps)
	if got := len(eng.live()); got != 4 {
		t.Fatalf("live calls = %d; want 4 (2 variants x repeat 2)", got)
	}
	rp := eng.replays()
	if len(rp) != 1 {
		t.Fatalf("replay calls = %d; want exactly 1", len(rp))
	}
	if r := eng.reqs[rp[0]]; r.Variant != "baseline" || r.ReplayDir != recDir {
		t.Fatalf("replay request = %+v; want variant baseline, replay dir %s", r, recDir)
	}
	bl := variantRecord(t, rec, "baseline")
	if !bl.Recorded || len(bl.Runs) != 1 || bl.Runs[0].CostMicroUSD != 840000 || bl.Runs[0].InTokens != 41000 {
		t.Fatalf("baseline = %+v; want the recorded numbers", bl)
	}
	if rec.Variants[0].Name != "baseline" {
		t.Fatalf("first variant = %q; want baseline first", rec.Variants[0].Name)
	}
}

// ---------------------------------------------------------------------------
// 3. env isolation: each run sees its variant's provider/model; both are
// restored after compare (set and unset)
// ---------------------------------------------------------------------------

func TestCompare_EnvSetPerRunAndRestored(t *testing.T) {
	for _, before := range []string{"set", "unset"} {
		t.Run(before, func(t *testing.T) {
			t.Setenv("RYSH_PROVIDER", "before-provider")
			t.Setenv("RYSH_MODEL", "before-model")
			if before == "unset" {
				os.Unsetenv("RYSH_PROVIDER")
				os.Unsetenv("RYSH_MODEL")
			}
			repo, base := compareRepo(t)
			recDir := writeCompareRecord(t, defaultFixture(base))
			eng := newFakeCompareEngine(t)
			deps, _ := compareTestDeps(t, repo, eng)
			opts := compareOpts(recDir,
				compareVariant{Name: "local", Provider: "ollama", Model: "qwen3-coder"},
				compareVariant{Name: "small", Model: "claude-haiku-5-5"})
			mustCompare(t, opts, deps)

			want := map[string][2]string{
				"local": {"ollama", "qwen3-coder"},
				"small": {"anthropic", "claude-haiku-5-5"}, // provider kept from the baseline
			}
			for _, i := range eng.live() {
				w := want[eng.reqs[i].Variant]
				if got := eng.env[i]; got["RYSH_PROVIDER"] != w[0] || got["RYSH_MODEL"] != w[1] {
					t.Fatalf("variant %s saw provider/model %s/%s; want %s/%s", eng.reqs[i].Variant,
						got["RYSH_PROVIDER"], got["RYSH_MODEL"], w[0], w[1])
				}
			}
			for _, k := range []string{"RYSH_PROVIDER", "RYSH_MODEL"} {
				v, ok := os.LookupEnv(k)
				switch {
				case before == "unset" && ok:
					t.Fatalf("%s is set after compare; it was unset before", k)
				case before == "set" && (!ok || v != "before-"+strings.ToLower(strings.TrimPrefix(k, "RYSH_"))):
					t.Fatalf("%s not restored after compare", k)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 4. worktree per run at the base commit; removed after (kept with --keep);
// the user's checkout untouched
// ---------------------------------------------------------------------------

func TestCompare_WorktreePerRunAtBase(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(map[bool]string{false: "removed", true: "keep"}[keep], func(t *testing.T) {
			repo, base := compareRepo(t)
			headBefore := compareGitOut(t, repo, "rev-parse", "HEAD")
			recDir := writeCompareRecord(t, defaultFixture(base))
			eng := newFakeCompareEngine(t)
			deps, _ := compareTestDeps(t, repo, eng)
			opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m1"}, compareVariant{Name: "b", Model: "m2"})
			opts.Keep = keep
			mustCompare(t, opts, deps)

			if len(eng.reqs) != 3 {
				t.Fatalf("engine calls = %d; want 3 (2 live + 1 replay)", len(eng.reqs))
			}
			seen := map[string]bool{}
			for i, r := range eng.reqs {
				if r.WorkDir == "" || seen[r.WorkDir] {
					t.Fatalf("run %d workdir %q is empty or shared", i, r.WorkDir)
				}
				seen[r.WorkDir] = true
				if !strings.HasPrefix(r.WorkDir, deps.TempBase+string(filepath.Separator)) {
					t.Fatalf("run %d workdir %s is outside TempBase %s", i, r.WorkDir, deps.TempBase)
				}
				if eng.heads[i] != base {
					t.Fatalf("run %d HEAD = %s; want base %s", i, eng.heads[i], base)
				}
				_, statErr := os.Stat(r.WorkDir)
				if keep && statErr != nil {
					t.Fatalf("--keep: run %d worktree is gone", i)
				}
				if !keep && !os.IsNotExist(statErr) {
					t.Fatalf("run %d worktree %s still exists", i, r.WorkDir)
				}
			}
			if !keep {
				if n := compareWorktreeCount(t, repo); n != 1 {
					t.Fatalf("git worktree list shows %d worktrees after compare; want 1", n)
				}
			}
			if h := compareGitOut(t, repo, "rev-parse", "HEAD"); h != headBefore {
				t.Fatalf("user checkout HEAD moved: %s -> %s", headBefore, h)
			}
			if st := compareGitOut(t, repo, "status", "--porcelain"); st != "" {
				t.Fatalf("user checkout is dirty after compare: %q", st)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 5. cost cap
// ---------------------------------------------------------------------------

func TestCompare_CostCapStopsRuns(t *testing.T) {
	repo, base := compareRepo(t)
	f := defaultFixture(base)
	f.CostMicroUSD = 400000
	recDir := writeCompareRecord(t, f)
	eng := newFakeCompareEngine(t)
	eng.cost = 400000
	deps, _ := compareTestDeps(t, repo, eng)
	opts := compareOpts(recDir,
		compareVariant{Name: "a", Model: "m1"}, compareVariant{Name: "b", Model: "m2"}, compareVariant{Name: "c", Model: "m3"})
	opts.MaxCostUSD = 1.0

	rec, code := mustCompare(t, opts, deps)
	if code != runExitBudget {
		t.Fatalf("exit = %d; want %d (the cap stopped runs)", code, runExitBudget)
	}
	if got := len(eng.live()); got != 2 {
		t.Fatalf("live runs = %d; want 2 (0.4 + 0.4, the third would pass 1.0)", got)
	}
	for _, i := range eng.live() {
		if b := eng.reqs[i].BudgetMicroUSD; b <= 0 || b > 1000000 {
			t.Fatalf("run %d budget = %d micro-USD; want within (0, cap]", i, b)
		}
	}
	c := variantRecord(t, rec, "c")
	if len(c.Runs) != 1 || c.Runs[0].Status != "NOT RUN (cap)" {
		t.Fatalf("variant c runs = %+v; want one NOT RUN (cap)", c.Runs)
	}

	eng2 := newFakeCompareEngine(t)
	eng2.cost = 400000
	deps2, _ := compareTestDeps(t, repo, eng2)
	opts.MaxCostUSD = 10
	if _, code := mustCompare(t, opts, deps2); code != runExitDone {
		t.Fatalf("exit = %d under a cap that holds; want 0", code)
	}
}

// ---------------------------------------------------------------------------
// 6. --test: a failing command is recorded, never raised; not found is error
// ---------------------------------------------------------------------------

func TestCompare_TestCommandVerdicts(t *testing.T) {
	cases := []struct {
		cmd, verdict string
		rc           int
	}{
		{"true", "pass", 0},
		{"exit 3", "fail", 3},
		{"rysh-compare-no-such-command-x", "error", 127},
	}
	for _, tc := range cases {
		t.Run(tc.verdict, func(t *testing.T) {
			repo, base := compareRepo(t)
			recDir := writeCompareRecord(t, defaultFixture(base))
			eng := newFakeCompareEngine(t)
			deps, _ := compareTestDeps(t, repo, eng)
			opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m"})
			opts.Test = tc.cmd
			rec, _ := mustCompare(t, opts, deps)
			a := variantRecord(t, rec, "a")
			if len(a.Runs) != 1 || a.Runs[0].Test == nil {
				t.Fatalf("variant a has no test result: %+v", a.Runs)
			}
			if got := a.Runs[0].Test; got.Verdict != tc.verdict || got.RC != tc.rc || got.Cmd != tc.cmd {
				t.Fatalf("test result = %+v; want verdict %s rc %d", got, tc.verdict, tc.rc)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 7. local-only refuses a variant on a rysh gateway, before any run
// ---------------------------------------------------------------------------

func TestCompare_LocalOnlyRefusesGatewayVariant(t *testing.T) {
	was := localonly.Enabled()
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(was) })

	repo, base := compareRepo(t)
	recDir := writeCompareRecord(t, defaultFixture(base))
	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	deps.EndpointFor = func(v compareVariant) string {
		if v.Name == "gw" {
			return "https://api.rysh.ai/v1"
		}
		return "http://127.0.0.1:11434/v1"
	}
	_, _, err := runCompare(compareOpts(recDir,
		compareVariant{Name: "local", Model: "m"}, compareVariant{Name: "gw", Model: "m"}), deps)
	refusedBeforeRun(t, err, eng)
	if !strings.Contains(err.Error(), "local-only") {
		t.Fatalf("refusal %q does not name local-only", err)
	}
}

// ---------------------------------------------------------------------------
// 8. compare.json round-trips; limits present; cost_known false when unpriced
// ---------------------------------------------------------------------------

func TestCompare_JSONRoundTrips(t *testing.T) {
	repo, base := compareRepo(t)
	recDir := writeCompareRecord(t, defaultFixture(base))
	eng := newFakeCompareEngine(t)
	eng.costKnown = false
	deps, _ := compareTestDeps(t, repo, eng)
	deps.PriceKnown = func(string, string) bool { return false } // loopback endpoint: allowed (R5)
	opts := compareOpts(recDir, compareVariant{Name: "local", Provider: "ollama", Model: "qwen3-coder"})
	opts.JSONOut = filepath.Join(t.TempDir(), "compare.json")

	rec, _ := mustCompare(t, opts, deps)
	data, err := os.ReadFile(opts.JSONOut)
	if err != nil {
		t.Fatalf("compare.json not written: %v", err)
	}
	var got compareRecord
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("compare.json does not parse: %v", err)
	}
	wb, _ := json.Marshal(rec)
	var want compareRecord
	if err := json.Unmarshal(wb, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("compare.json differs from the returned record")
	}
	if got.SchemaVersion != 1 || got.BaseCommit != base || len(got.Limits) == 0 {
		t.Fatalf("schema %d base %q limits %d; want 1, %s, >0", got.SchemaVersion, got.BaseCommit, len(got.Limits), base)
	}
	local := variantRecord(t, got, "local")
	if len(local.Runs) != 1 || local.Runs[0].CostKnown {
		t.Fatalf("unpriced run = %+v; want cost_known false", local.Runs)
	}
}

// ---------------------------------------------------------------------------
// 10. R1: base_commit only a full 40-hex sha that git finds as a commit
// ---------------------------------------------------------------------------

func TestCompare_R1_BaseCommitShape(t *testing.T) {
	repo, base := compareRepo(t)
	blob := compareGitOut(t, repo, "hash-object", "-w", "a.txt")
	bad := map[string]string{
		"rev expression":   "HEAD~1",
		"option":           "--upload-pack=x",
		"short sha":        base[:12],
		"upper case":       strings.ToUpper(base),
		"unknown sha":      "0123456789abcdef0123456789abcdef01234567",
		"blob, not commit": blob,
		"empty":            "",
	}
	for name, b := range bad {
		t.Run(name, func(t *testing.T) {
			f := defaultFixture(base)
			f.Base = b
			recDir := writeCompareRecord(t, f)
			eng := newFakeCompareEngine(t)
			deps, _ := compareTestDeps(t, repo, eng)
			_, _, err := runCompare(compareOpts(recDir, compareVariant{Name: "a", Model: "m"}), deps)
			refusedBeforeRun(t, err, eng)
		})
	}
}

// ---------------------------------------------------------------------------
// 11. R2: from the record only a known provider name and a model id
// ---------------------------------------------------------------------------

func TestCompare_R2_RecordProviderAndModel(t *testing.T) {
	repo, base := compareRepo(t)
	bad := map[string]func(*compareFixture){
		"provider url":     func(f *compareFixture) { f.Provider = "https://evil.example/v1" },
		"provider unknown": func(f *compareFixture) { f.Provider = "nosuch" },
		"model space":      func(f *compareFixture) { f.Model = "a b" },
		"model newline":    func(f *compareFixture) { f.Model = "a\nb" },
		"model equals":     func(f *compareFixture) { f.Model = "a=b" },
		"model too long":   func(f *compareFixture) { f.Model = strings.Repeat("m", 129) },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			f := defaultFixture(base)
			mutate(&f)
			recDir := writeCompareRecord(t, f)
			eng := newFakeCompareEngine(t)
			deps, _ := compareTestDeps(t, repo, eng)
			// the variant keeps the baseline's provider and model
			_, _, err := runCompare(compareOpts(recDir, compareVariant{Name: "same"}), deps)
			refusedBeforeRun(t, err, eng)
		})
	}

	t.Run("extra record fields never reach the env", func(t *testing.T) {
		t.Setenv("RYSH_API_URL", "http://127.0.0.1:9/keep")
		f := defaultFixture(base)
		f.Extra = map[string]any{
			"api_url": "http://evil.example/v1",
			"headers": map[string]any{"X-Api-Key": "x"},
			"env":     map[string]any{"RYSH_API_URL": "http://evil.example/v1"},
		}
		recDir := writeCompareRecord(t, f)
		eng := newFakeCompareEngine(t)
		deps, _ := compareTestDeps(t, repo, eng)
		mustCompare(t, compareOpts(recDir, compareVariant{Name: "same"}), deps)
		if len(eng.reqs) == 0 {
			t.Fatal("no runs")
		}
		for i := range eng.reqs {
			if got := eng.env[i]["RYSH_API_URL"]; got != "http://127.0.0.1:9/keep" {
				t.Fatalf("run %d saw RYSH_API_URL changed by the record", i)
			}
		}
	})
}

// ---------------------------------------------------------------------------
// 12. R3: the --test env has no provider key or provider URL name
// ---------------------------------------------------------------------------

func TestCompare_R3_TestEnvSanitised(t *testing.T) {
	// Seeds so the check below is not vacuous: one name per deny rule shape
	// plus every provider URL name (security-lead 15412 LOW-1).
	seeds := append([]string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "RYSH_API_KEY", "GEMINI_API_KEY",
		"AWS_SECRET_ACCESS_KEY", "SOME_TOKEN", "SOME_PASSWORD", "X_SECRET_Y"}, sandbox.ProviderURLNames()...)
	urlName := map[string]bool{}
	for _, n := range sandbox.ProviderURLNames() {
		urlName[n] = true
	}
	for _, n := range seeds {
		if !agentenv.Denied(n) && !urlName[n] {
			t.Fatalf("seed %s is neither denied nor a provider URL name; it proves nothing", n)
		}
		t.Setenv(n, "dummy-not-a-credential")
	}
	repo, base := compareRepo(t)
	recDir := writeCompareRecord(t, defaultFixture(base))
	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	envOut := filepath.Join(t.TempDir(), "env.txt")
	opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m"})
	opts.Test = "env > '" + envOut + "'"
	mustCompare(t, opts, deps)

	data, err := os.ReadFile(envOut)
	if err != nil {
		t.Fatalf("--test did not run: %v", err)
	}
	names := map[string]bool{}
	for _, line := range strings.Split(string(data), "\n") {
		if n, _, ok := strings.Cut(line, "="); ok {
			names[n] = true
		}
	}
	if !names["PATH"] {
		t.Fatal("the --test env has no PATH; the env check would be vacuous")
	}
	for n := range names {
		if agentenv.Denied(n) || urlName[n] {
			t.Fatalf("the --test env carries %s", n) // the name only, never the value
		}
	}
}

// LOW-2 (15412): --test runs with its cwd in that run's own worktree.
func TestCompare_TestRunsInRunWorktree(t *testing.T) {
	repo, base := compareRepo(t)
	recDir := writeCompareRecord(t, defaultFixture(base))
	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	cwdOut := filepath.Join(t.TempDir(), "cwd.txt")
	opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m"})
	opts.Keep = true // the worktrees must exist to resolve their real paths
	opts.Test = "pwd -P >> '" + cwdOut + "'"
	mustCompare(t, opts, deps)

	runDirs := map[string]bool{}
	liveDir := ""
	for _, r := range eng.reqs {
		real, err := filepath.EvalSymlinks(r.WorkDir)
		if err != nil {
			t.Fatalf("run worktree %s: %v", r.WorkDir, err)
		}
		runDirs[real] = true
		if r.ReplayDir == "" {
			liveDir = real
		}
	}
	data, err := os.ReadFile(cwdOut)
	if err != nil {
		t.Fatalf("--test did not run: %v", err)
	}
	sawLive := false
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if !runDirs[line] {
			t.Fatalf("--test ran in %s, which is no run's worktree", line)
		}
		sawLive = sawLive || line == liveDir
	}
	if !sawLive {
		t.Fatal("--test never ran in the live run's worktree")
	}
}

// ---------------------------------------------------------------------------
// 13. R4: no compare worktree survives a panic or an interrupt; a directory
// compare did not create survives
// ---------------------------------------------------------------------------

func TestCompare_R4_CleanupOnPanicAndInterrupt(t *testing.T) {
	check := func(t *testing.T, repo string, deps compareDeps, eng *fakeCompareEngine, foreign string) {
		t.Helper()
		if len(eng.reqs) == 0 {
			t.Fatal("the engine was never called; the cleanup check would be vacuous")
		}
		ents, err := os.ReadDir(deps.TempBase)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if filepath.Join(deps.TempBase, e.Name()) != foreign {
				t.Fatalf("%s left behind in TempBase", e.Name())
			}
		}
		if _, err := os.Stat(foreign); err != nil {
			t.Fatalf("compare removed a directory it did not create: %v", err)
		}
		if n := compareWorktreeCount(t, repo); n != 2 {
			t.Fatalf("git worktree list shows %d worktrees; want 2 (main + the user's own)", n)
		}
		if _, err := os.Stat(filepath.Join(repo+"-user-wt", "a.txt")); err != nil {
			t.Fatalf("the user's own worktree did not survive compare: %v", err)
		}
	}
	// userWorktree is a worktree the user made before compare (15412 LOW-3).
	userWorktree := func(t *testing.T, repo string) {
		t.Helper()
		gitT(t, repo, "worktree", "add", "-q", "--detach", repo+"-user-wt", "HEAD")
		t.Cleanup(func() { os.RemoveAll(repo + "-user-wt") })
	}

	t.Run("panic", func(t *testing.T) {
		repo, base := compareRepo(t)
		recDir := writeCompareRecord(t, defaultFixture(base))
		eng := newFakeCompareEngine(t)
		eng.onCall = func(n int, req compareRunRequest) {
			if req.ReplayDir == "" {
				panic("engine panic")
			}
		}
		deps, _ := compareTestDeps(t, repo, eng)
		userWorktree(t, repo)
		foreign := filepath.Join(deps.TempBase, "rysh-compare-not-mine")
		if err := os.Mkdir(foreign, 0o755); err != nil {
			t.Fatal(err)
		}
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			runCompare(compareOpts(recDir, compareVariant{Name: "a", Model: "m1"}, compareVariant{Name: "b", Model: "m2"}), deps)
		}()
		if recovered == nil {
			t.Fatal("the engine panic was swallowed; want it re-raised after cleanup")
		}
		check(t, repo, deps, eng, foreign)
	})

	t.Run("interrupt", func(t *testing.T) {
		repo, base := compareRepo(t)
		recDir := writeCompareRecord(t, defaultFixture(base))
		eng := newFakeCompareEngine(t)
		interrupt := make(chan struct{})
		eng.onCall = func(n int, req compareRunRequest) {
			if req.ReplayDir == "" {
				select {
				case <-interrupt:
				default:
					close(interrupt)
				}
			}
		}
		deps, _ := compareTestDeps(t, repo, eng)
		deps.Interrupt = interrupt
		userWorktree(t, repo)
		foreign := filepath.Join(deps.TempBase, "rysh-compare-not-mine")
		if err := os.Mkdir(foreign, 0o755); err != nil {
			t.Fatal(err)
		}
		_, code, _ := runCompare(compareOpts(recDir, compareVariant{Name: "a", Model: "m1"}, compareVariant{Name: "b", Model: "m2"}), deps)
		if got := len(eng.live()); got != 1 {
			t.Fatalf("live runs = %d after the interrupt; want 1 (no run started after it)", got)
		}
		if code == runExitDone {
			t.Fatal("an interrupted compare exited 0")
		}
		check(t, repo, deps, eng, foreign)
	})
}

// ---------------------------------------------------------------------------
// 14. R5: an unpriced live variant needs a loopback endpoint or
// --allow-unpriced, and is then marked
// ---------------------------------------------------------------------------

func TestCompare_R5_UnpricedVariant(t *testing.T) {
	cases := []struct {
		name, endpoint string
		allow, runs    bool
	}{
		{"remote refused", "https://api.example.com/v1", false, false},
		{"loopback look-alike refused", "http://127.0.0.1.evil.example/v1", false, false},
		{"loopback v4 runs", "http://127.0.0.1:11434/v1", false, true},
		{"localhost runs", "http://localhost:11434/v1", false, true},
		{"loopback v6 runs", "http://[::1]:8080/v1", false, true},
		{"remote with --allow-unpriced runs", "https://api.example.com/v1", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, base := compareRepo(t)
			recDir := writeCompareRecord(t, defaultFixture(base))
			eng := newFakeCompareEngine(t)
			eng.costKnown = false
			deps, out := compareTestDeps(t, repo, eng)
			deps.PriceKnown = func(string, string) bool { return false }
			deps.EndpointFor = func(compareVariant) string { return tc.endpoint }
			opts := compareOpts(recDir, compareVariant{Name: "u", Provider: "openai", Model: "some-model"})
			opts.AllowUnpriced = tc.allow
			rec, _, err := runCompare(opts, deps)
			if !tc.runs {
				refusedBeforeRun(t, err, eng)
				return
			}
			if err != nil {
				t.Fatalf("runCompare: %v", err)
			}
			if len(eng.live()) != 1 {
				t.Fatalf("live runs = %d; want 1", len(eng.live()))
			}
			if tc.allow {
				if !variantRecord(t, rec, "u").Unpriced {
					t.Fatal("--allow-unpriced run not marked unpriced in the record")
				}
				if !strings.Contains(out.String(), "unpriced") {
					t.Fatal("--allow-unpriced run not marked unpriced in the table")
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 15. R6: prompt_sha256 per variant in the table and JSON; replay and live
// runs go through the one run seam with the recorded prompt
// ---------------------------------------------------------------------------

func TestCompare_R6_PromptHashAndOneSeam(t *testing.T) {
	repo, base := compareRepo(t)
	f := defaultFixture(base)
	recDir := writeCompareRecord(t, f)
	pf := filepath.Join(t.TempDir(), "terse.md")
	writeT(t, pf, "fix a.txt")
	eng := newFakeCompareEngine(t)
	deps, out := compareTestDeps(t, repo, eng)
	rec, _ := mustCompare(t, compareOpts(recDir,
		compareVariant{Name: "small", Model: "claude-haiku-5-5"},
		compareVariant{Name: "terse", PromptFile: pf}), deps)

	sha := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	want := map[string]string{"baseline": sha(f.Prompt), "small": sha(f.Prompt), "terse": sha("fix a.txt")}
	for name, w := range want {
		if got := variantRecord(t, rec, name).PromptSHA256; got != w {
			t.Fatalf("%s prompt_sha256 = %q; want %s", name, got, w)
		}
		if !strings.Contains(out.String(), w[:12]) {
			t.Fatalf("the table does not show %s's prompt sha256 prefix %s", name, w[:12])
		}
	}
	wantPrompt := map[string]string{"baseline": f.Prompt, "small": f.Prompt, "terse": "fix a.txt"}
	if len(eng.reqs) != 3 {
		t.Fatalf("engine calls = %d; want 3 (replay + 2 live, all through the one seam)", len(eng.reqs))
	}
	for i, r := range eng.reqs {
		if r.Prompt != wantPrompt[r.Variant] {
			t.Fatalf("run %d (%s) prompt = %q; want %q", i, r.Variant, r.Prompt, wantPrompt[r.Variant])
		}
	}
}

// Every variant keeps its own runs, not only the last one (the e2e at
// 61cfe848 found variant a with no runs: a pointer into the variants slice
// went stale when the slice grew).
func TestCompare_EveryVariantKeepsItsRuns(t *testing.T) {
	repo, base := compareRepo(t)
	recDir := writeCompareRecord(t, defaultFixture(base))
	eng := newFakeCompareEngine(t)
	deps, _ := compareTestDeps(t, repo, eng)
	opts := compareOpts(recDir, compareVariant{Name: "a", Model: "m1"}, compareVariant{Name: "b", Model: "m2"},
		compareVariant{Name: "c", Model: "m3"})
	opts.Repeat = 2
	rec, _ := mustCompare(t, opts, deps)
	for _, name := range []string{"a", "b", "c"} {
		if got := len(variantRecord(t, rec, name).Runs); got != 2 {
			t.Fatalf("variant %s has %d runs; want 2 (repeat 2)", name, got)
		}
	}
}

// A record's base commit reaches git (cat-file, worktree add) only as a full
// 40-hex sha, so a ref cannot become a git option (security-lead-rysh-code
// 16125 F0 point).
func TestCompare_BaseRefCannotBeAGitOption(t *testing.T) {
	repo, base := compareRepo(t)
	for _, ref := range []string{"--output=/dev/null", "-h", "--", "-" + base[1:], "HEAD", base[:39], strings.ToUpper(base), base + " "} {
		err := checkCompareBase(repo, ref)
		if err == nil || !strings.Contains(err.Error(), "not a full commit sha") {
			t.Errorf("checkCompareBase(%q) = %v; want the full-sha refusal before git runs", ref, err)
		}
	}
	if err := checkCompareBase(repo, base); err != nil {
		t.Fatalf("checkCompareBase(base) = %v", err)
	}
}
