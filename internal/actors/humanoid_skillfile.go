// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"

	"gopkg.in/yaml.v3"
)

// splitFrontmatter separates a "---"-delimited YAML frontmatter block from the
// body. The closing delimiter is matched only on a line that is exactly "---"
// (after trimming), so a "---" appearing inside a comment or value — e.g. a
// "# --- section ---" divider — is NOT mistaken for the delimiter. Returns
// ok=false when there is no well-formed frontmatter.
func splitFrontmatter(content string) (frontmatter, body string, ok bool) {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", false
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return strings.Join(lines[1:i], "\n"), strings.Join(lines[i+1:], "\n"), true
		}
	}
	return "", "", false
}

// humanoidFrontmatter represents the YAML frontmatter of a humanoid skill file.
// It extends skillFrontmatter with a contacts section for external channels.
type humanoidFrontmatter struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	// Provider selects the model provider this humanoid runs on (design 006
	// MP2): anthropic | openai | ollama. Empty = the config/default provider.
	Provider string `yaml:"provider"`
	Model    string `yaml:"model"`
	// Profile marks a preconfigured humanoid profile (design 007 PM1/PM3).
	// "assistant" selects the fail-closed personal-assistant defaults.
	Profile string `yaml:"profile"`
	// AutoApprove is the `auto_approve:` field. Absent (nil) means the default,
	// which is TRUE: a humanoid runs headless — driven by a chat channel with
	// nobody at the keyboard — so gating its tool calls on a dialog nobody is
	// watching stalls the run rather than securing it. Set `auto_approve: false`
	// to gate every consequential tool call on an explicit owner "yes".
	// Policy `always_gate` / `bash.deny` rules still override this (design 013,
	// restrictive-wins) — auto-approval cannot un-gate what policy gates.
	AutoApprove *bool `yaml:"auto_approve"`
	// PaneTail is the `pane_tail:` field (N3a, sprint 0.2.18): true lets the
	// owner's assistant relay the tail of the pane the owner pinned a chat to
	// (/use), redacted and audited. Absent = false = off.
	PaneTail bool `yaml:"pane_tail"`
	// ContactsRunCommands is the `contacts_run_commands:` field (HF-1,
	// security-lead ledger 494). Absent = false: every host tool (contactHostTools,
	// 16 tools: bash, file_write, edit, pane_send, rysh_command, …) waits for an
	// owner "yes", even under auto_approve. true LETS THIS HUMANOID'S CHANNEL
	// CONTACTS RUN COMMANDS unattended: bash in the contact sandbox (HF-2), the
	// refused tools still refused.
	ContactsRunCommands bool `yaml:"contacts_run_commands"`
	// Role is the `role:` block (G15a); nil = not a role agent.
	Role     *msg.HumanoidRole            `yaml:"role"`
	Contacts map[string]msg.ChannelConfig `yaml:"contacts"`
	// ChatTask is the `chat_task:` block (CHAT-TASK, design 073); nil = off.
	ChatTask *chatTaskYAML `yaml:"chat_task"`
}

// humanoidDefinition holds the parsed result of a humanoid skill file.
type humanoidDefinition struct {
	Name        string
	Description string
	Provider    string
	Model       string
	Profile     string
	AutoApprove *bool // nil = default (true); see humanoidFrontmatter
	PaneTail    bool
	// ContactsRunCommands: see humanoidFrontmatter (HF-1); false = gated.
	ContactsRunCommands bool
	Role                *msg.HumanoidRole
	SystemPrompt        string
	Contacts            map[string]msg.ChannelConfig
}

// contactHasExplicitKey reports whether the raw frontmatter's
// contacts.<channelType> block carries the key at all. ChannelConfig.Relay is
// a plain bool, so after unmarshaling `relay: false` and "key absent" look
// identical — but conflict detection in normalizeWhatsAppRelayMode must
// distinguish an explicit `relay: false` from mere omission.
func contactHasExplicitKey(fmRaw, channelType, key string) bool {
	var probe struct {
		Contacts map[string]map[string]any `yaml:"contacts"`
	}
	if err := yaml.Unmarshal([]byte(fmRaw), &probe); err != nil {
		return false
	}
	_, ok := probe.Contacts[channelType][key]
	return ok
}

