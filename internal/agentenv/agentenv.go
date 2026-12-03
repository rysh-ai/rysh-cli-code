// SPDX-License-Identifier: Apache-2.0

// Package agentenv is the ONE definition of which environment variables an
// agent process (claude, codex) may inherit (root-0472; the ORDER-63 design).
//
// WHY AT THE EXEC LINE. A pane shell is an interactive shell, and the user's rc
// file can export credentials into it after the daemon has started it — that is
// how AWS keys reached every agent while neither the daemon nor the pane's own
// exec env carried them (ORDER-62). Scrubbing the daemon cannot fix that; only
// the exec of the agent itself can. So every place rysh starts an agent runs it
// through Filter — typed lines via `rysh exec-clean`, daemon-side exec.Command
// via cmd.Env = Filter(os.Environ(), kind).
//
// THE RULE, in precedence order (tested):
//
//  1. exact KEEP for the agent (its own login names) — kept, whatever matches below;
//  2. DENY — the exact names, then the credential-shaped patterns — dropped;
//  3. everything else passes through, the prefix KEEPs (RYSH_*, GIT_*,
//     *_BASE_URL) included: a prefix KEEP never rescues a DENY match, which is
//     why RYSH_CLI_PAT is dropped (by *_PAT) while RYSH_PANE is kept.
//
// There is deliberately no bare *_KEY pattern: it would take SSH_AUTH_SOCK-style
// and ordinary config names with it. Names only: nothing here reads, logs or
// compares a value, except that a provider switch (CLAUDE_CODE_USE_BEDROCK /
// CLAUDE_CODE_USE_VERTEX) is checked for being non-empty.
package agentenv

import (
	"regexp"
	"sort"
	"strings"
)

// Kind is the agent being started.
type Kind string

const (
	Claude Kind = "claude"
	Codex  Kind = "codex"
	// SC-E1: OpenCode and Cursor's agent.
	OpenCode Kind = "opencode"
	Cursor   Kind = "cursor"
	// T3-1: Grok Build, Kiro CLI, the Antigravity CLI, and rysh's own ACP
	// client running an agent rysh does not otherwise know.
	Grok        Kind = "grok"
	Kiro        Kind = "kiro"
	Antigravity Kind = "antigravity"
	ACP         Kind = "acp"
	// T3-1b (c): Pi, Meta's Muse Code and fx (fx.sh).
	Pi   Kind = "pi"
	Muse Kind = "muse"
	Fx   Kind = "fx"
)

// ParseKind maps a CLI/meta spelling to a Kind; ok is false for anything else.
func ParseKind(s string) (Kind, bool) {
	switch strings.TrimSpace(s) {
	case string(Claude):
		return Claude, true
	case string(Codex):
		return Codex, true
	case string(OpenCode):
		return OpenCode, true
	case string(Cursor):
		return Cursor, true
	case string(Grok):
		return Grok, true
	case string(Kiro):
		return Kiro, true
	case string(Antigravity):
		return Antigravity, true
	case string(ACP):
		return ACP, true
	case string(Pi):
		return Pi, true
	case string(Muse):
		return Muse, true
	case string(Fx):
		return Fx, true
	}
	return "", false
}

// denyExact are dropped by exact name: root-0349 as widened by rr-msg-193, the
// release/publish tokens, the GIT_* names that can carry auth (root-0472 (b)),
// and the markers a parent claude exports — without those, a claude started
// from inside another claude comes up as a nested child of the conversation that
// launched it.
var denyExact = []string{
	// root-0349 widened (rr-msg-193)
	"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_DEFAULT_REGION", "AWS_SESSION_TOKEN", "S3_ENDPOINT_URL",
	"GEMINI_API_KEY", "GIT_USERNAME",
	// x.ai/cli/install.sh: "Auth: GROK_DEPLOYMENT_KEY (takes precedence) or
	// ~/.grok/auth.json". A grok credential ending in _KEY, which no pattern
	// covers; no agent keeps it, grok included (runtime use undocumented).
	"GROK_DEPLOYMENT_KEY",
	"TANGOLIFE_BLOG_AUTOMATION_TOKEN", "TANGOLIFE_INSTAGRAM_PASSWORD", "TANGOLIFE_INSTAGRAM_USERNAME",
	// release / publish credentials (rr-msg-193's token unsets)
	"GH_TOKEN", "GITHUB_TOKEN", "RYSH_CLI_PAT", "NPM_TOKEN", "NODE_AUTH_TOKEN",
	"HOMEBREW_TAP_TOKEN", "GORELEASER_GITHUB_TOKEN", "GPG_KEY_FILE", "GPG_FINGERPRINT",
	// the review daemon's GitHub token (G3-1, security-lead ledger 438): by
	// exact name, so the static env -u path drops it too
	"RYSH_GITHUB_TOKEN",
	// the release names in the session store (root-order-105 R2 section, root-order-104 §3);
	// exact, so the static paths drop them too: R2_ACCESS_KEY_ID matches no pattern at all
	"R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY", "R2_TOKEN", "NFPM_PASSPHRASE",
	// GIT_* that can carry auth (root-0472 (b)); GIT_CONFIG_KEY_*/VALUE_* are prefixes below
	"GIT_ASKPASS", "GIT_CONFIG_COUNT",
	// a parent claude's nesting markers
	"CLAUDECODE", "CLAUDE_CODE_ENTRYPOINT", "CLAUDE_CODE_EXECPATH",
	"CLAUDE_CODE_CHILD_SESSION", "CLAUDE_CODE_SESSION_ID", "CLAUDE_SESSION_ID",
	"CLAUDE_PID", "CLAUDE_EFFORT",
	// T3-1b (c): env switches that loosen an agent's approvals. A parent shell
	// must not turn them on behind the user's back; the user opts in with the
	// agent's own flag in the pane. dev.meta.ai/docs/muse-code/permissions,
	// fx.sh/docs/configure-fx/configuration.
	"MUSE_PERMISSION_PROFILE_FAIL_OPEN", "FX_PERMISSION_MODE",
}

