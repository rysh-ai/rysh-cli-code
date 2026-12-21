// SPDX-License-Identifier: Apache-2.0

package main

// ASSIST-ONBOARD channels half (sprint 0.2.30, plan out/rysh-assistant-plan-2026-12.md
// 2b): the hosted run's test route calls `rysh assistant test --channel <c>`
// inside the sandbox, so the stored secret never leaves it.
//   T1 one JSON line {ok, channel, identity, error}; ok only on PASS; no value;
//   T2 a rejected token: ok false, the error names ${NAME}, never the value;
//   T3 fails closed: no profile, a channel the profile lacks, an unresolved
//      ${NAME}, or an adapter with no non-binding check is ok false, and only
//      a resolvable configured channel is ever built.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	testBotValue = "xoxb-111-SYNTHETICBOTVALUE"
	testAppValue = "xapp-1-SYNTHETICAPPVALUE"
)

// identityStub is a ChannelAdapter that is also a channels.IdentityValidator.
type identityStub struct {
	stubAdapter
	id  channels.BotIdentity
	err error
}

func (s identityStub) Validate(ctx context.Context) error { return s.err }
func (s identityStub) ValidateIdentity(ctx context.Context) (channels.BotIdentity, error) {
	return s.id, s.err
}

func writeAssistantSlackProfile(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	p := filepath.Join(".rysh", "humanoids", "assistant", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: assistant\ncontacts:\n  slack:\n    enabled: true\n    bot_token: \"${TEST_SLACK_BOT}\"\n    app_token: \"${TEST_SLACK_APP}\"\n---\nassistant\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assistantTestDeps(adapter channels.ChannelAdapter, built *int) doctorDeps {
	d := fakeDeps()
	d.lookupRef = func(name string) (string, bool) {
		switch name {
		case "TEST_SLACK_BOT":
			return testBotValue, true
		case "TEST_SLACK_APP":
			return testAppValue, true
		}
		return "", false
	}
	d.newAdapter = func(chType string, cc msg.ChannelConfig) (channels.ChannelAdapter, error) {
		*built++
		return adapter, nil
	}
	return d
}

type assistantTestOut struct {
	OK       bool   `json:"ok"`
	Channel  string `json:"channel"`
	Identity string `json:"identity"`
	Error    string `json:"error"`
}

func runAssistantTestJSON(t *testing.T, args []string, deps doctorDeps) (assistantTestOut, string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := runAssistantTest(args, deps, &buf)
	raw := buf.String()
	var got assistantTestOut
	if lines := strings.Split(strings.TrimRight(raw, "\n"), "\n"); len(lines) != 1 || json.Unmarshal([]byte(lines[0]), &got) != nil {
		t.Fatalf("output %q: want exactly one JSON line", raw)
	}
	for _, v := range []string{testBotValue, testAppValue} {
		if strings.Contains(raw, v) {
			t.Fatalf("output carries a secret value: %q", raw)
		}
	}
	return got, raw, err
}

func TestAssistantTestPrintsOneJSONLineOnPass(t *testing.T) {
	writeAssistantSlackProfile(t)
	built := 0
	adapter := identityStub{stubAdapter: stubAdapter{typ: "slack"}, id: channels.BotIdentity{ID: "U0BOT", Username: "rysh-bot"}}
	got, _, err := runAssistantTestJSON(t, []string{"--channel", "slack"}, assistantTestDeps(adapter, &built))
	if err != nil || !got.OK || got.Channel != "slack" || got.Identity != "rysh-bot" || got.Error != "" {
		t.Fatalf("got %+v, err %v: want ok true, channel slack, identity rysh-bot, no error, nil err", got, err)
	}
}

func TestAssistantTestRejectedTokenNamesRefNotValue(t *testing.T) {
	writeAssistantSlackProfile(t)
	built := 0
	adapter := identityStub{stubAdapter: stubAdapter{typ: "slack"}, err: errors.New("auth.test failed: invalid_auth for " + testBotValue)}
	got, _, err := runAssistantTestJSON(t, []string{"--channel", "slack"}, assistantTestDeps(adapter, &built))
	if err == nil || got.OK {
		t.Fatalf("got %+v, err %v: want ok false and a non-nil err (exit 1)", got, err)
	}
	if !strings.Contains(got.Error, "${TEST_SLACK_BOT}") {
		t.Fatalf("error %q: want the ${NAME} in place of the value", got.Error)
	}
}

func TestAssistantTestFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		args      []string
		adapter   channels.ChannelAdapter
		noProfile bool
		unresolve bool
		wantBuilt int
	}{
		{name: "no profile", args: []string{"--channel", "slack"}, adapter: identityStub{stubAdapter: stubAdapter{typ: "slack"}}, noProfile: true},
		{name: "channel not in profile", args: []string{"--channel", "email"}, adapter: identityStub{stubAdapter: stubAdapter{typ: "email"}}},
		{name: "unresolved ref", args: []string{"--channel", "slack"}, adapter: identityStub{stubAdapter: stubAdapter{typ: "slack"}}, unresolve: true},
		{name: "no non-binding check", args: []string{"--channel", "slack"}, adapter: stubAdapter{typ: "slack"}, wantBuilt: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noProfile {
				t.Chdir(t.TempDir())
			} else {
				writeAssistantSlackProfile(t)
			}
			built := 0
			deps := assistantTestDeps(tc.adapter, &built)
			if tc.unresolve {
				deps.lookupRef = func(string) (string, bool) { return "", false }
			}
			got, _, err := runAssistantTestJSON(t, tc.args, deps)
			if err == nil || got.OK || got.Error == "" {
				t.Fatalf("got %+v, err %v: want ok false with an error, and a non-nil err", got, err)
			}
			if built != tc.wantBuilt {
				t.Fatalf("adapter built %d time(s), want %d", built, tc.wantBuilt)
			}
		})
	}
}

func TestAssistantTestNeedsChannelFlag(t *testing.T) {
	writeAssistantSlackProfile(t)
	built := 0
	var buf bytes.Buffer
	if err := runAssistantTest(nil, assistantTestDeps(stubAdapter{typ: "slack"}, &built), &buf); err == nil {
		t.Fatal("no --channel: want an error")
	}
	if built != 0 {
		t.Fatalf("adapter built %d time(s) without --channel", built)
	}
}