// normalizeWhatsAppRelayMode maps the documented `mode:` spelling onto the
// canonical `relay:` switch for a whatsapp contact block. `relay: true` stays
// canonical; `mode: relay` is an accepted alias and `mode: direct` an explicit
// opt-in to the default. Anything else fails loudly — mirroring how agent
// skill files reject an `isolation:` typo — because a mistyped mode silently
// running DIRECT would pull the Graph token down to the laptop that relay mode
// exists to protect. A conflict between the two spellings is an error too:
// picking either side silently would honor a config the author never wrote.
// relayExplicit reports whether the block spelled out a `relay:` key.
func normalizeWhatsAppRelayMode(cc msg.ChannelConfig, relayExplicit bool) (msg.ChannelConfig, error) {
	return normalizeChannelRelayMode("whatsapp", cc, relayExplicit)
}

// normalizeChannelRelayMode is normalizeWhatsAppRelayMode for any channel with
// a relay mode (whatsapp; github, E-108). channelType prefixes the errors.
func normalizeChannelRelayMode(channelType string, cc msg.ChannelConfig, relayExplicit bool) (msg.ChannelConfig, error) {
	switch mode := strings.ToLower(strings.TrimSpace(cc.Mode)); mode {
	case "":
		// No mode key: `relay:` alone decides (absent = direct, the default).
	case "relay":
		if relayExplicit && !cc.Relay {
			return cc, fmt.Errorf("%s: conflicting relay settings: `mode: relay` with `relay: false` — remove one (canonical spelling is `relay: true`)", channelType)
		}
		cc.Relay = true
	case "direct":
		if cc.Relay {
			return cc, fmt.Errorf("%s: conflicting relay settings: `mode: direct` with `relay: true` — remove one", channelType)
		}
	default:
		return cc, fmt.Errorf("%s: unknown mode %q (use \"relay\" or \"direct\"; canonical relay spelling is `relay: true`)", channelType, cc.Mode)
	}
	return cc, nil
}

// envVarPattern matches ${VAR_NAME} references in config values.
var envVarPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// envOnlyExpand is the fallback ${VAR} expander used when no secret store is
// wired in (e.g. unit tests): it resolves from the process environment only,
// leaving unresolved references untouched.
func envOnlyExpand(s string) string {
	return envVarPattern.ReplaceAllStringFunc(s, func(match string) string {
		varName := envVarPattern.FindStringSubmatch(match)[1]
		if val, ok := os.LookupEnv(varName); ok {
			return val
		}
		return match // leave unresolved if env var not set
	})
}

// unresolvedCredentialRef reports a credential field that still holds a ${NAME}
// reference after expansion. An adapter would send the reference text as the
// credential — Telegram answers that with getMe 404, which reads like a bad
// token — so the channel must not start. The error names the field, the
// reference and where the daemon looks; never a value.
func unresolvedCredentialRef(cc msg.ChannelConfig) error {
	fields := []struct{ key, val string }{
		{"bot_token", cc.BotToken},
		{"app_token", cc.AppToken},
		{"api_key", cc.APIKey},
		{"app_secret", cc.AppSecret},
		{"auth_token", cc.AuthToken},
		{"verify_token", cc.VerifyToken},
	}
	if cc.EmailConfig != nil {
		fields = append(fields, struct{ key, val string }{"password", cc.EmailConfig.Password})
	}
	for _, f := range fields {
		if m := envVarPattern.FindStringSubmatch(f.val); m != nil {
			name := m[1]
			return fmt.Errorf("%s is ${%s}, which this session's daemon cannot resolve — store it in %s (rysh setup does), or ##secret new %s <value>, or start the daemon with %s in its environment",
				f.key, name, filepath.Join(".rysh", "secrets", projectSecretScope, name), name, name)
		}
	}
	return nil
}

// resolveChannelEnvVars resolves ${VAR} references in all string fields of a
// ChannelConfig using the supplied expander, which applies the session →
// config → environment secret precedence.
// voicePINRef is the only form a voice_pins value takes in a skill file.
var voicePINRef = regexp.MustCompile(`^\$\{[A-Za-z_][A-Za-z0-9_]*\}$`)

// voicePINRefs refuses an inline voice PIN (security-lead 15732 MED-1). The
// error names the number by its last 4 digits and the key, never the value.
func voicePINRefs(cc msg.ChannelConfig) error {
	for number, ref := range cc.VoicePINs {
		if !voicePINRef.MatchString(ref) {
			tail := number
			if len(tail) > 4 {
				tail = tail[len(tail)-4:]
			}
			return fmt.Errorf("voice_pins for the number ending %s must be a secret reference like ${VOICE_PIN_NAME}, not a value", tail)
		}
	}
	return nil
}

