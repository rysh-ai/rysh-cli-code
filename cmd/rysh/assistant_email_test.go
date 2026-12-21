// SPDX-License-Identifier: Apache-2.0

package main

// MAIL-IN (sprint 0.2.30, out/rysh-assistant-plan-2026-12.md §1): `rysh
// assistant --channel email` brings up the assistant on an IMAP/SMTP mailbox,
// so inbound mail from the owner gets an agent reply.
//   M1 email is an assistant preset, and its owner prompt asks for an address;
//   M2 the profile seeds the allowlist with the owner's bare address only,
//      governance ai, the password as a ${NAME} reference, and authserv_id
//      (Gmail's mx.google.com by default) so only mail that passes DMARC for
//      the owner's own domain is admitted (docs/email-approvals.md);
//   M3 an owner that is not one bare address is refused at setup, since the
//      gate compares the From addr-spec byte for byte;
//   M4 an empty authserv_id is refused: an assistant that runs tools must not
//      take a From line on trust.

import (
	"strings"
	"testing"
)

func assistantEmailValues(t *testing.T, fields []credField, authserv string) []string {
	t.Helper()
	values := make([]string, len(fields))
	for i, f := range fields {
		switch f.Key {
		case "username":
			values[i] = "${EMAIL_USER}"
		case "password":
			values[i] = "${EMAIL_PASS}"
		case "address":
			values[i] = "assistant@example.com"
		case "authserv_id":
			values[i] = authserv
		default:
			values[i] = f.Default
		}
	}
	return values
}

func TestAssistantEmailIsAPreset(t *testing.T) {
	if _, ok := assistantPresetByChannel("email"); !ok {
		t.Fatal("email is not an assistant preset")
	}
	hint := ownerContactHint("email")
	if !strings.Contains(hint.What, "address") || hint.Label == ownerContactHint("no-such-channel").Label {
		t.Errorf("email owner hint = %+v, want one that asks for your e-mail address", hint)
	}
}

func TestAssistantEmailSkillCarriesOwnerAndAuthserv(t *testing.T) {
	chdirTemp(t)
	fields := assistantCredFields("email")
	var authDefault string
	for _, f := range fields {
		if f.Key == "authserv_id" {
			authDefault = f.Default
		}
	}
	if authDefault != "mx.google.com" {
		t.Fatalf("authserv_id default = %q, want mx.google.com (the gmail type default)", authDefault)
	}
	content, err := buildAssistantSkill("anthropic", "m", "email", fields,
		assistantEmailValues(t, fields, authDefault), "owner@example.com")
	if err != nil {
		t.Fatalf("buildAssistantSkill: %v", err)
	}
	path, _, err := scaffoldAssistantProfile(content, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseSkillFile(path); err != nil {
		t.Fatalf("profile does not round-trip through the skill parser: %v", err)
	}
	fm, _ := parseAssistantSkill(t, path)
	cc, ok := fm.Contacts["email"]
	if !ok {
		t.Fatalf("no email contact block: %+v", fm.Contacts)
	}
	if len(cc.Allowlist) != 1 || cc.Allowlist[0] != "owner@example.com" {
		t.Errorf("allowlist = %v, want the owner only", cc.Allowlist)
	}
	if cc.Governance != "ai" || cc.PairingPolicy != "request" {
		t.Errorf("governance %q pairing_policy %q, want ai / request", cc.Governance, cc.PairingPolicy)
	}
	if cc.EmailConfig == nil {
		t.Fatalf("no email config block in %s", content)
	}
	if cc.EmailConfig.Password != "${EMAIL_PASS}" || cc.EmailConfig.Username != "${EMAIL_USER}" {
		t.Errorf("credentials are not ${NAME} references")
	}
	if cc.EmailConfig.AuthservID != "mx.google.com" {
		t.Errorf("authserv_id = %q, want mx.google.com", cc.EmailConfig.AuthservID)
	}
}

func TestAssistantEmailRefusesNonBareOwner(t *testing.T) {
	fields := assistantCredFields("email")
	for _, owner := range []string{"Me <owner@example.com>", "owner", "a@example.com, b@example.com", "owner@example.com\nBcc: x@example.com"} {
		if _, err := buildAssistantSkill("anthropic", "m", "email", fields,
			assistantEmailValues(t, fields, "mx.google.com"), owner); err == nil {
			t.Errorf("owner %q accepted, want a refusal (one bare address only)", owner)
		}
	}
}

func TestAssistantEmailRefusesEmptyAuthserv(t *testing.T) {
	fields := assistantCredFields("email")
	if _, err := buildAssistantSkill("anthropic", "m", "email", fields,
		assistantEmailValues(t, fields, " "), "owner@example.com"); err == nil {
		t.Error("empty authserv_id accepted, want a refusal (From would be taken on trust)")
	}
}