// denyPrefixes / denySuffixes / denyContains are the credential-shaped patterns:
// AWS_*, GIT_CONFIG_KEY_*, GIT_CONFIG_VALUE_*; *_PASSWORD, *_TOKEN, *_API_KEY,
// *_PAT, *_CREDENTIALS, *_PRIVATE_KEY, *_PASSPHRASE, *_KEY_ID; *_SECRET*.
// *_KEY_ID (e20 nit on 1297577): R2_ACCESS_KEY_ID matched no pattern and needed an
// exact entry; the suffix catches the next provider's key-id name with no code change.
// Pattern-aware paths only (Filter, Dropped, Denied): the static env -u lists stay
// exact-name, so a name the static paths must drop still needs a denyExact entry.
var (
	denyPrefixes = []string{"AWS_", "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"}
	denySuffixes = []string{"_PASSWORD", "_TOKEN", "_API_KEY", "_PAT", "_CREDENTIALS", "_PRIVATE_KEY", "_PASSPHRASE", "_KEY_ID"}
	denyContains = []string{"_SECRET"}
)

// keepClaude are the names Claude Code itself reads to authenticate and to
// reach the API (from the claude binary's strings, names only; ORDER-63). Many
// match *_TOKEN/*_API_KEY, so without these exact KEEPs the scrub would log out
// every claude that authenticates through the environment — including the
// proxy's dummy ANTHROPIC_API_KEY (pane_shell.go ProxyDummyKey).
var keepClaude = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
	"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN", "CLAUDE_CODE_SESSION_ACCESS_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR", "CLAUDE_CODE_API_KEY_FILE_DESCRIPTOR",
	"CLAUDE_CODE_WEBSOCKET_AUTH_FILE_DESCRIPTOR", "CLAUDE_CODE_CLIENT_KEY",
	"ANTHROPIC_IDENTITY_TOKEN_FILE", "ANTHROPIC_FOUNDRY_API_KEY", "ANTHROPIC_AWS_API_KEY",
}

// keepClaudeBedrock / keepClaudeVertex are kept for claude only while the
// matching provider switch is set: those users authenticate claude WITH them.
var (
	keepClaudeBedrock = []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_REGION",
		"AWS_DEFAULT_REGION", "AWS_PROFILE", "AWS_BEARER_TOKEN_BEDROCK", "AWS_SHARED_CREDENTIALS_FILE",
	}
	keepClaudeVertex = []string{"GOOGLE_APPLICATION_CREDENTIALS"}
)

// keepCodex are the names rysh's own codex adapter wires (proxy/compat.go:
// env_key OPENAI_API_KEY, OPENAI_BASE_URL, CODEX_HOME). NOT yet verified against
// a codex binary (none on the build host), which is why the codex launch sites
// still use the static StaticPrefix — see the package report (ORDER-64).
var keepCodex = []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_HOME"}

// keepCursor is the key Cursor's agent reads (cursor.com/docs/cli: "can also
// use CURSOR_API_KEY env var"); a browser login needs no env name at all.
var keepCursor = []string{"CURSOR_API_KEY"}

// keepOpenCode are the provider keys opencode reads by env name
// (opencode.ai/docs/providers). Names only; a /connect login lives in
// opencode's own store, which rysh never reads.
var keepOpenCode = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY"}

// keepGrok is the key grok reads for API-key auth (docs.x.ai/build/settings/
// reference: XAI_API_KEY "when not using browser/session login"); a grok login
// needs no env name. GROK_HOME matches no DENY pattern and passes anyway.
var keepGrok = []string{"XAI_API_KEY"}

// keepKiro is kiro-cli's headless key (kiro.dev/docs/getting-started/
// authentication: KIRO_API_KEY); a browser login needs no env name.
var keepKiro = []string{"KIRO_API_KEY"}

// Antigravity keeps nothing: its one key name, GEMINI_API_KEY, is an exact
// DENY (root-0349), and a pane that runs agy on a key gets it by ##pane
// secret-env. ACP keeps nothing either: rysh does not know what the agent is.

