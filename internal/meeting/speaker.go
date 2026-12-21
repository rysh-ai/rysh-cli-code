// SPDX-License-Identifier: Apache-2.0

package meeting

// B8-LIVE (design 040, rysh-0.2.30): a scripted participant for a recorded
// live acceptance. One Recall bot ("Acceptance speaker") joins the meeting,
// speaks a fixed wake line through Recall output audio, listens, leaves, and
// reads its own transcript back: a line from the assistant's bot proves a
// remote participant heard the reply. It runs nothing and needs no tunnel.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
)

// SpeakerBotName is the roster name of the scripted participant. It carries
// no botNameMarker, so the assistant treats it as a person, not a bot.
const SpeakerBotName = "Acceptance speaker"

const (
	speakerAudioMax       = 1 << 20
	speakerPoll           = 2 * time.Second
	speakerRetentionHours = 1 // long enough to read the transcript back; deleted after
	speakerTranscriptMax  = 4 << 20
)

// SpeakerConfig is one scripted-participant run.
type SpeakerConfig struct {
	URL      string        // meeting join link (MeetingPlatform must accept it)
	Region   string        // Recall region the key belongs to
	Audio    []byte        // MP3 of the wake line
	Plays    int           // extra plays after the first (automatic) one, 0..3
	Interval time.Duration // between plays
	Admit    time.Duration // how long to wait in the lobby
	Listen   time.Duration // after the last play, before leaving
	Expect   string        // a transcript speaker containing this heard the reply
	Check    []string      // other Recall bot ids whose end state is reported
}

// SpeakerLine is one transcript line.
type SpeakerLine struct {
	Speaker string `json:"speaker"`
	Text    string `json:"text"`
}

// SpeakerResult is what the run saw; it is written as the acceptance record.
type SpeakerResult struct {
	BotID        string            `json:"bot_id"`
	Admitted     bool              `json:"admitted"`
	Played       int               `json:"played"`
	Left         bool              `json:"left"`
	Heard        bool              `json:"heard"`
	Transcript   []SpeakerLine     `json:"transcript"`
	MediaDeleted bool              `json:"media_deleted"`
	Checked      map[string]string `json:"checked,omitempty"` // bot id -> last Recall status code
	Notes        []string          `json:"notes,omitempty"`
}

// speakerDeps are the seams a test replaces.
type speakerDeps struct {
	base     string       // Recall API base; "https://<region>.recall.ai/api/v1" when empty
	http     *http.Client // Recall API and transcript download
	sleep    func(context.Context, time.Duration) error
	download func(host string) bool // transcript download host allowed
}

// NewMP3Speech is the MP3 synthesizer the Recall bot speaks with.
func NewMP3Speech(provider, key string) Synthesize { return newSpeech(provider, key) }

// RunSpeaker runs one scripted participant. key is the Recall API key.
func RunSpeaker(ctx context.Context, cfg SpeakerConfig, key string) (SpeakerResult, error) {
	return runSpeaker(ctx, cfg, key, speakerDeps{})
}

// validateSpeaker refuses a config before any Recall call.
func validateSpeaker(cfg SpeakerConfig) error {
	if _, err := MeetingPlatform(cfg.URL); err != nil {
		return err
	}
	if !speakerRegions[cfg.Region] {
		return errors.New("unsupported Recall region")
	}
	switch {
	case len(cfg.Audio) == 0 || len(cfg.Audio) > speakerAudioMax:
		return errors.New("the wake line audio must be 1 byte to 1 MiB")
	case cfg.Plays < 0 || cfg.Plays > 3:
		return errors.New("--plays must be 0–3")
	case cfg.Interval < 5*time.Second || cfg.Interval > 5*time.Minute:
		return errors.New("--interval must be 5s–5m")
	case cfg.Admit <= 0 || cfg.Admit > 10*time.Minute:
		return errors.New("--admit must be up to 10m")
	case cfg.Listen < 0 || cfg.Listen > 10*time.Minute:
		return errors.New("--listen must be up to 10m")
	case strings.TrimSpace(cfg.Expect) == "":
		return errors.New("--expect must name part of the assistant's bot name")
	}
	for _, id := range cfg.Check {
		if !validBotID(id) {
			return fmt.Errorf("--check %q is not a Recall bot id", id)
		}
	}
	return nil
}

func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// speakerRegions are the Recall regions the speaker accepts.
var speakerRegions = map[string]bool{"us-west-2": true, "us-east-1": true, "eu-central-1": true, "ap-northeast-1": true}

