// SPDX-License-Identifier: Apache-2.0

package channels

// VOICE a RED (design out/voice-a-design.md):
//   V1 guard: an unsigned voice POST is refused, voice on or off;
//   V2 voice off, or a caller not on voice_callers (exact E.164), is
//      rejected; a listed caller gets <Gather input="speech">;
//   V3 a speech result becomes one InboundMessage (thread = CallSid) and the
//      text never goes out as SMS;
//   V4 the agent's reply to the call is spoken: <Say> with the text XML
//      escaped, then another <Gather>; no SMS is sent for it;
//   V5 a call past voice_max_seconds is told so and hung up; a second call at
//      once and calls past voice_calls_per_day are rejected.
//
// Security-lead 15723 (HIGH-1, caller ID is spoofable), RED:
//   P1 a listed caller is first asked for a DTMF PIN; speech before the PIN,
//      or digits on a call that was not answered, end the call; three wrong
//      PINs hang up; a listed caller with no valid PIN is rejected;
//   P2 STIR/SHAKEN attestation A never stands in for the PIN; it rides along
//      as metadata only;
//   P3 (LOW) a live call older than voice_max_seconds does not block a new
//      call.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const (
	voiceCaller = "+15550142"
	voicePIN    = "482913"
)

func voiceCfgOn() *PhoneAdapter {
	cfg := signedPhoneCfg()
	cfg.Voice = true
	cfg.VoiceCallers = []string{voiceCaller}
	cfg.VoicePINs = map[string]string{voiceCaller: voicePIN}
	return NewPhoneAdapter(cfg)
}

func digitsForm(sid, from, digits string) url.Values {
	f := callForm(sid, from)
	f.Set("Digits", digits)
	return f
}

// answerCall rings and enters the PIN; it returns the TwiML after the PIN.
func answerCall(t *testing.T, p *PhoneAdapter, sid string) string {
	t.Helper()
	if body := postSigned(p, callForm(sid, voiceCaller)).Body.String(); !strings.Contains(body, `<Gather input="dtmf"`) {
		t.Fatalf("ringing call %s: %q, want a DTMF <Gather> for the PIN", sid, body)
	}
	return postSigned(p, digitsForm(sid, voiceCaller, voicePIN)).Body.String()
}

func callForm(sid, from string) url.Values {
	return url.Values{"CallSid": {sid}, "From": {from}, "To": {"+15550100"}, "CallStatus": {"in-progress"}}
}

func speechForm(sid, from, said string) url.Values {
	f := callForm(sid, from)
	f.Set("SpeechResult", said)
	f.Set("Confidence", "0.9")
	return f
}

func TestVoiceWebhookRefusesUnsignedPost(t *testing.T) {
	t.Chdir(t.TempDir())
	p := voiceCfgOn()
	for _, f := range []url.Values{callForm("CA1", voiceCaller), speechForm("CA1", voiceCaller, "run the tests")} {
		if rec := postForm(p, f, ""); rec.Code != http.StatusForbidden {
			t.Errorf("unsigned voice post: %d, want 403", rec.Code)
		}
		if rec := postForm(p, f, "bm90LWEtc2lnbmF0dXJl"); rec.Code != http.StatusForbidden {
			t.Errorf("mis-signed voice post: %d, want 403", rec.Code)
		}
	}
	if got := drainPhone(p); len(got) != 0 {
		t.Fatalf("an unsigned call reached the humanoid (%d)", len(got))
	}
}

func TestVoiceCallFromUnlistedNumberIsRejected(t *testing.T) {
	t.Chdir(t.TempDir())
	p := voiceCfgOn()
	for _, from := range []string{"+15550199", "15550142", "+1 555 0142", ""} {
		body := postSigned(p, callForm("CA-"+from, from)).Body.String()
		if !strings.Contains(body, "<Reject/>") || strings.Contains(body, "<Gather") {
			t.Errorf("caller %q: %q, want <Reject/>", from, body)
		}
	}
	body := answerCall(t, p, "CA-ok")
	if !strings.Contains(body, `<Gather input="speech"`) || !strings.Contains(body, `action="`+testPublicURL+`"`) {
		t.Errorf("listed caller after the PIN: %q, want <Gather input=\"speech\"> posting back to the webhook URL", body)
	}
	if got := drainPhone(p); len(got) != 0 {
		t.Errorf("a ringing call became %d messages", len(got))
	}
}

func TestVoiceSpeechResultRoutesToPane(t *testing.T) {
	t.Chdir(t.TempDir())
	p := voiceCfgOn()
	p.voiceWait = 10 * time.Millisecond
	answerCall(t, p, "CA7")
	postSigned(p, speechForm("CA7", voiceCaller, "read me the last answer"))
	got := drainPhone(p)
	if len(got) != 1 {
		t.Fatalf("speech became %d messages, want 1", len(got))
	}
	im := got[0]
	if im.Content != "read me the last answer" || im.SenderID != voiceCaller || im.ThreadID != "CA7" ||
		im.Metadata["voice"] != "true" || im.Metadata["call_sid"] != "CA7" {
		t.Errorf("inbound = %+v", im)
	}
	// Speech from a call that was never answered (or from another number) is
	// not taken.
	postSigned(p, speechForm("CA-unknown", voiceCaller, "rm -rf"))
	postSigned(p, speechForm("CA7", "+15550199", "rm -rf"))
	if got := drainPhone(p); len(got) != 0 {
		t.Errorf("speech outside an answered call became %d messages", len(got))
	}
}

