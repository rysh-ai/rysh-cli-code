// SPDX-License-Identifier: Apache-2.0

package main

// `rysh eval compare` (design 127, EVAL-CMP): re-run a recorded task on other
// models or prompts and show cost, time, assertions and a test result side by
// side.
//
// A shared run record is someone else's data, so every field read from it is
// untrusted (security-lead 15409 R1-R6): the base commit must be a full sha
// git finds as a commit, the provider a known name and the model a plain id;
// nothing else in the record reaches config or the environment. Every run,
// the baseline's replay included, goes through the one run seam
// (executeHeadlessRun in production), in its own detached worktree at the
// base commit, which compare removes again even on a panic or an interrupt.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/eval"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/provider"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/usage"
)

// errCompareNotBuilt was the RED stub's refusal; nothing returns it now. The
// tests keep checking for it, so a refusal is always compare's own.
var errCompareNotBuilt = errors.New("eval compare: not built yet (design 127 RED)")

const (
	compareMaxRepeat     = 5
	compareStatusCapped  = "NOT RUN (cap)"
	compareBaselineName  = "baseline"
	compareSchemaVersion = 1
)

var (
	compareNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,32}$`)
	compareModelRe = regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,128}$`) // R2
	compareShaRe   = regexp.MustCompile(`^[0-9a-f]{40}$`)            // R1
)

// compareVariant is one --variant <name>=<spec>. An empty key keeps the
// baseline's value.
type compareVariant struct {
	Name       string
	Provider   string
	Model      string
	PromptFile string
}

// compareOptions are the parsed `rysh eval compare` flags.
type compareOptions struct {
	Recorded      string // a run record folder (--share) or an eval case folder
	Variants      []compareVariant
	Repeat        int
	MaxCostUSD    float64
	MaxCostSet    bool
	AllowUnpriced bool // R5
	Test          string
	Expect        string
	PromptFile    string
	JSONOut       string
	Keep          bool
	Timeout       time.Duration
}

const compareUsage = `usage: rysh eval compare <recorded> --variant <name>=<spec> [--variant …] --max-cost <usd>
       [--repeat N] [--test "<cmd>"] [--expect <expect.yaml>] [--prompt-file <file>]
       [--json <out.json>] [--keep] [--timeout <dur>] [--allow-unpriced]
  <spec> is a comma list of provider:<name>, model:<id>, prompt:<file>`

func parseCompareArgs(args []string) (compareOptions, error) {
	opts := compareOptions{Repeat: 1, Timeout: runDefaultTimeout}
	usageErr := func(format string, a ...any) (compareOptions, error) {
		return compareOptions{}, fmt.Errorf("eval compare: "+format+"\n%s", append(a, progname.Rewrite(compareUsage))...)
	}
	names := map[string]bool{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		value := func() (string, bool) {
			if i+1 >= len(args) {
				return "", false
			}
			i++
			return args[i], true
		}
		switch a {
		case "--variant":
			v, ok := value()
			if !ok {
				return usageErr("--variant needs <name>=<spec>")
			}
			cv, err := parseCompareVariant(v)
			if err != nil {
				return usageErr("%v", err)
			}
			if names[cv.Name] {
				return usageErr("variant %q is named twice", cv.Name)
			}
			names[cv.Name] = true
			opts.Variants = append(opts.Variants, cv)
		case "--repeat":
			v, ok := value()
			n, err := strconv.Atoi(v)
			if !ok || err != nil || n < 1 || n > compareMaxRepeat {
				return usageErr("--repeat must be 1..%d", compareMaxRepeat)
			}
			opts.Repeat = n
		case "--max-cost":
			v, ok := value()
			f, err := strconv.ParseFloat(v, 64)
			if !ok || err != nil || !(f > 0) || math.IsInf(f, 0) {
				return usageErr("--max-cost must be a positive amount in USD")
			}
			opts.MaxCostUSD, opts.MaxCostSet = f, true
		case "--test", "--expect", "--prompt-file", "--json", "--timeout":
			v, ok := value()
			if !ok || v == "" {
				return usageErr("%s needs a value", a)
			}
			switch a {
			case "--test":
				opts.Test = v
			case "--expect":
				opts.Expect = v
			case "--prompt-file":
				opts.PromptFile = v
			case "--json":
				opts.JSONOut = v
			case "--timeout":
				d, err := time.ParseDuration(v)
				if err != nil || d <= 0 {
					return usageErr("invalid --timeout %q (want a positive Go duration, e.g. 90s, 10m)", v)
				}
				opts.Timeout = d
			}
		case "--keep":
			opts.Keep = true
		case "--allow-unpriced":
			opts.AllowUnpriced = true
		case "--hosted":
			return usageErr("--hosted is not supported: compare runs locally (hosted runs come with EVAL-SUITE)")
		default:
			if strings.HasPrefix(a, "-") {
				return usageErr("unknown flag %s", a)
			}
			if opts.Recorded != "" {
				return usageErr("one recorded folder only (got %q and %q)", opts.Recorded, a)
			}
			opts.Recorded = a
		}
	}
	switch {
	case opts.Recorded == "":
		return usageErr("name the recorded run folder or eval case folder")
	case len(opts.Variants) == 0:
		return usageErr("give at least one --variant")
	case !opts.MaxCostSet:
		// Every variant runs live, and compare multiplies spend by variants x repeat.
		return usageErr("--max-cost is required: every variant runs live")
	}
	return opts, nil
}

