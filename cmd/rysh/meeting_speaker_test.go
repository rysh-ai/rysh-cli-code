// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/meeting"
)

const speakerURL = "https://meet.google.com/abc-defg-hij"

func TestSpeakerArgs_Parses(t *testing.T) {
	o, err := parseSpeakerArgs([]string{speakerURL, "--region", "eu-central-1", "--out", "/tmp/acc",
		"--plays", "1", "--interval", "40s", "--admit", "4m", "--listen", "2m",
		"--check", "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee", "--session", "s1"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	c := o.cfg
	if c.URL != speakerURL || c.Region != "eu-central-1" || c.Plays != 1 || c.Interval != 40*time.Second ||
		c.Admit != 4*time.Minute || c.Listen != 2*time.Minute || len(c.Check) != 1 || o.out != "/tmp/acc" || o.sess != "s1" {
		t.Errorf("options = %+v", o)
	}
	// Defaults: the acceptance line, OpenAI speech, the assistant's bot-name marker.
	if o.say != "hey rysh, what is on the menu" || o.tts != meeting.ProviderOpenAI || c.Expect != " — say hey " {
		t.Errorf("defaults: say %q tts %q expect %q", o.say, o.tts, c.Expect)
	}
	d, err := parseSpeakerArgs([]string{speakerURL, "--region", "us-west-2", "--out", "/tmp/acc"})
	if err != nil {
		t.Fatalf("parse defaults: %v", err)
	}
	if d.cfg.Plays != 2 || d.cfg.Interval != 45*time.Second || d.cfg.Admit != 5*time.Minute || d.cfg.Listen != 90*time.Second {
		t.Errorf("default timing = %+v", d.cfg)
	}
}

func TestSpeakerArgs_Refusals(t *testing.T) {
	base := []string{speakerURL, "--region", "eu-central-1", "--out", "/tmp/acc"}
	for name, args := range map[string][]string{
		"no url":          {"--region", "eu-central-1", "--out", "/tmp/acc"},
		"no region":       {speakerURL, "--out", "/tmp/acc"},
		"no out":          {speakerURL, "--region", "eu-central-1"},
		"relative out":    {speakerURL, "--region", "eu-central-1", "--out", "acc"},
		"bad plays":       append(append([]string{}, base...), "--plays", "x"),
		"bad interval":    append(append([]string{}, base...), "--interval", "soon"),
		"empty say":       append(append([]string{}, base...), "--say", " "),
		"long say":        append(append([]string{}, base...), "--say", strings.Repeat("a", 201)),
		"bad tts":         append(append([]string{}, base...), "--tts", "robot"),
		"two urls":        append(append([]string{}, base...), "https://meet.google.com/xyz-abcd-efg"),
		"unknown flag":    append(append([]string{}, base...), "--force"),
		"key in argument": append(append([]string{}, base...), "--key", "Token x"),
	} {
		if _, err := parseSpeakerArgs(args); err == nil || strings.Contains(err.Error(), "not built yet") {
			t.Errorf("%s: err = %v; want a refusal", name, err)
		}
	}
}

func TestSpeakerExitCode(t *testing.T) {
	for _, tc := range []struct {
		res  meeting.SpeakerResult
		want int
	}{
		{meeting.SpeakerResult{Admitted: true, Heard: true}, 0},
		{meeting.SpeakerResult{Admitted: false}, 3},
		{meeting.SpeakerResult{Admitted: true, Heard: false}, 4},
	} {
		if got := speakerExitCode(tc.res); got != tc.want {
			t.Errorf("speakerExitCode(%+v) = %d; want %d", tc.res, got, tc.want)
		}
	}
}
