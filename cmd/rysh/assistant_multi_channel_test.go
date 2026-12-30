// SPDX-License-Identifier: Apache-2.0

package main

// Design 155 MULTI-CH (S3-DC, 2026-12-27): a hosted assistant with a Slack and
// a Discord card runs one `rysh assistant --channel X --start` line per card.
// The first line wrote the profile and every later line ignored its --channel,
// so the Discord bot never came online.
//   M1 the three hosted lines give one profile with three blocks, and each
//      line starts its own channel;
//   M2 adding a channel keeps every other byte of an edited profile;
//   M3 a channel the profile already has writes nothing and is the one
//      returned (not the first by name), as on a sandbox resume;
//   M4 a profile the block cannot be added to is an error, file untouched.

import (
	"bufio"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func multiChArgs(channel string) []string {
	switch channel {
	case "slack":
		return []string{"--channel", "slack", "--owner", "U0FAKEOWNER", "--bot-token-env", "MC_SLACK_BOT", "--app-token-env", "MC_SLACK_APP"}
	case "email":
		return []string{"--channel", "email", "--owner", "owner@example.test", "--address", "bot@example.test",
			"--imap-host", "imap.example.test", "--smtp-host", "smtp.example.test", "--username-env", "MC_MAIL_USER", "--password-env", "MC_MAIL_PASS"}
	}
	return []string{"--channel", "discord", "--owner", "100000000000000001", "--bot-token-env", "MC_DISCORD_BOT"}
}

func ensureMultiCh(t *testing.T, args []string) (channel, owner string, created bool, err error) {
	t.Helper()
	captureStdout(t, func() {
		channel, owner, _, created, err = ensureAssistantProfile(config.Load(), args, nil, false, "anthropic", "", nil)
	})
	return channel, owner, created, err
}

func readProfile(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(assistantSkillPath())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeProfile(t *testing.T, content string) {
	t.Helper()
	if _, err := writeSkillFile(assistantName, content, true); err != nil {
		t.Fatal(err)
	}
}

func TestAssistantLinePerChannelStartsEveryChannel(t *testing.T) {
	setupWorkspace(t)
	_, cm := e33SessionSeams(t, 0)
	owners := map[string]string{"slack": "U0FAKEOWNER", "email": "owner@example.test", "discord": "100000000000000001"}
	for _, ch := range []string{"slack", "email", "discord"} {
		args := append([]string{"--provider", "anthropic", "--key-env", "E33_FAKE_KEY", "--no-validate",
			"--session", "mc", "--start", "--no-verify"}, multiChArgs(ch)...)
		var err error
		env := assistantEnv{
			in: bufio.NewReader(strings.NewReader("")),
			deps: e33Deps([]string{"E33_FAKE_KEY", "MC_SLACK_BOT", "MC_SLACK_APP", "MC_MAIL_USER", "MC_MAIL_PASS", "MC_DISCORD_BOT"},
				botStub{stubAdapter: stubAdapter{typ: ch}, bot: "mc_fake_bot"}),
		}
		out := captureStdout(t, func() { err = runAssistantWith(config.Load(), "", args, env) })
		if err != nil {
			t.Fatalf("%s: %v\n%s", ch, err, masked(out))
		}
	}
	var starts []string
	for _, c := range *cm {
		if s, ok := strings.CutPrefix(c, "mc: humanoid channel start assistant "); ok {
			starts = append(starts, s)
		}
	}
	if want := []string{"slack", "email", "discord"}; !reflect.DeepEqual(starts, want) {
		t.Errorf("channel starts %q, want %q", starts, want)
	}
	fm, _, err := parseSkillFile(assistantSkillPath())
	if err != nil {
		t.Fatal(err)
	}
	if len(fm.Contacts) != 3 {
		t.Fatalf("%d channel blocks, want slack, email and discord", len(fm.Contacts))
	}
	for ch, owner := range owners {
		cc := fm.Contacts[ch]
		if !reflect.DeepEqual(cc.Allowlist, []string{owner}) || cc.Governance != "ai" || cc.ReplyMode != "mentions" || cc.PairingPolicy != "request" {
			t.Errorf("%s: allowlist %q governance %q reply_mode %q pairing %q, want a first run's block with its own owner",
				ch, cc.Allowlist, cc.Governance, cc.ReplyMode, cc.PairingPolicy)
		}
	}
	if got := fm.Contacts["discord"].BotToken; got != "${MC_DISCORD_BOT}" {
		t.Errorf("discord bot token is not its ${ENV} reference (%d bytes)", len(got))
	}
}

const multiChEdited = `---
name: assistant
# my own note
description: 'edited by me'
auto_approve: false
contacts:
    # the work bot
    slack:
        bot_token: ${MC_SLACK_BOT}   # from the env
        app_token: ${MC_SLACK_APP}
        governance: human
        allowlist: [U0FAKEOWNER, U0FRIEND]
custom_key: {a: 1}
---
My own prompt.

---
contacts: not frontmatter
`

func TestAssistantAddedChannelKeepsTheEditedProfile(t *testing.T) {
	setupWorkspace(t)
	writeProfile(t, multiChEdited)
	channel, owner, created, err := ensureMultiCh(t, multiChArgs("discord"))
	if err != nil || channel != "discord" || owner != "100000000000000001" || created {
		t.Fatalf("channel %q owner %q created %v err %v, want discord, its owner, not created", channel, owner, created, err)
	}
	got := readProfile(t)
	const head = "auto_approve: false\ncontacts:\n"
	i := strings.Index(multiChEdited, head) + len(head)
	if !strings.HasPrefix(got, multiChEdited[:i]) || !strings.HasSuffix(got, multiChEdited[i:]) || len(got) <= len(multiChEdited) {
		t.Fatalf("the edited profile changed outside the new block:\n%s", got)
	}
	fm, _, err := parseSkillFile(assistantSkillPath())
	if err != nil {
		t.Fatalf("%v\n%s", err, got)
	}
	if len(fm.Contacts) != 2 || fm.Contacts["slack"].Governance != "human" || len(fm.Contacts["slack"].Allowlist) != 2 {
		t.Errorf("blocks after the add: %d, slack governance %q", len(fm.Contacts), fm.Contacts["slack"].Governance)
	}
}

func TestAssistantKnownChannelIsReusedNotTheFirstByName(t *testing.T) {
	setupWorkspace(t)
	for _, ch := range []string{"slack", "discord"} {
		if _, _, _, err := ensureMultiCh(t, multiChArgs(ch)); err != nil {
			t.Fatal(err)
		}
	}
	before := readProfile(t)
	channel, owner, created, err := ensureMultiCh(t, multiChArgs("slack"))
	if err != nil || channel != "slack" || owner != "U0FAKEOWNER" || created {
		t.Errorf("--channel slack: channel %q owner %q created %v err %v, want slack and its owner", channel, owner, created, err)
	}
	if channel, _, _, err = ensureMultiCh(t, nil); err != nil || channel != "discord" {
		t.Errorf("no --channel: %q err %v, want the first by name, as before", channel, err)
	}
	if readProfile(t) != before {
		t.Error("a re-run for a channel the profile has rewrote the file")
	}
}

func TestAssistantChannelNotAddedIsAnError(t *testing.T) {
	for name, content := range map[string]string{
		"no frontmatter": "only a prompt\n",
		"bad yaml":       "---\nname: [\n---\nx\n",
		"flow contacts":  "---\nname: assistant\ncontacts: {slack: {governance: ai}}\n---\nx\n",
	} {
		t.Run(name, func(t *testing.T) {
			setupWorkspace(t)
			writeProfile(t, content)
			if _, _, _, err := ensureMultiCh(t, multiChArgs("discord")); err == nil {
				t.Error("no error: the caller would report a channel that never starts")
			}
			if readProfile(t) != content {
				t.Error("the file changed")
			}
		})
	}
}

// MC-1 (13247): the preset lookup ignores case, so the check for a channel the
// profile already has must too.
func TestAssistantKnownChannelIgnoresCase(t *testing.T) {
	setupWorkspace(t)
	if _, _, _, err := ensureMultiCh(t, multiChArgs("slack")); err != nil {
		t.Fatal(err)
	}
	before := readProfile(t)
	channel, owner, _, err := ensureMultiCh(t, []string{"--channel", "Slack"})
	if err != nil {
		t.Fatalf("--channel Slack on a slack profile: %v", err)
	}
	if channel != "slack" || owner != "U0FAKEOWNER" {
		t.Errorf("got channel %q owner %q", channel, owner)
	}
	if readProfile(t) != before {
		t.Error("the profile was rewritten")
	}
}

// MC-3 (13247): an added channel inherits the profile's auto_approve, so the
// run says when tool calls from it will not ask.
func TestAssistantAddedChannelSaysAutoApprove(t *testing.T) {
	const note = "without asking"
	for _, tc := range []struct {
		value string
		want  bool
	}{{"true", true}, {"false", false}} {
		t.Run(tc.value, func(t *testing.T) {
			setupWorkspace(t)
			if _, _, _, err := ensureMultiCh(t, multiChArgs("slack")); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(readProfile(t), "\n")
			kept := []string{lines[0], "auto_approve: " + tc.value}
			for _, l := range lines[1:] {
				if !strings.HasPrefix(l, "auto_approve:") {
					kept = append(kept, l)
				}
			}
			writeProfile(t, strings.Join(kept, "\n"))
			var err error
			out := captureStdout(t, func() {
				_, _, _, _, err = ensureAssistantProfile(config.Load(), multiChArgs("discord"), nil, false, "anthropic", "", nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(out, note); got != tc.want {
				t.Errorf("auto_approve %s: note printed = %v, want %v\n%s", tc.value, got, tc.want, masked(out))
			}
		})
	}
}