func resolveChannelEnvVars(cc msg.ChannelConfig, expand func(string) string) msg.ChannelConfig {
	cc.Phone = expand(cc.Phone)
	cc.APIKey = expand(cc.APIKey)
	cc.BusinessID = expand(cc.BusinessID)
	cc.VerifyToken = expand(cc.VerifyToken)
	cc.AppSecret = expand(cc.AppSecret)
	cc.WebhookPort = expand(cc.WebhookPort)
	cc.GraphVersion = expand(cc.GraphVersion)
	cc.BotToken = expand(cc.BotToken)
	cc.AppToken = expand(cc.AppToken)
	// Signal sidecar endpoint may carry a secret-bearing path/addr.
	cc.SidecarAddr = expand(cc.SidecarAddr)
	// Email nested config
	if cc.EmailConfig != nil {
		cc.EmailConfig.Address = expand(cc.EmailConfig.Address)
		cc.EmailConfig.IMAPHost = expand(cc.EmailConfig.IMAPHost)
		cc.EmailConfig.SMTPHost = expand(cc.EmailConfig.SMTPHost)
		cc.EmailConfig.Username = expand(cc.EmailConfig.Username)
		cc.EmailConfig.Password = expand(cc.EmailConfig.Password)
	}
	cc.Number = expand(cc.Number)
	cc.Provider = expand(cc.Provider)
	cc.AccountSID = expand(cc.AccountSID)
	cc.AuthToken = expand(cc.AuthToken)
	cc.WebhookURL = expand(cc.WebhookURL)
	// Voice PINs are secret references (checked at load, voicePINRefs).
	if len(cc.VoicePINs) > 0 {
		pins := make(map[string]string, len(cc.VoicePINs))
		for number, ref := range cc.VoicePINs {
			pins[number] = expand(ref)
		}
		cc.VoicePINs = pins
	}
	// Teams: app_id and tenant_id are identifiers rather than secrets, but they
	// expand like every other field so a skill file can keep them alongside the
	// client secret (cc.AppSecret, expanded above) instead of half in .rysh and
	// half inline.
	cc.AppID = expand(cc.AppID)
	cc.TenantID = expand(cc.TenantID)
	// GitHub: the trigger handle and the API base expand like every other field.
	cc.BotLogin = expand(cc.BotLogin)
	cc.APIBase = expand(cc.APIBase)

	resolved := make([]string, len(cc.Channels))
	for i, ch := range cc.Channels {
		resolved[i] = expand(ch)
	}
	cc.Channels = resolved

	resolvedCORS := make([]string, len(cc.CORSOrigins))
	for i, origin := range cc.CORSOrigins {
		resolvedCORS[i] = expand(origin)
	}
	cc.CORSOrigins = resolvedCORS

	// Pairing allowlist entries may reference secret-stored contact IDs
	// (e.g. "${MY_NUMBER}"), so they expand like every other channel field.
	// A nil slice stays nil: the presence/absence of an allowlist decides
	// whether the channel's admission gate is active (WS3, design 003).
	if len(cc.Allowlist) > 0 {
		resolvedAllow := make([]string, len(cc.Allowlist))
		for i, sender := range cc.Allowlist {
			resolvedAllow[i] = expand(sender)
		}
		cc.Allowlist = resolvedAllow
	}

	return cc
}

