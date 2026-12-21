// SPDX-License-Identifier: Apache-2.0

package main

// rysh meeting spike-recall-speaker — B8-LIVE dev harness (design 040). A
// scripted participant for a recorded live acceptance: one Recall bot joins
// the meeting, says the wake line, listens, leaves and reads its transcript
// back. Runs in this process; needs RECALL_API_KEY and the --tts provider's key.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/meeting"
)

const spikeRecallSpeakerUsage = `rysh meeting spike-recall-speaker MEETING_URL --region eu-central-1 --out DIR
       [--say "hey rysh, what is on the menu"] [--tts openai|deepgram|elevenlabs]
       [--plays 2] [--interval 45s] [--admit 5m] [--listen 90s]
       [--expect " — say hey "] [--check BOT_ID,...] [--session NAME]

Dev harness (B8-LIVE): one Recall bot named "Acceptance speaker" joins the
meeting (the host admits it), says --say once on admission and --plays more
times, --interval apart, listens for --listen, leaves, then reads its own
transcript back and deletes its Recall media. A transcript line from a speaker
whose name contains --expect (the assistant's bot) means a remote participant
heard the reply. --check reports the last Recall state of other bots (the
assistant's, after its Leave: no orphan). Writes DIR/speaker.json.
Exit 0 heard, 3 not admitted, 4 nothing heard, 1 error.
Keys by name from the environment or the session secret files: RECALL_API_KEY
and the --tts provider's key (default openai: OPENAI_API_KEY).
`

type speakerOptions struct {
	cfg  meeting.SpeakerConfig
	say  string
	tts  string
	out  string
	sess string
}

func parseSpeakerArgs(args []string) (speakerOptions, error) {
	o := speakerOptions{say: "hey rysh, what is on the menu", tts: meeting.ProviderOpenAI}
	o.cfg = meeting.SpeakerConfig{Plays: 2, Interval: 45 * time.Second, Admit: 5 * time.Minute, Listen: 90 * time.Second, Expect: " — say hey "}
	rest, region := extractStringFlag(args, "--region")
	rest, out := extractStringFlag(rest, "--out")
	rest, say := extractStringFlag(rest, "--say")
	rest, tts := extractStringFlag(rest, "--tts")
	rest, plays := extractStringFlag(rest, "--plays")
	rest, interval := extractStringFlag(rest, "--interval")
	rest, admit := extractStringFlag(rest, "--admit")
	rest, listen := extractStringFlag(rest, "--listen")
	rest, expect := extractStringFlag(rest, "--expect")
	rest, check := extractStringFlag(rest, "--check")
	rest, o.sess = extractStringFlag(rest, "--session")
	if len(rest) != 1 || strings.HasPrefix(rest[0], "-") {
		return o, errors.New("spike-recall-speaker takes one MEETING_URL and the flags above")
	}
	o.cfg.URL = rest[0]
	if region == "" {
		return o, errors.New("--region is required (the Recall region the key belongs to)")
	}
	o.cfg.Region = region
	if out == "" || !filepath.IsAbs(out) {
		return o, errors.New("--out must be an absolute folder for speaker.json")
	}
	o.out = out
	if say != "" {
		o.say = strings.TrimSpace(say)
		if o.say == "" || len(o.say) > 200 {
			return o, errors.New("--say must be 1–200 characters")
		}
	}
	if tts != "" {
		if !meeting.ValidTTS(tts) {
			return o, errors.New("--tts must be deepgram, elevenlabs or openai")
		}
		o.tts = tts
	}
	if plays != "" {
		n, err := strconv.Atoi(plays)
		if err != nil {
			return o, errors.New("--plays must be a number")
		}
		o.cfg.Plays = n
	}
	for _, f := range []struct {
		name, v string
		into    *time.Duration
	}{{"--interval", interval, &o.cfg.Interval}, {"--admit", admit, &o.cfg.Admit}, {"--listen", listen, &o.cfg.Listen}} {
		if f.v == "" {
			continue
		}
		d, err := time.ParseDuration(f.v)
		if err != nil {
			return o, fmt.Errorf("%s must be a duration such as 45s or 5m", f.name)
		}
		*f.into = d
	}
	if expect != "" {
		o.cfg.Expect = expect
	}
	if check != "" {
		for _, id := range strings.Split(check, ",") {
			o.cfg.Check = append(o.cfg.Check, strings.TrimSpace(id))
		}
	}
	return o, nil
}

// speakerExitCode maps a finished run to the harness exit code.
func speakerExitCode(res meeting.SpeakerResult) int {
	switch {
	case !res.Admitted:
		return 3
	case !res.Heard:
		return 4
	}
	return 0
}

// speakerRecord is DIR/speaker.json: the run's result and its UTC times.
type speakerRecord struct {
	Started  string                `json:"started"`
	Ended    string                `json:"ended"`
	Say      string                `json:"say"`
	TTS      string                `json:"tts"`
	Region   string                `json:"region"`
	Error    string                `json:"error,omitempty"`
	ExitCode int                   `json:"exit_code"`
	Result   meeting.SpeakerResult `json:"result"`
}

func runMeetingSpeaker(cfg config.Config, args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(spikeRecallSpeakerUsage)
		return 0
	}
	o, err := parseSpeakerArgs(args)
	if err != nil {
		fmt.Fprint(os.Stderr, spikeRecallSpeakerUsage)
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	sess := firstNonEmpty(o.sess, os.Getenv("RYSH_SESSION"), cfg.SessionName)
	recallKey := spikeSecret(sess, "RECALL_API_KEY")
	speechKey := spikeSecret(sess, meeting.SpeechKeyName(o.tts))
	if recallKey == "" || speechKey == "" {
		fmt.Fprintln(os.Stderr, "error: set RECALL_API_KEY and "+meeting.SpeechKeyName(o.tts)+" (env or session secrets)")
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	rec := speakerRecord{Started: time.Now().UTC().Format(time.RFC3339), Say: o.say, TTS: o.tts, Region: o.cfg.Region}
	audio, err := meeting.NewMP3Speech(o.tts, speechKey)(ctx, o.say)
	var res meeting.SpeakerResult
	if err == nil {
		o.cfg.Audio = audio
		res, err = meeting.RunSpeaker(ctx, o.cfg, recallKey)
	}
	rec.Result = res
	rec.ExitCode = speakerExitCode(res)
	if err != nil {
		rec.Error = err.Error()
		rec.ExitCode = 1
	}
	rec.Ended = time.Now().UTC().Format(time.RFC3339)
	if werr := writeSpeakerRecord(o.out, rec); werr != nil {
		fmt.Fprintln(os.Stderr, "error: write record:", werr)
		if rec.ExitCode == 0 {
			rec.ExitCode = 1
		}
	}
	fmt.Printf("bot %s admitted=%v played=%d left=%v heard=%v media_deleted=%v checked=%v\n",
		res.BotID, res.Admitted, res.Played, res.Left, res.Heard, res.MediaDeleted, res.Checked)
	for _, l := range res.Transcript {
		fmt.Printf("  %s: %s\n", l.Speaker, l.Text)
	}
	for _, n := range res.Notes {
		fmt.Println("note:", n)
	}
	if rec.Error != "" {
		fmt.Fprintln(os.Stderr, "error:", rec.Error)
	}
	fmt.Printf("record %s (exit %d)\n", filepath.Join(o.out, "speaker.json"), rec.ExitCode)
	return rec.ExitCode
}

func writeSpeakerRecord(dir string, rec speakerRecord) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	// The record holds the meeting transcript: private, also over an older file.
	f, err := os.OpenFile(filepath.Join(dir, "speaker.json"), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