// recallHost is the default transcript download rule: Recall's own hosts and,
// by exact name, its regional transcript buckets on S3 (the link Recall hands
// out, seen live for eu-central-1 on 2026-12-10). No other S3 host.
func recallHost(host string) bool {
	if host == "recall.ai" || strings.HasSuffix(host, ".recall.ai") {
		return true
	}
	region, ok := strings.CutSuffix(host, "-recallai-production-bot-data.s3.amazonaws.com")
	return ok && speakerRegions[region]
}

// speakerState is what a status read returns about a bot.
type speakerState struct {
	code       string
	transcript string // download URL, "" until Recall has one
}

func speakerStatus(ctx context.Context, rc recallClient, id string) (speakerState, error) {
	var r struct {
		Status []struct {
			Code string `json:"code"`
		} `json:"status_changes"`
		Recordings []struct {
			Media struct {
				Transcript *struct {
					Data struct {
						URL string `json:"download_url"`
					} `json:"data"`
				} `json:"transcript"`
			} `json:"media_shortcuts"`
		} `json:"recordings"`
	}
	if err := rc.call(ctx, "GET", "/bot/"+id+"/", nil, &r); err != nil {
		return speakerState{}, err
	}
	var st speakerState
	if n := len(r.Status); n > 0 {
		st.code = r.Status[n-1].Code
	}
	for _, rec := range r.Recordings {
		if rec.Media.Transcript != nil && rec.Media.Transcript.Data.URL != "" {
			st.transcript = rec.Media.Transcript.Data.URL
		}
	}
	return st, nil
}

func botEndedCode(code string) bool { return code == "done" || code == "fatal" || code == "call_ended" }

func runSpeaker(ctx context.Context, cfg SpeakerConfig, key string, d speakerDeps) (SpeakerResult, error) {
	var res SpeakerResult
	if err := validateSpeaker(cfg); err != nil {
		return res, err
	}
	if d.base == "" {
		d.base = "https://" + cfg.Region + ".recall.ai/api/v1"
	}
	if d.http == nil {
		d.http = newHTTPClient()
	}
	if d.sleep == nil {
		d.sleep = sleepFor
	}
	// The default download rule also demands HTTPS; a test that replaces the
	// rule serves the transcript over its own plain listener.
	httpsOnly := d.download == nil
	if d.download == nil {
		d.download = recallHost
	}
	note := func(f string, a ...any) { res.Notes = append(res.Notes, fmt.Sprintf(f, a...)) }
	rc := recallClient{base: d.base, key: key, http: d.http}
	b64 := base64.StdEncoding.EncodeToString(cfg.Audio)
	lifetime := time.Duration(cfg.Plays)*cfg.Interval + cfg.Listen + 2*time.Minute
	payload := map[string]any{
		"meeting_url": cfg.URL, "bot_name": SpeakerBotName,
		"recording_config": map[string]any{
			"retention":  map[string]any{"type": "timed", "hours": speakerRetentionHours},
			"transcript": map[string]any{"provider": map[string]any{"recallai_streaming": map[string]any{"mode": "prioritize_low_latency", "language_code": "en"}}},
		},
		// The wake line plays once on admission; output_audio repeats it.
		"automatic_audio_output": map[string]any{"in_call_recording": map[string]any{"data": map[string]any{"kind": "mp3", "b64_data": b64}}},
		"automatic_leave": map[string]any{
			"waiting_room_timeout": int(cfg.Admit / time.Second), "noone_joined_timeout": 300,
			"everyone_left_timeout":     map[string]any{"timeout": 30, "activate_after": 1},
			"in_call_recording_timeout": int(lifetime / time.Second),
		},
	}
	// Never retry this POST: an ambiguous response may already have created a bot.
	var created struct {
		ID string `json:"id"`
	}
	err := rc.call(ctx, "POST", "/bot/", payload, &created)
	var rejected recallRejected
	if errors.As(err, &rejected) {
		return res, fmt.Errorf("meeting speaker: %s; no bot was created", rejected.Error())
	}
	if err != nil || !validBotID(created.ID) {
		return res, errors.New("meeting speaker: Recall create not confirmed; check the Recall dashboard for an orphan bot (the POST is never retried)")
	}
	res.BotID = created.ID
	id := created.ID

	// Lobby: wait for the host to admit the bot.
	ended := false
	for waited := time.Duration(0); ; waited += speakerPoll {
		st, err := speakerStatus(ctx, rc, id)
		if err == nil && st.code == "in_call_recording" {
			res.Admitted = true
			break
		}
		if err == nil && botEndedCode(st.code) {
			ended = true
			note("bot ended before admission (%s)", st.code)
			break
		}
		if waited >= cfg.Admit {
			note("not admitted within %s", cfg.Admit)
			break
		}
		if d.sleep(ctx, speakerPoll) != nil {
			note("interrupted while waiting for admission")
			break
		}
	}

	if res.Admitted {
		res.Played = 1 // automatic_audio_output on admission
		for i := 0; i < cfg.Plays; i++ {
			if d.sleep(ctx, cfg.Interval) != nil {
				note("interrupted before play %d", res.Played+1)
				break
			}
			if err := rc.call(ctx, "POST", "/bot/"+id+"/output_audio/", map[string]any{"kind": "mp3", "b64_data": b64}, nil); err != nil {
				note("play %d failed: %v", res.Played+1, err)
				break
			}
			res.Played++
		}
		if ctx.Err() == nil {
			_ = d.sleep(ctx, cfg.Listen)
		}
	}

	// Leave on a fresh context so an interrupt still removes the bot.
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	if !ended {
		err := rc.call(lctx, "POST", "/bot/"+id+"/leave_call/", nil, nil)
		if errors.As(err, &rejected) {
			if st, serr := speakerStatus(lctx, rc, id); serr == nil && botEndedCode(st.code) {
				err = nil
			}
		}
		if err != nil {
			note("leave failed: %v; remove the bot %s in the Recall dashboard", err, id)
		} else {
			res.Left = true
		}
	}

	if res.Admitted {
		readTranscript(lctx, rc, d, httpsOnly, id, cfg, &res, note)
	}

	if len(cfg.Check) > 0 {
		res.Checked = map[string]string{}
		for _, other := range cfg.Check {
			st, err := speakerStatus(lctx, rc, other)
			switch {
			case err != nil:
				res.Checked[other] = "unknown"
			case st.code == "":
				res.Checked[other] = "none"
			default:
				res.Checked[other] = st.code
			}
		}
	}
	return res, nil
}

