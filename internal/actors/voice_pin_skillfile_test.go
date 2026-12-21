// SPDX-License-Identifier: Apache-2.0

package actors

// VOICE a, security-lead 15732 MED-1: voice_pins values are secret
// references. Each is expanded like every other secret field; an inline value
// is refused at load, naming the number by its last 4 digits and the key,
// never the value; the expanded map survives the JSON hops a contact config
// takes (MsgHumanoidCreate, the registry KV).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const voicePinSkill = `---
name: phone-assistant
contacts:
  phone:
    provider: twilio
    number: "+15550100"
    voice: true
    voice_callers: ["+15550142"]
    voice_pins:
      "+15550142": %s
---
body
`

func writeVoiceSkill(t *testing.T, pin string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "phone-assistant.md")
	if err := os.WriteFile(path, []byte(strings.Replace(voicePinSkill, "%s", pin, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVoicePINFromSkillFileSecret(t *testing.T) {
	const secret = "482913"
	expand := func(s string) string { return strings.ReplaceAll(s, "${VOICE_PIN_OWNER}", secret) }

	def, err := parseHumanoidFile(writeVoiceSkill(t, `"${VOICE_PIN_OWNER}"`), expand)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got := def.Contacts["phone"].VoicePINs["+15550142"]; got != secret {
		t.Fatalf("voice_pins not expanded from the secret (got %d chars)", len(got))
	}

	// The JSON hops: the create message, then the registry's KV record.
	b, err := json.Marshal(&msg.MsgHumanoidCreate{Name: def.Name, Contacts: def.Contacts})
	if err != nil {
		t.Fatal(err)
	}
	var create msg.MsgHumanoidCreate
	if err := json.Unmarshal(b, &create); err != nil {
		t.Fatal(err)
	}
	kv := &recordingKV{}
	r := &HumanoidRegistryActor{
		humanoids: map[string]*humanoidEntry{"a": newHumanoidEntry("a", "sp", create.Contacts, humanoidOpts{}, nil)},
		kvStore:   kv,
	}
	r.persistToKV()
	var entries map[string]humanoidKV
	if err := json.Unmarshal(kv.data["humanoids"], &entries); err != nil {
		t.Fatal(err)
	}
	if got := entries["a"].Contacts["phone"].VoicePINs["+15550142"]; got != secret {
		t.Fatalf("voice_pins lost on a JSON hop (got %d chars)", len(got))
	}
}

func TestVoicePINInlineRefusedAtLoad(t *testing.T) {
	for _, inline := range []string{`"482913"`, `"pin-${VOICE_PIN_OWNER}"`, `"$VOICE_PIN_OWNER"`} {
		_, err := parseHumanoidFile(writeVoiceSkill(t, inline), func(s string) string { return s })
		if err == nil {
			t.Errorf("voice_pins %s loaded, want refused (a secret reference only)", inline)
			continue
		}
		e := err.Error()
		if !strings.Contains(e, "voice_pins") || !strings.Contains(e, "0142") || strings.Contains(e, "482913") || strings.Contains(e, "+15550142") {
			t.Errorf("error %q, want voice_pins and the number's last 4 digits, never the value or the full number", e)
		}
	}
}
