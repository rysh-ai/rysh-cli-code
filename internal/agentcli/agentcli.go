// SPDX-License-Identifier: Apache-2.0

// Package agentcli is the one table of the agent CLIs rysh runs as panes
// (SC-E1): Claude Code, Codex, OpenCode and Cursor's agent, and (T3-1) Grok
// Build, Kiro and Antigravity, and (T3-1b) Pi, Muse Code and fx, with a start
// check (installed) and an auth check each. Any other agent that speaks ACP
// runs under ##acp (internal/acp).
//
// The checks use each CLI's own documented status command, or a credential
// NAME in the environment. They never read a login file, and no output and no
// value ever reaches a Result: a status line can carry the account's e-mail.
// Wording a check does not recognise is Unknown, never Ready.
package agentcli

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
)

// Status is what a check found.
type Status string

const (
	Ready        Status = "ready"
	NotInstalled Status = "not installed"
	NotLoggedIn  Status = "not logged in"
	Unknown      Status = "unknown"
)

// Agent is one agent CLI rysh runs.
type Agent struct {
	Kind   string // the agentenv kind and the ##<kind> name
	Name   string
	Binary string // looked up on PATH
	Proxy  string // how the rysh governance proxy covers it
}

// Agents is every agent CLI rysh runs as a pane, in display order.
func Agents() []Agent {
	return []Agent{
		{"claude", "Claude Code", "claude", "governed: ANTHROPIC_BASE_URL is enough"},
		{"codex", "Codex", "codex", "governed with the codex adapter (pinned provider, own CODEX_HOME)"},
		// OPENCODE-ADAPTER: its own config home (proxy/compat_opencode.go).
		{"opencode", "OpenCode", "opencode", "governed with the opencode adapter ([proxy] adapters = [\"opencode\"]: its own config home pins the anthropic provider at the proxy and allows no other provider); without it a project opencode.json can move the endpoint, and strict refuses ##opencode"},
		// GROK-BUILD: grok.com/product/build "Cursor is now Grok Build", whose
		// CLI is grok (docs.grok.com/build/overview); cursor.com/install still
		// ships Cursor's own CLI as agent / cursor-agent.
		{"cursor", "Cursor agent", "cursor-agent", "the rysh proxy cannot govern it: Cursor's agent sends model calls to Cursor (strict mode stops it). Cursor is now Grok Build: its CLI is grok, run with ##grok"},
		// T3-1. docs.x.ai/build/cli/reference: binary grok; signed in with
		// grok login its calls go to xAI's own service. T3-1 (a): the grok
		// adapter governs API-key auth (proxy/compat.go grokAdaptEnv).
		{"grok", "Grok Build", "grok", "governed with the grok adapter ([proxy] adapters = [\"grok\"]: own empty GROK_HOME, so no login, and GROK_XAI_API_BASE_URL at the proxy; it needs XAI_API_KEY); a grok login in that pane escapes it and rysh warns (strict mode stops it); without the adapter strict mode refuses ##grok"},
		// kiro.dev/docs/reference/cli-commands: kiro-cli is the CLI; a bare
		// "kiro" launches Kiro IDE by default, so it is never looked up.
		{"kiro", "Kiro CLI", "kiro-cli", "the rysh proxy cannot govern its model calls: kiro-cli sends them to Kiro's own service and documents no endpoint setting (strict mode refuses ##kiro); ##kiro --sandbox <profile> (macOS) runs its shell commands past the rysh policy through Kiro's own hook (KIRO-GOV)"},
		// antigravity.google/docs/getting-started: agy, the Antigravity CLI.
		{"antigravity", "Antigravity CLI", "agy", "watched: agy is governed only when its own ~/.gemini/antigravity-cli/settings.json sets \"modelProvider\": \"gemini\" and GEMINI_API_KEY is set (rysh sets GOOGLE_GEMINI_BASE_URL in the pane); signed in with Google its calls go to Google, and rysh warns (strict mode stops it). ##antigravity gets no GEMINI_API_KEY, so it is not governed (strict mode refuses ##antigravity)"},
		// T3-1b (c). pi-mono packages/coding-agent: binary pi; its endpoints
		// are per provider in models.json, with no environment setting.
		// ADAPTERS-REST: PI_CODING_AGENT_DIR moves that file (proxy/compat.go piAdaptEnv).
		{"pi", "Pi", "pi", "governed with the pi adapter ([proxy] adapters = [\"pi\"]: its own PI_CODING_AGENT_DIR, whose models.json points the anthropic, openai, google and xai providers at the proxy, with no saved login); a /login in that pane escapes it, and so does a provider the proxy does not route, and rysh warns (strict mode stops it); without the adapter strict mode refuses ##pi"},
		// dev.meta.ai/docs/muse-code: binary muse; no endpoint setting documented.
		{"muse", "Muse Code", "muse", "the rysh proxy cannot govern it: muse sends model calls to Meta and documents no endpoint setting (strict mode refuses ##muse)"},
		// fx.sh (vercel-labs/fx): binary fx; base_url only in settings.json.
		// ADAPTERS-REST: FX_HOME moves that file and FX_PROVIDER picks a
		// connection (proxy/compat.go fxAdaptEnv).
		{"fx", "fx", "fx", "governed with the fx adapter ([proxy] adapters = [\"fx\"]: its own FX_HOME with one connection at the proxy, chosen with FX_PROVIDER, and the Keychain off); an fx login in that pane escapes it, and so does fx --provider <other>, and rysh warns (strict mode stops it); without the adapter strict mode refuses ##fx"},
	}
}