// readTranscript waits for the bot's transcript, downloads it without the
// Recall key, then deletes the bot's media. A refused host keeps the media
// (timed retention) so it can be read later.
func readTranscript(ctx context.Context, rc recallClient, d speakerDeps, httpsOnly bool, id string, cfg SpeakerConfig, res *SpeakerResult, note func(string, ...any)) {
	var link string
	for i := 0; i < 30; i++ {
		if st, err := speakerStatus(ctx, rc, id); err == nil && botEndedCode(st.code) && st.transcript != "" {
			link = st.transcript
			break
		}
		if d.sleep(ctx, speakerPoll) != nil {
			break
		}
	}
	if link == "" {
		note("no transcript from Recall; media kept (%d h retention)", speakerRetentionHours)
		return
	}
	u, err := url.Parse(link)
	if err != nil || u.User != nil || (httpsOnly && u.Scheme != "https") || !d.download(u.Hostname()) {
		host := ""
		if u != nil {
			host = u.Hostname()
		}
		note("transcript download host %s not allowed; media kept (%d h retention) for a later read", host, speakerRetentionHours)
		return
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		note("transcript request invalid")
		return
	}
	resp, err := d.http.Do(req) // no Authorization: the link carries its own grant
	if err != nil {
		note("transcript download failed; media kept")
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, speakerTranscriptMax))
	if err != nil || resp.StatusCode != 200 {
		note("transcript download failed (HTTP %d); media kept", resp.StatusCode)
		return
	}
	var parts []struct {
		Participant struct {
			Name string `json:"name"`
		} `json:"participant"`
		Words []struct {
			Text string `json:"text"`
		} `json:"words"`
	}
	if err := json.NewDecoder(bytes.NewReader(body)).Decode(&parts); err != nil {
		note("transcript not in the expected shape; media kept")
		return
	}
	for _, p := range parts {
		words := make([]string, 0, len(p.Words))
		for _, w := range p.Words {
			words = append(words, w.Text)
		}
		line := SpeakerLine{Speaker: printable(p.Participant.Name), Text: printable(strings.Join(words, " "))}
		res.Transcript = append(res.Transcript, line)
		if line.Speaker != SpeakerBotName && strings.Contains(line.Speaker, cfg.Expect) && line.Text != "" {
			res.Heard = true
		}
	}
	if err := rc.call(ctx, "POST", "/bot/"+id+"/delete_media/", nil, nil); err != nil {
		note("delete_media failed: %v; media expires after %d h", err, speakerRetentionHours)
		return
	}
	res.MediaDeleted = true
}

// printable drops control characters (C0, DEL and C1) from provider text.
func printable(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s))
}
