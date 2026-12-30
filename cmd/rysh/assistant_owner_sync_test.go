// SPDX-License-Identifier: Apache-2.0

package main

// Design 155 section 3a, OWNER-SYNC (ac7f9513 13248): `rysh assistant
// --channel X --owner O --sync-owner` rewrites X's block, and only that.

import (
	"bufio"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

const ownerSyncProfile = `---
name: assistant
auto_approve: false
contacts:
  # my work chat
  slack:
    bot_token: ${OLD_BOT}
    allowlist:
      - UOLD
      - UFRIEND
    governance: human

  # my mail
  email:
    allowlist: [owner@example.test]
    config:
      address: old@example.test
model: claude-sonnet-5 # keep
---
my own words
`

func syncArgs(channel, owner string) []string {
	args := append([]string{}, multiChArgs(channel)...)
	for i, a := range args {
		if a == "--owner" {
			args[i+1] = owner
		}
	}
	return append(args, "--sync-owner")
}

func TestSyncOwnerRewritesOnlyItsBlock(t *testing.T) {
	setupWorkspace(t)
	writeProfile(t, ownerSyncProfile)
	channel, owner, created, err := ensureMultiCh(t, syncArgs("slack", "UNEW00000"))
	if err != nil || channel != "slack" || owner != "UNEW00000" || created {
		t.Fatalf("channel %q owner %q created %v err %v", channel, owner, created, err)
	}
	got := readProfile(t)
	head, _, _ := strings.Cut(ownerSyncProfile, "  slack:\n")
	_, tail, _ := strings.Cut(ownerSyncProfile, "governance: human\n")
	if !strings.HasPrefix(got, head) || !strings.HasSuffix(got, tail) {
		t.Errorf("the profile changed outside the slack block:\n%s", got)
	}
	fm, _, err := parseSkillFile(assistantSkillPath())
	if err != nil {
		t.Fatal(err)
	}
	cc := fm.Contacts["slack"]
	if len(cc.Allowlist) != 1 || cc.Allowlist[0] != "UNEW00000" || !cc.OwnerSync || cc.PairingPolicy != "request" {
		t.Errorf("slack block: allowlist %v owner_sync %v policy %q", cc.Allowlist, cc.OwnerSync, cc.PairingPolicy)
	}

	// The last block of the map, and a value that is not the owner.
	if _, _, _, err := ensureMultiCh(t, syncArgs("email", "new@example.test")); err != nil {
		t.Fatal(err)
	}
	got = readProfile(t)
	if strings.Contains(got, "old@example.test") || strings.Contains(got, "owner@example.test") {
		t.Errorf("the e-mail block keeps old values:\n%s", got)
	}
	if !strings.HasSuffix(got, "model: claude-sonnet-5 # keep\n---\nmy own words\n") || !strings.Contains(got, "  # my mail\n  email:\n") {
		t.Errorf("text around the e-mail block changed:\n%s", got)
	}

	if _, _, _, err := ensureMultiCh(t, syncArgs("email", "new@example.test")); err != nil {
		t.Fatal(err)
	}
	if readProfile(t) != got {
		t.Error("the same sync again changed the file")
	}
}

func TestSyncOwnerOnANewProfileAndANewChannel(t *testing.T) {
	setupWorkspace(t)
	for _, ch := range []string{"slack", "discord"} {
		if _, _, _, err := ensureMultiCh(t, append(multiChArgs(ch), "--sync-owner")); err != nil {
			t.Fatal(err)
		}
	}
	fm, _, err := parseSkillFile(assistantSkillPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range []string{"slack", "discord"} {
		if !fm.Contacts[ch].OwnerSync || len(fm.Contacts[ch].Allowlist) != 1 {
			t.Errorf("%s: owner_sync %v, %d ids", ch, fm.Contacts[ch].OwnerSync, len(fm.Contacts[ch].Allowlist))
		}
	}
}

func TestWithoutSyncOwnerTheProfileIsNotRewritten(t *testing.T) {
	setupWorkspace(t)
	writeProfile(t, ownerSyncProfile)
	args := syncArgs("slack", "UNEW00000")
	if _, _, _, err := ensureMultiCh(t, args[:len(args)-1]); err != nil {
		t.Fatal(err)
	}
	if readProfile(t) != ownerSyncProfile {
		t.Error("a run without --sync-owner rewrote an edited profile")
	}
}

func TestSyncOwnerNeedsAChannel(t *testing.T) {
	setupWorkspace(t)
	writeProfile(t, ownerSyncProfile)
	if _, _, _, err := ensureMultiCh(t, []string{"--owner", "UNEW00000", "--sync-owner"}); err == nil {
		t.Error("no error: the first channel by name was taken")
	}
}

// The hosted start writes every card's block before it starts anything.
func TestSyncOwnerWithoutStartOnlyWritesTheProfile(t *testing.T) {
	setupWorkspace(t)
	spawned, cmds := e33SessionSeams(t, 0)
	args := append([]string{"--provider", "anthropic", "--key-env", "E33_FAKE_KEY", "--no-validate", "--session", "mc"}, syncArgs("slack", "UNEW00000")...)
	env := assistantEnv{
		in:   bufio.NewReader(strings.NewReader("")),
		deps: e33Deps([]string{"E33_FAKE_KEY", "MC_SLACK_BOT", "MC_SLACK_APP"}, botStub{stubAdapter: stubAdapter{typ: "slack"}, bot: "mc_fake_bot"}),
	}
	var err error
	out := captureStdout(t, func() { err = runAssistantWith(config.Load(), "", args, env) })
	if err != nil {
		t.Fatalf("%v\n%s", err, masked(out))
	}
	if len(*spawned) != 0 || len(*cmds) != 0 {
		t.Errorf("spawned %v, commands %v", *spawned, *cmds)
	}
	if strings.Contains(out, "to start it later") || !strings.Contains(out, "nothing started") {
		t.Errorf("output does not say that only the profile was written:\n%s", masked(out))
	}
	fm, _, perr := parseSkillFile(assistantSkillPath())
	if perr != nil || !fm.Contacts["slack"].OwnerSync {
		t.Errorf("profile not synced: %v", perr)
	}
}