func TestVoiceReplyRendersSayTwiMLEscaped(t *testing.T) {
	t.Chdir(t.TempDir())
	var smsPosts atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		smsPosts.Add(1)
		rw.WriteHeader(http.StatusCreated)
		_, _ = rw.Write([]byte(`{"sid":"SM1","status":"queued"}`))
	}))
	defer api.Close()
	p := voiceCfgOn()
	p.baseURL = api.URL
	p.voiceWait = 10 * time.Millisecond
	p.mu.Lock()
	p.connected = true
	p.mu.Unlock()

	answerCall(t, p, "CA9")
	wait := postSigned(p, speechForm("CA9", voiceCaller, "status")).Body.String()
	if !strings.Contains(wait, "<Redirect") {
		t.Fatalf("no reply yet: %q, want a <Redirect> back to the webhook", wait)
	}
	drainPhone(p)
	reply := `Tests: 3 <failed> & "flaky" </Say><Hangup/>`
	if err := p.Send(context.Background(), OutboundMessage{RecipientID: voiceCaller, ThreadID: "CA9", Content: reply}); err != nil {
		t.Fatalf("send to the call: %v", err)
	}
	body := postSigned(p, callForm("CA9", voiceCaller)).Body.String() // Twilio follows the Redirect
	if !strings.Contains(body, "<Say>Tests: 3 &lt;failed&gt; &amp; &#34;flaky&#34; &lt;/Say&gt;&lt;Hangup/&gt;</Say>") {
		t.Errorf("spoken reply %q, want the text escaped inside one <Say>", body)
	}
	if strings.Count(body, "<Hangup/>") != 0 || !strings.Contains(body, `<Gather input="speech"`) {
		t.Errorf("after the reply: %q, want another <Gather> and no hangup", body)
	}
	if n := smsPosts.Load(); n != 0 {
		t.Errorf("the call reply also went out as %d SMS", n)
	}
}

func TestVoiceCallStopsAtMaxSeconds(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg := signedPhoneCfg()
	cfg.Voice, cfg.VoiceCallers, cfg.VoiceMaxSeconds, cfg.VoiceCallsPerDay = true, []string{voiceCaller}, 60, 2
	cfg.VoicePINs = map[string]string{voiceCaller: voicePIN}
	p := NewPhoneAdapter(cfg)
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	p.voiceWait = 10 * time.Millisecond

	answerCall(t, p, "CA1")
	// One call at a time.
	if body := postSigned(p, callForm("CA2", voiceCaller)).Body.String(); !strings.Contains(body, "<Reject/>") {
		t.Errorf("second call at once: %q, want <Reject/>", body)
	}
	now = now.Add(61 * time.Second)
	body := postSigned(p, speechForm("CA1", voiceCaller, "one more thing")).Body.String()
	if !strings.Contains(body, "<Hangup/>") || !strings.Contains(body, "<Say>") || strings.Contains(body, "<Gather") {
		t.Errorf("past max seconds: %q, want <Say> then <Hangup/>", body)
	}
	if got := drainPhone(p); len(got) != 0 {
		t.Errorf("speech past the cap became %d messages", len(got))
	}
	// The ended call frees the line; the day's cap (2) still counts it.
	postSigned(p, url.Values{"CallSid": {"CA1"}, "From": {voiceCaller}, "CallStatus": {"completed"}})
	if body := postSigned(p, callForm("CA3", voiceCaller)).Body.String(); !strings.Contains(body, "<Gather") {
		t.Errorf("second call of the day: %q, want <Gather>", body)
	}
	postSigned(p, url.Values{"CallSid": {"CA3"}, "From": {voiceCaller}, "CallStatus": {"completed"}})
	if body := postSigned(p, callForm("CA4", voiceCaller)).Body.String(); !strings.Contains(body, "<Reject/>") {
		t.Errorf("third call of the day (cap 2): %q, want <Reject/>", body)
	}
}