// Result is one check, without any of the CLI's output.
type Result struct {
	Kind   string
	Status Status
	Path   string // where the binary was found
	Detail string // fixed wording, names only
}

// Deps are the outside world; DefaultDeps in production, fakes in tests.
type Deps struct {
	LookPath func(string) (string, error)
	// Run runs kind's status command; kind picks the environment scrub.
	Run    func(ctx context.Context, kind, path string, args ...string) ([]byte, error)
	Getenv func(string) string
}

// DefaultDeps runs the real binaries, each bounded by checkTimeout.
func DefaultDeps() Deps {
	return Deps{
		LookPath: exec.LookPath,
		Run: func(ctx context.Context, kind, path string, args ...string) ([]byte, error) {
			ctx, cancel := context.WithTimeout(ctx, checkTimeout)
			defer cancel()
			cmd := exec.CommandContext(ctx, path, args...)
			// security-lead ledger 1089 AC-1: the check runs whatever binary of
			// that name is first on PATH, so it gets the agent's own pane scrub,
			// never the full rysh environment.
			cmd.Env = agentenv.Filter(os.Environ(), agentenv.Kind(kind))
			return cmd.CombinedOutput()
		},
		Getenv: os.Getenv,
	}
}

const checkTimeout = 5 * time.Second

// openCodeKeys are provider key names opencode reads (opencode.ai/docs/providers).
var openCodeKeys = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY"}