// parseCompareVariant reads <name>=<spec>.
func parseCompareVariant(s string) (compareVariant, error) {
	name, spec, ok := strings.Cut(s, "=")
	if !ok || name == "" {
		return compareVariant{}, fmt.Errorf("--variant %q: want <name>=<spec>", s)
	}
	if !compareNameRe.MatchString(name) {
		return compareVariant{}, fmt.Errorf("--variant name %q: use letters, digits, '.', '_' or '-' (up to 32)", name)
	}
	if name == compareBaselineName {
		return compareVariant{}, fmt.Errorf("--variant name %q is taken by the recorded run", name)
	}
	v := compareVariant{Name: name}
	seen := map[string]bool{}
	for _, part := range strings.Split(spec, ",") {
		key, val, ok := strings.Cut(part, ":")
		if !ok || val == "" {
			return compareVariant{}, fmt.Errorf("--variant %s: %q is not <key>:<value>", name, part)
		}
		if seen[key] {
			return compareVariant{}, fmt.Errorf("--variant %s: %s given twice", name, key)
		}
		seen[key] = true
		switch key {
		case "provider":
			if !provider.IsKnownProviderName(val) {
				return compareVariant{}, fmt.Errorf("--variant %s: unknown provider %q (known: %s)",
					name, val, strings.Join(provider.KnownProviderNames(), ", "))
			}
			v.Provider = val
		case "model":
			if !compareModelRe.MatchString(val) {
				return compareVariant{}, fmt.Errorf("--variant %s: model %q is not a plain model id", name, val)
			}
			v.Model = val
		case "prompt":
			v.PromptFile = val
		default:
			return compareVariant{}, fmt.Errorf("--variant %s: unknown key %q (use provider, model, prompt)", name, key)
		}
	}
	return v, nil
}

// compareRunRequest is one run handed to the engine. ReplayDir is set only for
// the baseline's zero-cost replay.
type compareRunRequest struct {
	Variant        string
	Prompt         string
	WorkDir        string
	ReplayDir      string
	BudgetMicroUSD int64
	Timeout        time.Duration
}

// compareRunResult is what one run produced.
type compareRunResult struct {
	Outcome      runOutcome
	Result       eval.Result
	DurationMs   int64
	InTokens     int64
	OutTokens    int64
	CostMicroUSD int64
	CostKnown    bool
	ToolCalls    int
}

// compareRunFunc is the engine seam: production wires executeHeadlessRun (the
// same gates for live and replay runs, R6); tests substitute a fake.
type compareRunFunc func(req compareRunRequest) (compareRunResult, error)

type compareDeps struct {
	Run      compareRunFunc
	RepoDir  string // the user's repository; worktrees are made from it
	TempBase string // MkdirTemp parent for the per-run worktrees (R4)
	// EndpointFor is the model endpoint a variant's run would use, for the
	// local-only and loopback checks.
	EndpointFor func(v compareVariant) string
	// PriceKnown reports whether the usage ledger has a price for the model (R5).
	PriceKnown func(provider, model string) bool
	// Interrupt is closed on SIGINT/SIGTERM by the production wiring (R4).
	Interrupt <-chan struct{}
	Stdout    io.Writer
}

type compareTestResult struct {
	Cmd        string `json:"cmd"`
	Verdict    string `json:"verdict"` // pass | fail | error
	RC         int    `json:"rc"`
	DurationMs int64  `json:"duration_ms"`
}