// T3-1b (c). Pi keeps nothing: it reads some 35 providers' key names
// (pi-mono coding-agent docs/providers.md) and signs in with /login, so
// keeping them would hand every provider key in the shell to it; a pane that
// runs pi on a key gets it by ##pane secret-env. PI_CODING_AGENT_DIR matches
// no DENY pattern and passes.

// keepMuse is Muse Code's key (dev.meta.ai/docs/muse-code/auth: META_API_KEY,
// then a stored key, then the browser login).
var keepMuse = []string{"META_API_KEY"}

// keepFx is fx's AI Gateway key (fx.sh/docs/configure-fx/configuration).
// VERCEL_OIDC_TOKEN, which fx also reads, is a wider Vercel credential and
// passes only by ##pane secret-env. FX_HOME passes anyway.
var keepFx = []string{"AI_GATEWAY_API_KEY"}

// keepFor returns the exact KEEP set for kind, given the environment (only the
// provider switches are looked at, for being non-empty).
func keepFor(kind Kind, env []string) map[string]bool {
	keep := map[string]bool{}
	add := func(names []string) {
		for _, n := range names {
			keep[n] = true
		}
	}
	switch kind {
	case Claude:
		add(keepClaude)
		if switchOn(env, "CLAUDE_CODE_USE_BEDROCK") {
			add(keepClaudeBedrock)
		}
		if switchOn(env, "CLAUDE_CODE_USE_VERTEX") {
			add(keepClaudeVertex)
		}
	case Codex:
		add(keepCodex)
	case OpenCode:
		add(keepOpenCode)
	case Cursor:
		add(keepCursor)
	case Grok:
		add(keepGrok)
	case Kiro:
		add(keepKiro)
	case Muse:
		add(keepMuse)
	case Fx:
		add(keepFx)
	}
	return keep
}

func switchOn(env []string, name string) bool {
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if k == name {
			return strings.TrimSpace(v) != ""
		}
	}
	return false
}

// Denied reports whether name is dropped by DENY (exact or pattern), before any
// KEEP is applied.
func Denied(name string) bool {
	for _, n := range denyExact {
		if name == n {
			return true
		}
	}
	for _, p := range denyPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	for _, s := range denySuffixes {
		if strings.HasSuffix(name, s) {
			return true
		}
	}
	for _, c := range denyContains {
		if strings.Contains(name, c) {
			return true
		}
	}
	return false
}

// Filter returns env without the variables kind must not inherit. env is the
// KEY=VALUE form of os.Environ; order is preserved.
func Filter(env []string, kind Kind) []string {
	return currentManaged().apply(filter(env, kind))
}

func filter(env []string, kind Kind) []string {
	keep := keepFor(kind, env)
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if keep[name] || !Denied(name) {
			out = append(out, kv)
		}
	}
	return out
}

// Dropped returns the sorted NAMES Filter would remove (for --explain and tests;
// never values).
func Dropped(env []string, kind Kind) []string {
	keep := keepFor(kind, env)
	m := currentManaged()
	var names []string
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if (!keep[name] && Denied(name)) || m.denied(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// StaticNames are the exact DENY names, the only part of the rule a static
// `env -u` list can express. It is the source of StaticPrefix and of nothing
// else, so the fallback can never drift from the definition (root-0472 (d)).
func StaticNames() []string {
	out := make([]string, len(denyExact))
	copy(out, denyExact)
	return out
}

// StaticPrefix is `env -u NAME …` over StaticNames: the fallback for a pane
// whose host has no rysh binary with exec-clean (and, until codex is verified,
// the codex launch prefix). Names only — no value can appear in it.
func StaticPrefix() string {
	var b strings.Builder
	b.WriteString("env")
	for _, n := range denyExact {
		b.WriteString(" -u ")
		b.WriteString(n)
	}
	// SC-E8: the workspace policy's managed.env.deny names (names only; the
	// managed values are not set on this fallback path).
	for _, n := range currentManaged().Deny {
		if envNameOK.MatchString(n) {
			b.WriteString(" -u ")
			b.WriteString(n)
		}
	}
	return b.String()
}

// FilterStatic drops the exact DENY names only — what StaticPrefix does in a
// typed line, for a daemon-side exec of an agent whose patterns are not yet
// verified (codex, ORDER-64).
func FilterStatic(env []string) []string {
	deny := map[string]bool{}
	for _, n := range denyExact {
		deny[n] = true
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !deny[name] {
			out = append(out, kv)
		}
	}
	return currentManaged().apply(out)
}

// ForRunner is the env for a daemon-side exec of runner ("claude" → Filter;
// anything else, codex included until verified → FilterStatic).
func ForRunner(env []string, runner string) []string {
	if k, ok := ParseKind(runner); ok && k == Claude {
		return Filter(env, Claude)
	}
	return FilterStatic(env)
}

// envNameOK is a plain environment name: what may follow `env -u` in a typed line.
var envNameOK = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