// Check finds kind's binary and asks whether it is logged in.
func Check(ctx context.Context, kind string, d Deps) Result {
	var a *Agent
	for _, x := range Agents() {
		if x.Kind == kind {
			a = &x
			break
		}
	}
	if a == nil {
		return Result{Kind: kind, Status: Unknown, Detail: "unknown agent " + kind}
	}
	r := Result{Kind: kind}
	// Only the binary's own name: a generic "agent" on PATH is never taken
	// for Cursor's (its installer also links cursor-agent).
	path, err := d.LookPath(a.Binary)
	if err != nil {
		r.Status, r.Detail = NotInstalled, a.Binary+" is not on PATH"
		return r
	}
	r.Path = path
	switch kind {
	case "claude":
		out, err := d.Run(ctx, kind, path, "auth", "status")
		var st struct {
			LoggedIn *bool `json:"loggedIn"`
		}
		switch {
		case json.Unmarshal(out, &st) != nil || st.LoggedIn == nil:
			r.Status, r.Detail = Unknown, "claude auth status gave an answer rysh does not read"
		case *st.LoggedIn && err == nil:
			r.Status, r.Detail = Ready, "claude auth status: logged in"
		default:
			r.Status, r.Detail = NotLoggedIn, "run claude, then /login"
		}
	case "codex":
		out, err := d.Run(ctx, kind, path, "login", "status")
		r.Status, r.Detail = loginWords(out, err, "codex login status", "run codex login")
	case "cursor":
		if d.Getenv("CURSOR_API_KEY") != "" {
			r.Status, r.Detail = Ready, "CURSOR_API_KEY is set (by name)"
			return r
		}
		out, err := d.Run(ctx, kind, path, "status")
		r.Status, r.Detail = loginWords(out, err, "cursor-agent status", "run cursor-agent login, or set CURSOR_API_KEY")
	case "opencode":
		// opencode documents no status command; its /connect store is never read.
		for _, k := range openCodeKeys {
			if d.Getenv(k) != "" {
				r.Status, r.Detail = Ready, "provider key "+k+" is set (by name)"
				return r
			}
		}
		r.Status, r.Detail = Unknown, "no provider key in the environment; a key added with /connect in opencode is not checked"
	case "grok":
		// grok documents no login-status command (docs.x.ai/build/cli/reference);
		// rysh starts no ACP session and no login just to find out.
		if d.Getenv("XAI_API_KEY") != "" {
			r.Status, r.Detail = Ready, "XAI_API_KEY is set (by name)"
			return r
		}
		r.Status, r.Detail = Unknown, "grok documents no login-status command; run grok login (or grok login --device-auth over SSH), or set XAI_API_KEY"
	case "kiro":
		// A stored login wins over the key in kiro-cli, so either is enough
		// (kiro.dev/docs/getting-started/authentication).
		if d.Getenv("KIRO_API_KEY") != "" {
			r.Status, r.Detail = Ready, "KIRO_API_KEY is set (by name)"
			return r
		}
		out, err := d.Run(ctx, kind, path, "whoami")
		r.Status, r.Detail = loginWords(out, err, "kiro-cli whoami", "run kiro-cli login, or set KIRO_API_KEY")
	case "antigravity":
		// agy documents no login-status command, and GEMINI_API_KEY alone has
		// no effect on it (antigravity.google/docs/install), so a key is not
		// read as a login either.
		r.Status, r.Detail = Unknown, "agy documents no login-status command; agy asks you to sign in with Google when it starts (agy acp --login over SSH)"
	case "pi":
		// pi auth check needs --provider (pi-mono docs/cli.md); rysh does not
		// guess which one, and a provider key in the shell is not pi's login
		// (pi keeps no key name). Nothing is run.
		r.Status, r.Detail = Unknown, "pi checks a login per provider; start pi and type /login (or pi auth check --provider <name> yourself)"
	case "muse":
		// No login-status command is documented (dev.meta.ai/docs/muse-code/auth).
		if d.Getenv("META_API_KEY") != "" {
			r.Status, r.Detail = Ready, "META_API_KEY is set (by name)"
			return r
		}
		r.Status, r.Detail = Unknown, "muse documents no login-status command; muse asks you to sign in when it starts (/login), or set META_API_KEY"
	case "fx":
		// fx.sh/docs/getting-started: fx doctor checks credentials and exits 1
		// when a check fails. The fx JSON viewer shares the binary name and
		// fails on "doctor" as well, so a failure is Unknown, not "logged out".
		if d.Getenv("AI_GATEWAY_API_KEY") != "" {
			r.Status, r.Detail = Ready, "AI_GATEWAY_API_KEY is set (by name)"
			return r
		}
		if _, err := d.Run(ctx, kind, path, "doctor"); err != nil {
			r.Status, r.Detail = Unknown, "fx doctor reported a failed check, or this fx is not the fx coding agent (fx.sh); run fx login, or set AI_GATEWAY_API_KEY"
			return r
		}
		r.Status, r.Detail = Ready, "fx doctor: every check passed"
	}
	return r
}

// loginWords reads a status command's own words: "not logged in" (or a failed
// command) is NotLoggedIn, "logged in" is Ready, anything else Unknown.
func loginWords(out []byte, err error, what, fix string) (Status, string) {
	s := strings.ToLower(string(out))
	switch {
	case strings.Contains(s, "not logged in"), strings.Contains(s, "not authenticated"):
		return NotLoggedIn, fix
	case err != nil:
		return NotLoggedIn, what + " failed; " + fix
	case strings.Contains(s, "logged in"):
		return Ready, what + ": logged in"
	}
	return Unknown, what + " gave an answer rysh does not read"
}