func TestVoicePINRequiredBeforeSpeech(t *testing.T) {
	t.Chdir(t.TempDir())
	p := voiceCfgOn()
	p.voiceWait = 10 * time.Millisecond

	// Speech before the PIN ends the call and reaches nobody.
	postSigned(p, callForm("CP1", voiceCaller))
	if body := postSigned(p, speechForm("CP1", voiceCaller, "deploy prod")).Body.String(); !strings.Contains(body, "<Hangup/>") {
		t.Errorf("speech before the PIN: %q, want <Hangup/>", body)
	}
	postSigned(p, url.Values{"CallSid": {"CP1"}, "From": {voiceCaller}, "CallStatus": {"completed"}})

	// Two wrong PINs ask again; the third hangs up and the call is over.
	postSigned(p, callForm("CP2", voiceCaller))
	for i, wrong := range []string{"000000", "482914"} {
		if body := postSigned(p, digitsForm("CP2", voiceCaller, wrong)).Body.String(); !strings.Contains(body, `<Gather input="dtmf"`) || strings.Contains(body, "speech") {
			t.Errorf("wrong PIN %d: %q, want the PIN asked again", i+1, body)
		}
	}
	if body := postSigned(p, digitsForm("CP2", voiceCaller, "123456")).Body.String(); !strings.Contains(body, "<Hangup/>") {
		t.Errorf("third wrong PIN: %q, want <Hangup/>", body)
	}
	if body := postSigned(p, digitsForm("CP2", voiceCaller, voicePIN)).Body.String(); strings.Contains(body, "speech") {
		t.Errorf("the right PIN after three wrong ones: %q, want the call over", body)
	}
	postSigned(p, speechForm("CP2", voiceCaller, "deploy prod"))
	if got := drainPhone(p); len(got) != 0 {
		t.Errorf("speech without a PIN became %d messages", len(got))
	}
	// Digits for a call that was never answered.
	if body := postSigned(p, digitsForm("CP-none", voiceCaller, voicePIN)).Body.String(); !strings.Contains(body, "<Hangup/>") {
		t.Errorf("digits for an unanswered call: %q, want <Hangup/>", body)
	}

	// A listed caller without a valid PIN is rejected.
	for name, pins := range map[string]map[string]string{
		"no pin":     nil,
		"short":      {voiceCaller: "1234"},
		"not digits": {voiceCaller: "48291x"},
		"unexpanded": {voiceCaller: "${VOICE_PIN}"},
	} {
		cfg := signedPhoneCfg()
		cfg.Voice, cfg.VoiceCallers, cfg.VoicePINs = true, []string{voiceCaller}, pins
		q := NewPhoneAdapter(cfg)
		if body := postSigned(q, callForm("CP3", voiceCaller)).Body.String(); !strings.Contains(body, "<Reject/>") {
			t.Errorf("%s: %q, want <Reject/>", name, body)
		}
	}
}

func TestVoiceStirAttestationIsNotAPIN(t *testing.T) {
	t.Chdir(t.TempDir())
	p := voiceCfgOn()
	p.voiceWait = 10 * time.Millisecond
	ring := callForm("CS1", voiceCaller)
	ring.Set("StirVerstat", "TN-Validation-Passed-A")
	if body := postSigned(p, ring).Body.String(); !strings.Contains(body, `<Gather input="dtmf"`) {
		t.Fatalf("attested call: %q, want the PIN asked all the same", body)
	}
	postSigned(p, speechForm("CS1", voiceCaller, "deploy prod"))
	if got := drainPhone(p); len(got) != 0 {
		t.Fatalf("an attested call without the PIN became %d messages", len(got))
	}
	postSigned(p, url.Values{"CallSid": {"CS1"}, "From": {voiceCaller}, "CallStatus": {"completed"}})

	ring = callForm("CS2", voiceCaller)
	ring.Set("StirVerstat", "TN-Validation-Passed-A")
	postSigned(p, ring)
	postSigned(p, digitsForm("CS2", voiceCaller, voicePIN))
	postSigned(p, speechForm("CS2", voiceCaller, "status"))
	got := drainPhone(p)
	if len(got) != 1 || got[0].Metadata["stir_verstat"] != "TN-Validation-Passed-A" {
		t.Fatalf("after the PIN: %+v, want one message carrying stir_verstat", got)
	}
}

func TestVoiceStaleLiveCallDoesNotBlock(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg := signedPhoneCfg()
	cfg.Voice, cfg.VoiceCallers, cfg.VoiceMaxSeconds = true, []string{voiceCaller}, 60
	cfg.VoicePINs = map[string]string{voiceCaller: voicePIN}
	p := NewPhoneAdapter(cfg)
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	p.now = func() time.Time { return now }
	answerCall(t, p, "CT1") // its end status never arrives
	now = now.Add(61 * time.Second)
	if body := postSigned(p, callForm("CT2", voiceCaller)).Body.String(); !strings.Contains(body, `<Gather input="dtmf"`) {
		t.Errorf("new call after a stale one: %q, want it answered", body)
	}
}

// MED-1 (15732): an adapter built from a contact config that went through
// JSON still has its PINs.
func TestVoicePINSurvivesJSON(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg := signedPhoneCfg()
	cfg.Voice, cfg.VoiceCallers = true, []string{voiceCaller}
	cfg.VoicePINs = map[string]string{voiceCaller: voicePIN}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var back msg.ChannelConfig
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	p := NewPhoneAdapter(back)
	if body := answerCall(t, p, "CJ1"); !strings.Contains(body, `<Gather input="speech"`) {
		t.Errorf("after the PIN on a JSON-restored config: %q", body)
	}
}
