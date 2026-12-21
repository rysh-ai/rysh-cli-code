// SPDX-License-Identifier: Apache-2.0

package main

// ASSIST-WA (sprint 0.2.30, out/rysh-assistant-plan-2026-12.md): `rysh
// assistant --channel whatsapp` brings up a WhatsApp round trip for the owner.
//   W1 the owner number is stored the way Meta names the sender (wa_id: digits,
//      no "+"), since the allowlist gate compares the sender id byte for byte
//      and a "+44…" seed never matches an inbound "44…"; a value that is not a
//      phone number is refused at setup;
//   W2 --relay writes relay: true and no WhatsApp credential at all: rysh-server
//      serves Meta's webhook and holds the token (docs/whatsapp-humanoid-testing.md);
//   W3 --relay without a configured upstream is refused before any profile is
//      written: the relay cannot reach the server without it;
//   W4 --relay refuses the direct-mode credential flags (they would be ignored)
//      and any channel but whatsapp;
//   W5 the channel check of a relay profile is not a FAIL and probes nothing:
//      the token is on the server, so a local Graph probe can only fail, and a
//      FAILed channel is never started.

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func relayUpstreamConfig() config.Config {
	cfg := config.Load()
	cfg.Upstream.Enabled = true
	cfg.Upstream.URL = "https://dev.rysh.example"
	cfg.Upstream.APIKey = "${RYSH_WA_TEST_UPSTREAM_KEY}"
	cfg.Upstream.Workspace = "11111111-2222-3333-4444-555555555555"
	return cfg
}

func relayArgs(extra ...string) []string {
	return append([]string{
		"--provider", "anthropic", "--key-env", "K", "--no-validate",
		"--channel", "whatsapp", "--relay", "--owner", "+44 7700 900123",
	}, extra...)
}

func TestAssistantWhatsAppOwnerIsStoredAsMetaWaID(t *testing.T) {
	chdirTemp(t)
	fields := assistantCredFields("whatsapp")
	values := make([]string, len(fields))
	for i, f := range fields {
		values[i] = "${" + f.EnvName + "}"
		if f.EnvName == "" {
			values[i] = "100000000000001"
		}
	}
	for _, owner := range []string{"+447700900123", "+44 7700 900123", "+44-7700-900123", "447700900123"} {
		content, err := buildAssistantSkill("anthropic", "m", "whatsapp", fields, values, owner)
		if err != nil {
			t.Fatalf("owner %q: %v", owner, err)
		}
		path, _, err := scaffoldAssistantProfile(content, true)
		if err != nil {
			t.Fatal(err)
		}
		fm, _ := parseAssistantSkill(t, path)
		if got := fm.Contacts["whatsapp"].Allowlist; len(got) != 1 || got[0] != "447700900123" {
			t.Errorf("owner %q: allowlist = %q, want [447700900123] (Meta's wa_id for the sender)", owner, got)
		}
	}
	for _, owner := range []string{"alice", "+44 77x0 900123", "+1 555", "++447700900123"} {
		if _, err := buildAssistantSkill("anthropic", "m", "whatsapp", fields, values, owner); err == nil || !strings.Contains(err.Error(), "WhatsApp number") {
			t.Errorf("owner %q: err = %v, want a refusal naming the WhatsApp number", owner, err)
		}
	}
}

func TestAssistantWhatsAppRelayProfileHoldsNoCredential(t *testing.T) {
	chdirTemp(t)
	if err := runAssistant(relayUpstreamConfig(), "", relayArgs()); err != nil {
		t.Fatalf("rysh assistant --relay: %v", err)
	}
	if _, _, err := parseSkillFile(assistantSkillPath()); err != nil {
		t.Fatalf("profile does not round-trip through the skill parser: %v", err)
	}
	fm, _ := parseAssistantSkill(t, assistantSkillPath())
	cc, ok := fm.Contacts["whatsapp"]
	if !ok {
		t.Fatalf("no whatsapp contact block: %+v", fm.Contacts)
	}
	if !cc.Relay {
		t.Error("relay = false, want true")
	}
	if cc.APIKey != "" || cc.AppSecret != "" || cc.VerifyToken != "" || cc.Phone != "" {
		t.Errorf("relay profile carries direct-mode fields: api_key %q app_secret %q verify_token %q phone %q",
			cc.APIKey, cc.AppSecret, cc.VerifyToken, cc.Phone)
	}
	if len(cc.Allowlist) != 1 || cc.Allowlist[0] != "447700900123" {
		t.Errorf("allowlist = %q, want [447700900123]", cc.Allowlist)
	}
	if cc.Governance != "ai" {
		t.Errorf("governance = %q, want ai", cc.Governance)
	}
}

func TestAssistantWhatsAppRelayNeedsAnUpstream(t *testing.T) {
	chdirTemp(t)
	cfg := config.Load()
	cfg.Upstream = config.UpstreamConfig{}
	err := runAssistant(cfg, "", relayArgs())
	if err == nil || !strings.Contains(err.Error(), "upstream") {
		t.Fatalf("err = %v, want a refusal naming the upstream config", err)
	}
	if _, statErr := os.Stat(assistantSkillPath()); statErr == nil {
		t.Error("a profile was written although the relay cannot reach the server")
	}
}

func TestAssistantRelayRefusesDirectFlagsAndOtherChannels(t *testing.T) {
	for _, flag := range [][]string{
		{"--api-key-env", "WA_TOKEN"}, {"--app-secret-env", "WA_SECRET"},
		{"--verify-token-env", "WA_VERIFY"}, {"--phone", "100000000000001"},
	} {
		chdirTemp(t)
		err := runAssistant(relayUpstreamConfig(), "", relayArgs(flag...))
		if err == nil || !strings.Contains(err.Error(), "--relay") || !strings.Contains(err.Error(), flag[0]) {
			t.Errorf("--relay %s: err = %v, want a refusal naming both flags", flag[0], err)
		}
	}
	chdirTemp(t)
	err := runAssistant(relayUpstreamConfig(), "", []string{
		"--provider", "anthropic", "--key-env", "K", "--no-validate",
		"--channel", "telegram", "--relay", "--owner", "424242", "--bot-token-env", "TG_TOKEN",
	})
	if err == nil || !strings.Contains(err.Error(), "--relay") || !strings.Contains(err.Error(), "whatsapp") {
		t.Errorf("--relay on telegram: err = %v, want a refusal saying relay is whatsapp only", err)
	}
}

func TestAssistantRelayChannelCheckIsNotAFail(t *testing.T) {
	deps := fakeDeps()
	deps.newAdapter = func(chType string, cc msg.ChannelConfig) (channels.ChannelAdapter, error) {
		return nil, errors.New("probe reached: a relay profile has no token to check")
	}
	chk := checkChannelConfig("whatsapp", msg.ChannelConfig{Relay: true}, deps)
	if chk.Status == doctorFail {
		t.Fatalf("relay check = FAIL (%s), want a non-binding pass: the token is held by rysh-server", chk.Detail)
	}
	if !strings.Contains(chk.Detail, "rysh-server") {
		t.Errorf("detail = %q, want it to say the server holds the credentials", chk.Detail)
	}
}
