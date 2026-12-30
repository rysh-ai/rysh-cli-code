// SPDX-License-Identifier: Apache-2.0

package actors

// Design 155 section 3a, OWNER-SYNC (ac7f9513 13248), the daemon side.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

func syncedContacts(channel, owner string) map[string]msg.ChannelConfig {
	return map[string]msg.ChannelConfig{channel: {Enabled: true, PairingPolicy: "request", Allowlist: []string{owner}, OwnerSync: true}}
}

// The profile names the new owner, the store still the old one (also what a
// crash between the two writes leaves): the next spawn puts the store right.
func TestSpawnReplacesTheOldOwnerInTheStore(t *testing.T) {
	h, _ := newHumanoidForPairingTest(t, syncedContacts("slack", "UOLD"))
	h.mergeDeclaredAllowlists()
	h.contacts = syncedContacts("slack", "UNEW")
	for i := 0; i < 2; i++ {
		h.mergeDeclaredAllowlists()
		if h.pairingAllowed("slack", "UOLD") || !h.pairingAllowed("slack", "UNEW") {
			t.Fatalf("spawn %d: old owner allowed %v, new owner allowed %v", i+1, h.pairingAllowed("slack", "UOLD"), h.pairingAllowed("slack", "UNEW"))
		}
	}
}

func TestSpawnWithoutOwnerSyncStaysAdditive(t *testing.T) {
	h, _ := newHumanoidForPairingTest(t, map[string]msg.ChannelConfig{"slack": {Allowlist: []string{"UONE"}}})
	h.mergeDeclaredAllowlists()
	h.contacts = map[string]msg.ChannelConfig{"slack": {Allowlist: []string{"UTWO"}}}
	h.mergeDeclaredAllowlists()
	if !h.pairingAllowed("slack", "UONE") || !h.pairingAllowed("slack", "UTWO") {
		t.Error("a hand-written allowlist is no longer additive")
	}
}

// The channel type is one no adapter exists for, so nothing can dial out: the
// refusal has to come before the adapter, and say why.
func TestChannelNotStartedWhenTheOwnerResetFailed(t *testing.T) {
	const ch = "nosuchchannel"
	for name, cc := range map[string]msg.ChannelConfig{
		"store not writable": syncedContacts(ch, "UNEW")[ch],
		"two owners":         {Enabled: true, PairingPolicy: "request", Allowlist: []string{"UOLD", "UNEW"}, OwnerSync: true},
		"no owner":           {Enabled: true, PairingPolicy: "request", OwnerSync: true},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := newHumanoidForPairingTest(t, map[string]msg.ChannelConfig{ch: cc})
			if name == "store not writable" {
				if err := os.MkdirAll(filepath.Join(".rysh", "channel-state"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(".rysh", "channel-state", "pairing"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var got *msg.MsgHumanoidChannelStatus
			h.channelStatusSink = func(m *msg.MsgHumanoidChannelStatus) { got = m }
			h.mergeDeclaredAllowlists()
			h.startChannel(ch, cc)
			if got == nil || got.Connected || !strings.Contains(got.Error, "owner") {
				t.Errorf("status = %+v, want not connected because of the owner", got)
			}
		})
	}
	t.Run("a later spawn that works starts again", func(t *testing.T) {
		h, _ := newHumanoidForPairingTest(t, map[string]msg.ChannelConfig{ch: {Enabled: true, OwnerSync: true}})
		h.mergeDeclaredAllowlists()
		h.contacts = syncedContacts(ch, "UNEW")
		h.mergeDeclaredAllowlists()
		var got *msg.MsgHumanoidChannelStatus
		h.channelStatusSink = func(m *msg.MsgHumanoidChannelStatus) { got = m }
		h.startChannel(ch, h.contacts[ch])
		if got == nil || strings.Contains(got.Error, "owner") {
			t.Errorf("status = %+v, want past the owner check", got)
		}
	})
}

// A new daemon restores the assistant from the registry's KV record before
// any start line runs. That record holds the allowlist of the last spawn.
func TestRestoreTakesTheOwnerFromTheProfile(t *testing.T) {
	write := func(t *testing.T, body string) *HumanoidRegistryActor {
		t.Helper()
		dir := filepath.Join(t.TempDir(), ".rysh")
		if body != "" {
			p := filepath.Join(dir, "humanoids", "assistant")
			if err := os.MkdirAll(p, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(p, "SKILL.md"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return &HumanoidRegistryActor{cfg: config.Config{RyshDir: dir}}
	}
	const synced = "---\nname: assistant\ncontacts:\n  slack:\n    owner_sync: true\n    pairing_policy: request\n    allowlist: [UNEW]\n---\nbody\n"
	old := syncedContacts("slack", "UOLD")
	cc := old["slack"]
	cc.Governance = "human"
	old["slack"] = cc
	old["telegram"] = msg.ChannelConfig{Allowlist: []string{"7"}}

	got := write(t, synced).restoredContacts("assistant", old)
	if s := got["slack"]; len(s.Allowlist) != 1 || s.Allowlist[0] != "UNEW" || !s.OwnerSync || s.Governance != "human" {
		t.Errorf("slack restored as allowlist %v owner_sync %v governance %q", s.Allowlist, s.OwnerSync, s.Governance)
	}
	if len(got["telegram"].Allowlist) != 1 {
		t.Error("a channel without owner_sync changed")
	}
	for name, body := range map[string]string{"no profile": "", "broken profile": "---\ncontacts: [\n---\n", "block gone": "---\nname: assistant\n---\nbody\n"} {
		got := write(t, body).restoredContacts("assistant", old)
		if _, ok := got["slack"]; ok {
			t.Errorf("%s: the channel is restored with the recorded owner", name)
		}
		if _, ok := got["telegram"]; !ok {
			t.Errorf("%s: a channel without owner_sync is gone", name)
		}
	}
}