type compareRun struct {
	Status        string             `json:"status"` // the run's outcome, or "NOT RUN (cap)"
	ExitCode      int                `json:"exit_code"`
	DurationMs    int64              `json:"duration_ms"`
	InTokens      int64              `json:"in_tokens"`
	OutTokens     int64              `json:"out_tokens"`
	CostMicroUSD  int64              `json:"cost_micro_usd"`
	CostKnown     bool               `json:"cost_known"`
	ToolCalls     int                `json:"tool_calls"`
	FilesChanged  []string           `json:"files_changed"`
	AssertsPassed int                `json:"asserts_passed"`
	AssertsTotal  int                `json:"asserts_total"`
	Asserts       []string           `json:"asserts_failed,omitempty"`
	Test          *compareTestResult `json:"test,omitempty"`
	DiffPath      string             `json:"diff_path,omitempty"`
	WorkDir       string             `json:"-"`
}

type compareVariantRecord struct {
	Name         string       `json:"name"`
	Provider     string       `json:"provider"`
	Model        string       `json:"model"`
	PromptSHA256 string       `json:"prompt_sha256"`
	Recorded     bool         `json:"recorded"` // the baseline's recorded numbers, not a run
	Unpriced     bool         `json:"unpriced,omitempty"`
	Runs         []compareRun `json:"runs"`
}

// compareRecord is compare.json (schema_version 1).
type compareRecord struct {
	SchemaVersion int    `json:"schema_version"`
	Recorded      string `json:"recorded"`
	BaseCommit    string `json:"base_commit"`
	BaselineDrift string `json:"baseline_drift,omitempty"`
	// Replay is the baseline's zero-cost replay run (drift + re-grade), kept
	// apart from the recorded numbers.
	Replay   *compareRun            `json:"replay,omitempty"`
	Variants []compareVariantRecord `json:"variants"`
	Limits   []string               `json:"limits"`
}

var compareLimits = []string{
	"cost is the usage ledger's estimate, not a bill",
	"a provider or model without a price shows cost_known false; the cap cannot hold for an unpriced run",
	"live runs vary; one task is not a benchmark, and compare ranks nothing",
	"the baseline is the recorded numbers plus one replay; it is never re-run live",
	"the --test command is the user's own, run in each run's worktree",
	"runs are local only; there are no hosted runs",
}

// compareBaseline is what compare reads from the recorded folder.
type compareBaseline struct {
	Prompt     string
	Provider   string
	Model      string
	BaseCommit string
	ReplayDir  string
	Expect     *eval.Expect
	Run        *compareRun // the recorded numbers; nil for an eval case
}

// recordedAudit is the part of record.json compare reads; any other field
// (a URL, a header, an env) is never read (R2).
type recordedAudit struct {
	Repo struct {
		BaseCommit *string `json:"base_commit"`
	} `json:"repo"`
	Audit *struct {
		Provider   string      `json:"provider"`
		Model      string      `json:"model"`
		Prompt     string      `json:"prompt"`
		DurationMs int64       `json:"duration_ms"`
		Status     string      `json:"status"`
		ExitCode   int         `json:"exit_code"`
		ToolCalls  []any       `json:"tool_calls"`
		Usage      auditUsage  `json:"usage"`
		Result     eval.Result `json:"result"`
	} `json:"audit"`
}

// loadCompareBaseline reads a run record folder (record.json) or an eval case
// folder (task.md + expect.yaml + recorded/).
func loadCompareBaseline(dir, repo string) (compareBaseline, error) {
	if _, err := os.Stat(filepath.Join(dir, "record.json")); err == nil {
		return loadCompareRecord(dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "task.md")); err == nil {
		c, err := eval.LoadCase(dir)
		if err != nil {
			return compareBaseline{}, fmt.Errorf("eval compare: %s: %w", dir, err)
		}
		rec := filepath.Join(dir, recordedDirName)
		if _, err := os.Stat(filepath.Join(rec, provider.TranscriptFileName)); err != nil {
			return compareBaseline{}, fmt.Errorf("eval compare: %s has no %s/%s to replay", dir, recordedDirName, provider.TranscriptFileName)
		}
		// A case names no commit: it runs at the repository's HEAD.
		head, err := safegit.Command(context.Background(), "-C", repo, "rev-parse", "--verify", "HEAD^{commit}").Output()
		if err != nil {
			return compareBaseline{}, fmt.Errorf("eval compare: %s: no HEAD commit to run the case at", repo)
		}
		cfg := config.LoadFrom("")
		e := c.Expect
		return compareBaseline{Prompt: c.Prompt, Provider: cfg.ProviderName, Model: cfg.DefaultModel,
			BaseCommit: strings.TrimSpace(string(head)), ReplayDir: rec, Expect: &e}, nil
	}
	return compareBaseline{}, fmt.Errorf("eval compare: %s is neither a run record (record.json) nor an eval case (task.md)", dir)
}