// parseHumanoidFile parses a humanoid skill .md file.
// The format is YAML frontmatter (delimited by ---) followed by the system prompt body.
// The YAML frontmatter extends the agent format with a contacts section.
//
// Example:
//
//	---
//	name: support-agent
//	description: Customer support humanoid
//	model: claude-sonnet-5
//	contacts:
//	  slack:
//	    bot_token: "${SLACK_BOT_TOKEN}"
//	    app_token: "${SLACK_APP_TOKEN}"
//	    channels:
//	      - "#support"
//	  email:
//	    type: gmail
//	    config:
//	      address: "support@example.com"
//	      imap_host: "imap.gmail.com"
//	      imap_port: 993
//	      smtp_host: "smtp.gmail.com"
//	      smtp_port: 587
//	      username: "${EMAIL_USER}"
//	      password: "${EMAIL_PASS}"
//	---
//	You are a customer support agent. Help users with their questions...
//
// expand fills ${NAME} placeholders in the contact configs and the system prompt
// body from the named-value stores — secrets (.rysh/secrets) then variables
// (.rysh/variables) then the environment, most-specific scope first. A nil expand
// falls back to environment-only resolution.
func parseHumanoidFile(path string, expand func(string) string) (*humanoidDefinition, error) {
	if expand == nil {
		expand = envOnlyExpand
	}
	// Resolve to the skill file itself (an entity dir becomes its SKILL.md).
	path = skillFilePath("humanoids", path)

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read humanoid file: %w", err)
	}

	content := string(data)

	// Split frontmatter from body. The closing "---" is matched only on its own
	// line, so a "---" inside a YAML comment (e.g. "# --- section ---") does not
	// truncate the frontmatter. If there is no well-formed frontmatter, treat the
	// entire content as the system prompt.
	fmRaw, body, ok := splitFrontmatter(content)
	if !ok {
		return &humanoidDefinition{
			Name:         deriveSkillName(path),
			SystemPrompt: strings.TrimSpace(expand(content)),
		}, nil
	}

	var fm humanoidFrontmatter
	if err := yaml.Unmarshal([]byte(fmRaw), &fm); err != nil {
		return nil, fmt.Errorf("parse humanoid frontmatter: %w", err)
	}

	// If name is empty in frontmatter, derive from filename / parent dir.
	if fm.Name == "" {
		fm.Name = deriveSkillName(path)
	}

	// Resolve secret placeholders in contact configs.
	resolved := make(map[string]msg.ChannelConfig, len(fm.Contacts))
	for channelType, cc := range fm.Contacts {
		if err := voicePINRefs(cc); err != nil {
			return nil, fmt.Errorf("humanoid %s: %s: %w", path, channelType, err)
		}
		cc = resolveChannelEnvVars(cc, expand)
		// WhatsApp: fold the `mode:` alias into the canonical `relay:` switch
		// (or fail loudly on a typo/conflict) — the adapter and the upstream
		// credential fetch key exclusively off cc.Relay.
		// GitHub (E-108) takes the same spelling.
		if channelType == "whatsapp" || channelType == "github" {
			var err error
			cc, err = normalizeChannelRelayMode(channelType, cc, contactHasExplicitKey(fmRaw, channelType, "relay"))
			if err != nil {
				return nil, fmt.Errorf("humanoid %s: %w", path, err)
			}
		}
		// Default Enabled to true if the block is present.
		if !cc.Enabled {
			cc.Enabled = true
		}
		resolved[channelType] = cc
	}

	// A role agent posts to Slack only after a Slack approval (G15a), so its
	// Slack channel cannot run AI-governed.
	if fm.Role != nil && strings.EqualFold(strings.TrimSpace(resolved["slack"].Governance), "ai") {
		return nil, fmt.Errorf("humanoid %s: a role agent's slack governance must be human (it posts only after a Slack approval)", path)
	}

	return &humanoidDefinition{
		Name:        fm.Name,
		Description: fm.Description,
		// Provider/model/profile pass through the ${ENV} expander like every
		// other frontmatter value (they are not secrets, but a "${...}"
		// reference expands harmlessly and consistently).
		Provider:            strings.TrimSpace(expand(fm.Provider)),
		Model:               fm.Model,
		Profile:             strings.TrimSpace(expand(fm.Profile)),
		AutoApprove:         fm.AutoApprove,
		PaneTail:            fm.PaneTail,
		ContactsRunCommands: fm.ContactsRunCommands,
		Role:                fm.Role,
		SystemPrompt:        strings.TrimSpace(expand(body)),
		Contacts:            resolved,
	}, nil
}

// parseHumanoidDir scans a directory whose immediate children are per-humanoid
// directories, each containing a SKILL.md. Returns the parsed definitions,
// skipping any subdirectory without a readable SKILL.md.
func parseHumanoidDir(dirPath string, expand func(string) string) ([]*humanoidDefinition, error) {
	dirPath = resolveRyshPath("humanoids", dirPath)
	entries, err := os.ReadDir(dirPath)
	if err != nil {
		return nil, fmt.Errorf("read humanoid directory: %w", err)
	}

	var defs []*humanoidDefinition
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillPath := filepath.Join(dirPath, entry.Name(), "SKILL.md")
		def, err := parseHumanoidFile(skillPath, expand)
		if err != nil {
			continue // skip entries without a readable SKILL.md
		}
		defs = append(defs, def)
	}
	return defs, nil
}
