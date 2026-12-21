// SPDX-License-Identifier: Apache-2.0

package meeting

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	speakerBotID = "11111111-2222-3333-4444-555555555555"
	checkBotID   = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	speakerKey   = "Token test-key"
)

// speakerRecall is Recall's API for one speaker bot: it is admitted after
// admitAfter status reads (never when admitAfter < 0) and serves a
// transcript at /dl/t.json once the bot has left.
type speakerRecall struct {
	t          *testing.T
	mu         sync.Mutex
	srv        *httptest.Server
	admitAfter int
	reads      int
	created    map[string]any
	audio      int
	left       bool
	deleted    bool
	downloads  int
	order      []string
	transcript string
	noAuthOn   []string // paths that carried an Authorization header and must not
}

func newSpeakerRecall(t *testing.T, admitAfter int, transcript string) *speakerRecall {
	f := &speakerRecall{t: t, admitAfter: admitAfter, transcript: transcript}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *speakerRecall) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := r.URL.Path
	if p == "/dl/t.json" {
		if r.Header.Get("Authorization") != "" {
			f.noAuthOn = append(f.noAuthOn, p)
		}
		f.downloads++
		f.order = append(f.order, "download")
		_, _ = w.Write([]byte(f.transcript))
		return
	}
	if r.Header.Get("Authorization") != speakerKey {
		w.WriteHeader(401)
		return
	}
	switch {
	case r.Method == "POST" && p == "/api/v1/bot/":
		_ = json.NewDecoder(r.Body).Decode(&f.created)
		f.order = append(f.order, "create")
		_, _ = w.Write([]byte(`{"id":"` + speakerBotID + `"}`))
	case r.Method == "GET" && p == "/api/v1/bot/"+speakerBotID+"/":
		f.reads++
		codes := []string{"joining_call", "in_waiting_room"}
		if f.admitAfter >= 0 && f.reads > f.admitAfter {
			codes = append(codes, "in_call_recording")
		}
		if f.left {
			codes = append(codes, "call_ended", "done")
		}
		var sc []map[string]any
		for _, c := range codes {
			sc = append(sc, map[string]any{"code": c, "sub_code": nil})
		}
		body := map[string]any{"id": speakerBotID, "status_changes": sc}
		if f.left {
			body["recordings"] = []any{map[string]any{"media_shortcuts": map[string]any{"transcript": map[string]any{"data": map[string]any{"download_url": f.srv.URL + "/dl/t.json"}}}}}
		}
		_ = json.NewEncoder(w).Encode(body)
	case r.Method == "GET" && p == "/api/v1/bot/"+checkBotID+"/":
		_, _ = w.Write([]byte(`{"id":"` + checkBotID + `","status_changes":[{"code":"in_call_recording"},{"code":"call_ended"},{"code":"done"}]}`))
	case r.Method == "POST" && p == "/api/v1/bot/"+speakerBotID+"/output_audio/":
		var in struct {
			Kind string `json:"kind"`
			B64  string `json:"b64_data"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Kind != "mp3" || in.B64 != base64.StdEncoding.EncodeToString([]byte("MP3DATA")) {
			f.t.Errorf("output_audio = %q / %q", in.Kind, in.B64)
		}
		f.audio++
		f.order = append(f.order, "play")
	case r.Method == "POST" && p == "/api/v1/bot/"+speakerBotID+"/leave_call/":
		f.left = true
		f.order = append(f.order, "leave")
	case r.Method == "POST" && p == "/api/v1/bot/"+speakerBotID+"/delete_media/":
		f.deleted = true
		f.order = append(f.order, "delete_media")
	default:
		f.t.Errorf("unexpected %s %s", r.Method, p)
		w.WriteHeader(404)
	}
}

func (f *speakerRecall) deps(allowDownload bool) speakerDeps {
	return speakerDeps{
		base:     f.srv.URL + "/api/v1",
		http:     f.srv.Client(),
		sleep:    func(context.Context, time.Duration) error { return nil },
		download: func(string) bool { return allowDownload },
	}
}

func speakerCfg() SpeakerConfig {
	return SpeakerConfig{
		URL: "https://meet.google.com/abc-defg-hij", Region: "eu-central-1", Audio: []byte("MP3DATA"),
		Plays: 2, Interval: 30 * time.Second, Admit: 5 * time.Minute, Listen: time.Minute,
		Expect: " — say hey ", Check: []string{checkBotID},
	}
}

const heardTranscript = `[
 {"participant":{"name":"Acceptance speaker"},"words":[{"text":"Hey"},{"text":"rysh,"},{"text":"what is on the menu?"}]},
 {"participant":{"name":"Acme AI assistant — say hey rysh"},"words":[{"text":"Today"},{"text":"we have soup."}]}
]`

func TestSpeakerAdmittedPlaysLeavesAndHearsReply(t *testing.T) {
	f := newSpeakerRecall(t, 2, heardTranscript)
	res, err := runSpeaker(context.Background(), speakerCfg(), speakerKey, f.deps(true))
	if err != nil {
		t.Fatalf("runSpeaker: %v", err)
	}
	// The bot: our name, the meeting, the wake line as automatic audio, a
	// transcript kept long enough to read back, no output webpage.
	if f.created["bot_name"] != SpeakerBotName || f.created["meeting_url"] != "https://meet.google.com/abc-defg-hij" {
		t.Errorf("create = %v", f.created)
	}
	if _, ok := f.created["output_media"]; ok {
		t.Errorf("speaker bot must not have an output webpage: %v", f.created["output_media"])
	}
	auto, _ := json.Marshal(f.created["automatic_audio_output"])
	if !strings.Contains(string(auto), base64.StdEncoding.EncodeToString([]byte("MP3DATA"))) || !strings.Contains(string(auto), `"mp3"`) {
		t.Errorf("automatic_audio_output = %s", auto)
	}
	rc, _ := f.created["recording_config"].(map[string]any)
	if rc == nil || rc["retention"] == nil || rc["transcript"] == nil {
		t.Errorf("recording_config = %v; want a transcript and a timed retention", rc)
	}
	if res.BotID != speakerBotID || !res.Admitted || !res.Left || !res.Heard || !res.MediaDeleted {
		t.Errorf("result = %+v", res)
	}
	if res.Played != 3 || f.audio != 2 {
		t.Errorf("played %d (output_audio calls %d); want 1 automatic + 2", res.Played, f.audio)
	}
	if len(res.Transcript) != 2 || res.Transcript[1].Speaker != "Acme AI assistant — say hey rysh" || res.Transcript[1].Text != "Today we have soup." {
		t.Errorf("transcript = %+v", res.Transcript)
	}
	if res.Checked[checkBotID] != "done" {
		t.Errorf("checked = %v", res.Checked)
	}
	if len(f.noAuthOn) != 0 {
		t.Errorf("the Recall key went to the download URL: %v", f.noAuthOn)
	}
	want := "create play play leave download delete_media"
	if got := strings.Join(f.order, " "); got != want {
		t.Errorf("order = %q; want %q", got, want)
	}
}

func TestSpeakerNotAdmittedLeavesWithoutPlaying(t *testing.T) {
	f := newSpeakerRecall(t, -1, heardTranscript)
	cfg := speakerCfg()
	cfg.Admit = 10 * time.Second
	res, err := runSpeaker(context.Background(), cfg, speakerKey, f.deps(true))
	if err != nil {
		t.Fatalf("runSpeaker: %v", err)
	}
	if res.Admitted || res.Played != 0 || f.audio != 0 || !res.Left || res.Heard {
		t.Errorf("result = %+v (output_audio %d)", res, f.audio)
	}
	if len(res.Notes) == 0 || !strings.Contains(strings.Join(res.Notes, " "), "not admitted") {
		t.Errorf("notes = %v", res.Notes)
	}
}

func TestSpeakerKeepsMediaWhenDownloadHostRefused(t *testing.T) {
	f := newSpeakerRecall(t, 0, heardTranscript)
	res, err := runSpeaker(context.Background(), speakerCfg(), speakerKey, f.deps(false))
	if err != nil {
		t.Fatalf("runSpeaker: %v", err)
	}
	if f.downloads != 0 || res.MediaDeleted || f.deleted || res.Heard {
		t.Errorf("downloads %d deleted %v result %+v", f.downloads, f.deleted, res)
	}
	if !strings.Contains(strings.Join(res.Notes, " "), "127.0.0.1") {
		t.Errorf("notes must name the refused host: %v", res.Notes)
	}
}

func TestSpeakerNotHeardWhenOnlyItselfSpoke(t *testing.T) {
	f := newSpeakerRecall(t, 0, `[{"participant":{"name":"Acceptance speaker"},"words":[{"text":"Hey rysh"}]}]`)
	res, err := runSpeaker(context.Background(), speakerCfg(), speakerKey, f.deps(true))
	if err != nil {
		t.Fatalf("runSpeaker: %v", err)
	}
	if res.Heard || !res.MediaDeleted || len(res.Transcript) != 1 {
		t.Errorf("result = %+v", res)
	}
}

func TestValidateSpeakerRefusals(t *testing.T) {
	if err := validateSpeaker(speakerCfg()); err != nil {
		t.Fatalf("good config refused: %v", err)
	}
	for name, mut := range map[string]func(*SpeakerConfig){
		"not a meeting link": func(c *SpeakerConfig) { c.URL = "https://example.com/x" },
		"unknown region":     func(c *SpeakerConfig) { c.Region = "mars-1" },
		"no audio":           func(c *SpeakerConfig) { c.Audio = nil },
		"audio too large":    func(c *SpeakerConfig) { c.Audio = make([]byte, 2<<20) },
		"too many plays":     func(c *SpeakerConfig) { c.Plays = 4 },
		"negative plays":     func(c *SpeakerConfig) { c.Plays = -1 },
		"interval too short": func(c *SpeakerConfig) { c.Interval = time.Second },
		"admit zero":         func(c *SpeakerConfig) { c.Admit = 0 },
		"admit too long":     func(c *SpeakerConfig) { c.Admit = time.Hour },
		"listen too long":    func(c *SpeakerConfig) { c.Listen = time.Hour },
		"no expect":          func(c *SpeakerConfig) { c.Expect = " " },
		"check not a bot id": func(c *SpeakerConfig) { c.Check = []string{"x/../y"} },
		"empty check id":     func(c *SpeakerConfig) { c.Check = []string{""} },
	} {
		c := speakerCfg()
		mut(&c)
		if err := validateSpeaker(c); err == nil || strings.Contains(err.Error(), "not built yet") {
			t.Errorf("%s: err = %v; want a refusal", name, err)
		}
	}
}