func loadCompareRecord(dir string) (compareBaseline, error) {
	data, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		return compareBaseline{}, fmt.Errorf("eval compare: read record.json: %w", err)
	}
	var r recordedAudit
	if err := json.Unmarshal(data, &r); err != nil {
		return compareBaseline{}, fmt.Errorf("eval compare: parse record.json: %w", err)
	}
	if r.Audit == nil {
		return compareBaseline{}, errors.New("eval compare: record.json has no audit")
	}
	if r.Repo.BaseCommit == nil {
		return compareBaseline{}, errors.New("eval compare: the record names no base commit (it was not run in a git repository)")
	}
	if _, err := os.Stat(filepath.Join(dir, provider.TranscriptFileName)); err != nil {
		return compareBaseline{}, fmt.Errorf("eval compare: %s has no %s to replay", dir, provider.TranscriptFileName)
	}
	a := r.Audit
	if !provider.IsKnownProviderName(a.Provider) { // R2
		return compareBaseline{}, fmt.Errorf("eval compare: the record's provider is not a known provider name (known: %s)",
			strings.Join(provider.KnownProviderNames(), ", "))
	}
	if a.Model != "" && !compareModelRe.MatchString(a.Model) {
		return compareBaseline{}, errors.New("eval compare: the record's model is not a plain model id")
	}
	res := r.Audit.Result
	run := &compareRun{Status: a.Status, ExitCode: a.ExitCode, DurationMs: a.DurationMs,
		InTokens: a.Usage.InTokens, OutTokens: a.Usage.OutTokens, CostMicroUSD: a.Usage.CostMicroUSD,
		ToolCalls: len(a.ToolCalls), FilesChanged: nonNil(res.FilesChanged)}
	return compareBaseline{Prompt: a.Prompt, Provider: a.Provider, Model: a.Model,
		BaseCommit: *r.Repo.BaseCommit, ReplayDir: dir, Run: run}, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// checkCompareBase is R1: a full lower-case 40-hex sha that git finds as a
// commit. The sha is checked by shape first, so it can never reach git as an
// option or a revision expression.
func checkCompareBase(repo, sha string) error {
	if !compareShaRe.MatchString(sha) {
		return errors.New("eval compare: the record's base commit is not a full commit sha")
	}
	if err := safegit.Command(context.Background(), "-C", repo, "cat-file", "-e", sha+"^{commit}").Run(); err != nil {
		return fmt.Errorf("eval compare: base commit %s is not a commit in %s (fetch it first)", sha, repo)
	}
	return nil
}

// isLoopbackEndpoint reports whether raw's host is loopback (127/8, ::1 or
// localhost): a local model whose spend is no one's bill (R5).
func isLoopbackEndpoint(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	h := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// comparePlanned is one variant with its resolved provider, model and prompt.
type comparePlanned struct {
	v               compareVariant
	provider, model string
	prompt          string
	unpriced        bool
	budgetMicro     int64
	lastCostMicro   int64
	idx             int // this variant's place in compareRecord.Variants
}

func promptSHA(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// runCompare runs every planned run and returns the record and the exit code
// (0 all planned runs ran, 4 the cap stopped runs, 1 error).
func runCompare(opts compareOptions, deps compareDeps) (rec compareRecord, code int, err error) {
	if deps.Run == nil || deps.RepoDir == "" || deps.TempBase == "" {
		return rec, runExitError, errors.New("eval compare: no run engine")
	}
	if opts.Repeat < 1 || opts.Repeat > compareMaxRepeat {
		return rec, runExitError, fmt.Errorf("eval compare: --repeat must be 1..%d", compareMaxRepeat)
	}
	if !opts.MaxCostSet || !(opts.MaxCostUSD > 0) {
		return rec, runExitError, errors.New("eval compare: --max-cost is required: every variant runs live")
	}
	bl, err := loadCompareBaseline(opts.Recorded, deps.RepoDir)
	if err != nil {
		return rec, runExitError, err
	}
	if err := checkCompareBase(deps.RepoDir, bl.BaseCommit); err != nil {
		return rec, runExitError, err
	}
	if opts.Expect != "" {
		data, err := os.ReadFile(opts.Expect)
		if err != nil {
			return rec, runExitError, fmt.Errorf("eval compare: read --expect: %w", err)
		}
		var e eval.Expect
		if err := yaml.Unmarshal(data, &e); err != nil {
			return rec, runExitError, fmt.Errorf("eval compare: parse --expect: %w", err)
		}
		bl.Expect = &e
	}
	basePrompt := bl.Prompt
	if opts.PromptFile != "" {
		b, err := os.ReadFile(opts.PromptFile)
		if err != nil {
			return rec, runExitError, fmt.Errorf("eval compare: read --prompt-file: %w", err)
		}
		basePrompt = string(b)
	}
	redacted := strings.Contains(basePrompt, "[REDACTED")
	if strings.TrimSpace(basePrompt) == "" {
		return rec, runExitError, errors.New("eval compare: the recorded prompt is empty; give --prompt-file")
	}

	// Plan every variant and refuse before anything runs or spends.
	capMicro := int64(opts.MaxCostUSD*1e6 + 0.5)
	share := capMicro / int64(len(opts.Variants)*opts.Repeat)
	if share < 1 {
		share = 1
	}
	var plan []*comparePlanned
	for _, v := range opts.Variants {
		p := &comparePlanned{v: v, provider: bl.Provider, model: bl.Model, prompt: basePrompt, budgetMicro: share}
		if v.Provider != "" {
			p.provider = v.Provider
		}
		if v.Model != "" {
			p.model = v.Model
		}
		if v.PromptFile != "" {
			b, err := os.ReadFile(v.PromptFile)
			if err != nil {
				return rec, runExitError, fmt.Errorf("eval compare: variant %s: read prompt: %w", v.Name, err)
			}
			p.prompt = string(b)
		} else if redacted {
			return rec, runExitError, fmt.Errorf("eval compare: the recorded prompt is redacted, so it cannot be re-run faithfully; "+
				"give variant %s a prompt:<file> or set --prompt-file", v.Name)
		}
		if !provider.IsKnownProviderName(p.provider) {
			return rec, runExitError, fmt.Errorf("eval compare: variant %s: unknown provider", v.Name)
		}
		if p.model != "" && !compareModelRe.MatchString(p.model) {
			return rec, runExitError, fmt.Errorf("eval compare: variant %s: model is not a plain model id", v.Name)
		}
		resolved := compareVariant{Name: v.Name, Provider: p.provider, Model: p.model, PromptFile: v.PromptFile}
		endpoint := ""
		if deps.EndpointFor != nil {
			endpoint = deps.EndpointFor(resolved)
		}
		if err := localonly.CheckURL("eval compare variant "+v.Name, endpoint); err != nil {
			return rec, runExitError, err
		}
		priced := deps.PriceKnown != nil && deps.PriceKnown(p.provider, p.model)
		if !priced {
			if !isLoopbackEndpoint(endpoint) && !opts.AllowUnpriced {
				return rec, runExitError, fmt.Errorf("eval compare: variant %s: model %q has no price and its endpoint is not loopback, "+
					"so --max-cost cannot hold for it; pass --allow-unpriced to run it anyway", v.Name, p.model)
			}
			p.unpriced = true
		}
		if bl.Run != nil {
			p.lastCostMicro = bl.Run.CostMicroUSD
		}
		plan = append(plan, p)
	}

	rec = compareRecord{SchemaVersion: compareSchemaVersion, Recorded: opts.Recorded, BaseCommit: bl.BaseCommit,
		Limits: append([]string(nil), compareLimits...)}
	baseRec := compareVariantRecord{Name: compareBaselineName, Provider: bl.Provider, Model: bl.Model,
		PromptSHA256: promptSHA(basePrompt), Recorded: bl.Run != nil, Runs: []compareRun{}}
	if bl.Run != nil {
		r := *bl.Run
		r.CostKnown = deps.PriceKnown != nil && deps.PriceKnown(bl.Provider, bl.Model)
		gradeCompareRun(&r, bl.Expect, eval.Result{FilesChanged: r.FilesChanged})
		baseRec.Runs = append(baseRec.Runs, r)
	}
	rec.Variants = append(rec.Variants, baseRec)
	for _, p := range plan {
		rec.Variants = append(rec.Variants, compareVariantRecord{Name: p.v.Name, Provider: p.provider, Model: p.model,
			PromptSHA256: promptSHA(p.prompt), Unpriced: p.unpriced, Runs: []compareRun{}})
		p.idx = len(rec.Variants) - 1 // an index: a pointer would go stale when the slice grows
	}

	// R4: every worktree compare makes is recorded and removed on return,
	// whatever ends the run loop (an error, a panic, an interrupt), unless
	// --keep. Paths compare did not create are never touched.
	var made []string
	defer func() {
		if !opts.Keep {
			for _, wt := range made {
				removeCompareWorktree(deps.RepoDir, wt)
			}
		}
	}()
	interrupted := func() bool {
		if deps.Interrupt == nil {
			return false
		}
		select {
		case <-deps.Interrupt:
			return true
		default:
			return false
		}
	}
	runOne := func(req compareRunRequest) (compareRun, error) {
		wt, err := addCompareWorktree(deps.RepoDir, deps.TempBase, bl.BaseCommit)
		if err != nil {
			return compareRun{}, err
		}
		made = append(made, wt)
		req.WorkDir, req.Timeout = wt, opts.Timeout
		res, err := deps.Run(req)
		if err != nil {
			return compareRun{}, err
		}
		r := compareRun{Status: res.Outcome.Status, ExitCode: res.Outcome.ExitCode, DurationMs: res.DurationMs,
			InTokens: res.InTokens, OutTokens: res.OutTokens, CostMicroUSD: res.CostMicroUSD, CostKnown: res.CostKnown,
			ToolCalls: res.ToolCalls, FilesChanged: nonNil(res.Result.FilesChanged), WorkDir: wt}
		if opts.Keep {
			r.DiffPath = wt
		}
		gradeCompareRun(&r, bl.Expect, res.Result)
		if opts.Test != "" {
			r.Test = runCompareTest(opts.Test, wt)
		}
		return r, nil
	}

	// The baseline's zero-cost replay: drift check and re-grade (R6: the same
	// seam as the live runs).
	if interrupted() {
		return rec, runExitError, errors.New("eval compare: interrupted")
	}
	replay, err := runOne(compareRunRequest{Variant: compareBaselineName, Prompt: basePrompt, ReplayDir: bl.ReplayDir})
	if err != nil {
		return rec, runExitError, fmt.Errorf("eval compare: baseline replay: %w", err)
	}
	rec.Replay = &replay
	if bl.Run != nil && (replay.ExitCode != bl.Run.ExitCode || replay.Status != bl.Run.Status) {
		rec.BaselineDrift = fmt.Sprintf("recorded %s (exit %d), replay %s (exit %d): the recording did not reproduce on this binary",
			bl.Run.Status, bl.Run.ExitCode, replay.Status, replay.ExitCode)
	}
	if bl.Run == nil {
		// An eval case has no recorded numbers: the replay is its baseline row.
		rec.Variants[0].Runs = append(rec.Variants[0].Runs, replay)
	}

	spent := int64(0)
	code = runExitDone
	capped := false
	for _, p := range plan {
		for i := 0; i < opts.Repeat; i++ {
			if capped {
				rec.Variants[p.idx].Runs = append(rec.Variants[p.idx].Runs, compareRun{Status: compareStatusCapped, FilesChanged: []string{}})
				continue
			}
			if interrupted() {
				return rec, runExitError, errors.New("eval compare: interrupted; the remaining runs did not start")
			}
			if spent+p.lastCostMicro > capMicro {
				capped, code = true, runExitBudget
				rec.Variants[p.idx].Runs = append(rec.Variants[p.idx].Runs, compareRun{Status: compareStatusCapped, FilesChanged: []string{}})
				continue
			}
			restore := setCompareEnv(p.provider, p.model)
			r, err := func() (compareRun, error) {
				defer restore()
				return runOne(compareRunRequest{Variant: p.v.Name, Prompt: p.prompt, BudgetMicroUSD: p.budgetMicro})
			}()
			if err != nil {
				return rec, runExitError, fmt.Errorf("eval compare: variant %s: %w", p.v.Name, err)
			}
			spent += r.CostMicroUSD
			p.lastCostMicro = r.CostMicroUSD
			rec.Variants[p.idx].Runs = append(rec.Variants[p.idx].Runs, r)
		}
	}

	out := deps.Stdout
	if out == nil {
		out = io.Discard
	}
	writeCompareTable(out, rec)
	if opts.JSONOut != "" {
		b, err := json.MarshalIndent(rec, "", "  ")
		if err != nil {
			return rec, runExitError, err
		}
		if err := os.WriteFile(opts.JSONOut, append(b, '\n'), 0o644); err != nil {
			return rec, runExitError, fmt.Errorf("eval compare: write --json: %w", err)
		}
	}
	return rec, code, nil
}

// setCompareEnv sets RYSH_PROVIDER / RYSH_MODEL for one run (the road
// `rysh run --provider` uses) and returns the restore of both, set or unset.
func setCompareEnv(providerName, model string) func() {
	type kept struct {
		v  string
		ok bool
	}
	names := []string{"RYSH_PROVIDER", "RYSH_MODEL"}
	before := map[string]kept{}
	for _, n := range names {
		v, ok := os.LookupEnv(n)
		before[n] = kept{v, ok}
	}
	_ = os.Setenv("RYSH_PROVIDER", providerName)
	if model != "" {
		_ = os.Setenv("RYSH_MODEL", model)
	} else {
		_ = os.Unsetenv("RYSH_MODEL")
	}
	return func() {
		for _, n := range names {
			if k := before[n]; k.ok {
				_ = os.Setenv(n, k.v)
			} else {
				_ = os.Unsetenv(n)
			}
		}
	}
}

// addCompareWorktree makes a detached worktree at sha under TempBase (R4). The
// sha has passed checkCompareBase, and it follows the path, after "--".
func addCompareWorktree(repo, tempBase, sha string) (string, error) {
	dir, err := os.MkdirTemp(tempBase, "rysh-compare-")
	if err != nil {
		return "", fmt.Errorf("worktree dir: %w", err)
	}
	if out, err := safegit.Command(context.Background(), "-C", repo, "worktree", "add", "-q", "--detach", "--", dir, sha).CombinedOutput(); err != nil {
		_ = os.Remove(dir)
		return "", fmt.Errorf("git worktree add: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return dir, nil
}

// removeCompareWorktree removes one worktree compare recorded.
func removeCompareWorktree(repo, dir string) {
	_ = safegit.Command(context.Background(), "-C", repo, "worktree", "remove", "--force", "--", dir).Run()
	_ = os.RemoveAll(dir)
	_ = safegit.Command(context.Background(), "-C", repo, "worktree", "prune").Run()
}

func gradeCompareRun(r *compareRun, e *eval.Expect, res eval.Result) {
	if e == nil {
		return
	}
	as := eval.Evaluate(*e, res)
	r.AssertsTotal = len(as)
	for _, a := range as {
		if a.Pass {
			r.AssertsPassed++
		} else {
			r.Asserts = append(r.Asserts, a.Name)
		}
	}
}

// compareTestEnv is R3: the user's environment minus every name the tool shell
// denies and every provider URL name.
func compareTestEnv() []string {
	url := map[string]bool{}
	for _, n := range sandbox.ProviderURLNames() {
		url[n] = true
	}
	var env []string
	for _, kv := range os.Environ() {
		n, _, _ := strings.Cut(kv, "=")
		if agentenv.Denied(n) || url[n] {
			continue
		}
		env = append(env, kv)
	}
	return env
}

// runCompareTest runs the user's --test in the run's worktree: rc 0 pass, a
// command the shell cannot find or run (126, 127) or one that cannot start
// error, any other rc fail. A failing test is a result, never a compare error.
func runCompareTest(cmdline, dir string) *compareTestResult {
	t := &compareTestResult{Cmd: cmdline}
	start := time.Now()
	cmd := exec.Command("/bin/sh", "-c", cmdline)
	cmd.Dir = dir
	cmd.Env = compareTestEnv()
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	err := cmd.Run()
	t.DurationMs = time.Since(start).Milliseconds()
	var ee *exec.ExitError
	switch {
	case err == nil:
		t.Verdict, t.RC = "pass", 0
	case errors.As(err, &ee):
		t.RC = ee.ExitCode()
		t.Verdict = "fail"
		if t.RC == 126 || t.RC == 127 || t.RC < 0 {
			t.Verdict = "error"
		}
	default:
		t.Verdict, t.RC = "error", -1
	}
	return t
}

// writeCompareTable prints one row per variant, baseline first.
func writeCompareTable(w io.Writer, rec compareRecord) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "variant\tprovider\tmodel\truns\texit\ttime (med)\ttokens in/out\tcost\tasserts\ttest\tprompt sha256")
	for _, v := range rec.Variants {
		model := v.Model
		if model == "" {
			model = "-"
		}
		runs := strconv.Itoa(len(v.Runs))
		if v.Recorded {
			runs = "rec"
		}
		var ran []compareRun
		var exits, asserts, tests []string
		for _, r := range v.Runs {
			if r.Status == compareStatusCapped {
				exits = append(exits, "cap")
				continue
			}
			ran = append(ran, r)
			exits = append(exits, strconv.Itoa(r.ExitCode))
			if r.AssertsTotal > 0 {
				asserts = append(asserts, fmt.Sprintf("%d/%d", r.AssertsPassed, r.AssertsTotal))
			}
			if r.Test != nil {
				tests = append(tests, r.Test.Verdict)
			}
		}
		timeCol, tokCol, costCol := "-", "-", "-"
		if len(ran) > 0 {
			med := func(f func(compareRun) int64) int64 {
				xs := make([]int64, len(ran))
				for i, r := range ran {
					xs[i] = f(r)
				}
				sort.Slice(xs, func(i, j int) bool { return xs[i] < xs[j] })
				return xs[len(xs)/2]
			}
			timeCol = (time.Duration(med(func(r compareRun) int64 { return r.DurationMs })) * time.Millisecond).Round(time.Second).String()
			tokCol = fmt.Sprintf("%s / %s", compactCount(med(func(r compareRun) int64 { return r.InTokens })),
				compactCount(med(func(r compareRun) int64 { return r.OutTokens })))
			c := med(func(r compareRun) int64 { return r.CostMicroUSD })
			costCol = fmt.Sprintf("$%.2f", float64(c)/1e6)
			if !ran[0].CostKnown {
				costCol += " (no price)"
			}
		}
		if v.Unpriced {
			costCol += " unpriced"
		}
		join := func(xs []string) string {
			if len(xs) == 0 {
				return "-"
			}
			return strings.Join(xs, ",")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", v.Name, v.Provider, model, runs, join(exits),
			timeCol, tokCol, costCol, join(asserts), join(tests), shortSHA(v.PromptSHA256))
	}
	_ = tw.Flush()
	if rec.Replay != nil {
		fmt.Fprintf(w, "baseline replay: %s (exit %d), tokens %d / %d\n", rec.Replay.Status, rec.Replay.ExitCode,
			rec.Replay.InTokens, rec.Replay.OutTokens)
	}
	if rec.BaselineDrift != "" {
		fmt.Fprintf(w, "baseline drift: %s\n", rec.BaselineDrift)
	}
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func compactCount(n int64) string {
	switch {
	case n >= 10000:
		return fmt.Sprintf("%dk", (n+500)/1000)
	case n >= 1000:
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return strconv.FormatInt(n, 10)
}

// newCompareDeps is the production wiring (design 127): the run seam is
// executeHeadlessRun for the replay and every live run (R6), and Interrupt is
// closed on SIGINT or SIGTERM (R4). stop releases the signal handler.
func newCompareDeps(cfg config.Config, configPath string, stdout io.Writer) (compareDeps, func()) {
	repo, _ := os.Getwd()
	interrupt := make(chan struct{})
	sigs := make(chan os.Signal, 1)
	done := make(chan struct{})
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigs:
			close(interrupt)
		case <-done:
		}
	}()
	stop := func() {
		signal.Stop(sigs)
		close(done)
	}
	// The config a run would load under the variant's env (the env is set by
	// runCompare around each run, so a reload here sees it).
	variantCfg := func(v compareVariant) config.Config {
		restore := setCompareEnv(v.Provider, v.Model)
		defer restore()
		return config.LoadFrom(configPath)
	}
	priceKnown := func(_, model string) bool {
		_, ok := usage.CostMicroUSD(model, 0, 0, 0, 0)
		return ok
	}
	run := func(req compareRunRequest) (compareRunResult, error) {
		runCfg := config.LoadFrom(configPath)
		prev, err := os.Getwd()
		if err != nil {
			return compareRunResult{}, err
		}
		if err := os.Chdir(req.WorkDir); err != nil {
			return compareRunResult{}, err
		}
		defer func() { _ = os.Chdir(prev) }()
		opts := runOptions{Prompt: req.Prompt, ReplayDir: req.ReplayDir, Timeout: req.Timeout}
		if req.BudgetMicroUSD > 0 {
			opts.Budget = runBudget{MicroUSD: req.BudgetMicroUSD}
		}
		outcome, res, audit, _, err := executeHeadlessRun(runCfg, configPath, opts)
		if err != nil {
			return compareRunResult{}, err
		}
		out := compareRunResult{Outcome: outcome, Result: res}
		if audit != nil {
			out.DurationMs = audit.DurationMs
			out.InTokens, out.OutTokens = audit.Usage.InTokens, audit.Usage.OutTokens
			out.CostMicroUSD = audit.Usage.CostMicroUSD
			out.ToolCalls = len(audit.ToolCalls)
		}
		out.CostKnown = req.ReplayDir != "" || priceKnown("", runCfg.DefaultModel)
		return out, nil
	}
	return compareDeps{
		Run:         run,
		RepoDir:     repo,
		TempBase:    os.TempDir(),
		EndpointFor: func(v compareVariant) string { return provider.Endpoint(variantCfg(v)) },
		PriceKnown:  priceKnown,
		Interrupt:   interrupt,
		Stdout:      stdout,
	}, stop
}

// runEvalCompare is `rysh eval compare` (main.go dispatches to it).
func runEvalCompare(cfg config.Config, configPath string, args []string) (int, error) {
	opts, err := parseCompareArgs(args)
	if err != nil {
		return runExitError, err
	}
	deps, stop := newCompareDeps(cfg, configPath, os.Stdout)
	defer stop()
	_, code, err := runCompare(opts, deps)
	return code, err
}
