// SPDX-License-Identifier: Apache-2.0

package channels

// VOICE a (sprint 0.2.30 merged; design out/voice-a-design.md): Twilio
// Programmable Voice on the phone channel. A call from an allow-listed number
// gets <Gather input="speech">; each speech result becomes an InboundMessage
// for the humanoid (thread = CallSid); the reply is spoken with <Say> and the
// loop repeats until hangup or the call cap. Nothing of a call is stored:
// no audio, no recording, no transcript.

import (
	"bytes"
	"crypto/subtle"
	"encoding/xml"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	voiceDefaultMaxSeconds = 300
	voiceMaxMaxSeconds     = 1800
	voiceDefaultPerDay     = 10
	voiceMaxRedirects      = 4
	voicePINTries          = 3
	voiceRejectLogEvery    = 10 * time.Second
	voiceSpeechMax         = 500  // runes of a speech result passed on
	voiceReplyMax          = 1000 // runes of a reply spoken
	twimlHead              = `<?xml version="1.0" encoding="UTF-8"?><Response>`
	twimlTail              = `</Response>`
)

// voiceCall is the one live call.
type voiceCall struct {
	sid, from string
	start     time.Time
	redirects int
	reply     chan string
	// pinOK is set once the caller typed their PIN (15723 HIGH-1); until then
	// nothing of the call reaches the humanoid.
	pinOK bool
	tries int
	stir  string // StirVerstat of the ringing call: metadata, never a PIN
}

// voiceCalls is the adapter's call book: the live call (one at a time) and
// the day's answered-call count.
type voiceCalls struct {
	mu    sync.Mutex
	live  *voiceCall
	day   string
	count int
	// rejected log lines are rate-capped (15723 LOW).
	lastRejectLog time.Time
	quiet         int
}

func (p *PhoneAdapter) voiceMaxSeconds() time.Duration {
	s := p.config.VoiceMaxSeconds
	if s <= 0 {
		s = voiceDefaultMaxSeconds
	}
	if s > voiceMaxMaxSeconds {
		s = voiceMaxMaxSeconds
	}
	return time.Duration(s) * time.Second
}

func (p *PhoneAdapter) voicePerDay() int {
	if n := p.config.VoiceCallsPerDay; n > 0 {
		return n
	}
	return voiceDefaultPerDay
}

// voiceCallerListed compares the caller with voice_callers exactly.
func (p *PhoneAdapter) voiceCallerListed(from string) bool {
	if from == "" {
		return false
	}
	for _, c := range p.config.VoiceCallers {
		if c == from {
			return true
		}
	}
	return false
}

// voicePIN is the caller's PIN when it is 6-12 ASCII digits.
func (p *PhoneAdapter) voicePIN(from string) (string, bool) {
	pin := p.config.VoicePINs[from]
	if len(pin) < 6 || len(pin) > 12 {
		return "", false
	}
	for i := 0; i < len(pin); i++ {
		if pin[i] < '0' || pin[i] > '9' {
			return "", false
		}
	}
	return pin, true
}

// voicePINMatches compares in constant time (over the PIN's length).
func voicePINMatches(typed, pin string) bool {
	return len(typed) == len(pin) && subtle.ConstantTimeCompare([]byte(typed), []byte(pin)) == 1
}

func (p *PhoneAdapter) voiceAskPIN(prompt string) string {
	return `<Gather input="dtmf" action="` + xmlText(strings.TrimSpace(p.config.WebhookURL)) +
		`" method="POST" numDigits="12" finishOnKey="#" timeout="10"><Say>` + xmlText(prompt) + `</Say></Gather>`
}

// voiceLogReject logs a rejected call, at most once per voiceRejectLogEvery
// with the count of the lines kept quiet. Called with v.mu held.
func (v *voiceCalls) logReject(now time.Time, sid, from, why string) {
	if !v.lastRejectLog.IsZero() && now.Sub(v.lastRejectLog) < voiceRejectLogEvery {
		v.quiet++
		return
	}
	slog.Warn("phone: voice call rejected", "call_sid", sid, "from", from, "why", why, "not_logged_since", v.quiet)
	v.lastRejectLog, v.quiet = now, 0
}

func twiml(body string) string { return twimlHead + body + twimlTail }

func xmlText(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (p *PhoneAdapter) voiceGather(prompt string) string {
	return `<Gather input="speech" action="` + xmlText(strings.TrimSpace(p.config.WebhookURL)) +
		`" method="POST" speechTimeout="auto"><Say>` + xmlText(prompt) + `</Say></Gather>`
}

func (p *PhoneAdapter) voiceRedirect() string {
	return `<Say>One moment.</Say><Redirect method="POST">` + xmlText(strings.TrimSpace(p.config.WebhookURL)) + `</Redirect>`
}

// voiceClean keeps printable runes (white space becomes one space) and caps.
func voiceClean(s string, max int) string {
	var b strings.Builder
	n, space := 0, false
	for _, r := range s {
		if unicode.IsSpace(r) || !unicode.IsPrint(r) {
			space = b.Len() > 0
			continue
		}
		if n >= max {
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
		n++
	}
	return b.String()
}

// handleVoice answers a signed voice webhook (CallSid set, no MessageSid)
// with the TwiML to send back.
func (p *PhoneAdapter) handleVoice(form url.Values) string {
	sid, from := form.Get("CallSid"), form.Get("From")
	status := form.Get("CallStatus")
	speech, said := form["SpeechResult"]
	digits, typed := form["Digits"]
	v := &p.voice
	now := time.Now()
	if p.now != nil {
		now = p.now()
	}

	switch status {
	case "completed", "busy", "failed", "no-answer", "canceled":
		v.mu.Lock()
		if v.live != nil && v.live.sid == sid {
			v.live = nil
		}
		v.mu.Unlock()
		slog.Info("phone: voice call ended", "call_sid", sid, "status", status)
		return twiml("")
	}

	v.mu.Lock()
	call := v.live
	known := call != nil && call.sid == sid
	if known && call.from != from {
		v.mu.Unlock()
		slog.Warn("phone: voice post for a live call from another number — refused", "call_sid", sid)
		return twiml("<Hangup/>")
	}
	if !known {
		// A live call past its time whose end status never came is dropped
		// rather than blocking the line (15723 LOW).
		if call != nil && now.Sub(call.start) > p.voiceMaxSeconds() {
			v.live, call = nil, nil
		}
		_, hasPIN := p.voicePIN(from)
		why := ""
		switch {
		case !p.config.Voice:
			why = "voice is off"
		case said || typed:
			why = "input for a call that was not answered"
		case !p.voiceCallerListed(from):
			why = "caller not in voice_callers"
		case !hasPIN:
			why = "no valid voice PIN for this caller"
		case call != nil:
			why = "another call is live"
		}
		day := now.UTC().Format("2006-01-02")
		if v.day != day {
			v.day, v.count = day, 0
		}
		if why == "" && v.count >= p.voicePerDay() {
			why = "voice_calls_per_day reached"
		}
		if why != "" {
			v.logReject(now, sid, from, why)
			v.mu.Unlock()
			if said || typed {
				return twiml("<Hangup/>")
			}
			return twiml("<Reject/>")
		}
		v.count++
		v.live = &voiceCall{sid: sid, from: from, start: now, reply: make(chan string, 4), stir: form.Get("StirVerstat")}
		v.mu.Unlock()
		slog.Info("phone: voice call answered, asking the PIN", "call_sid", sid, "from", from)
		// Caller ID and STIR/SHAKEN attestation are never enough: the PIN
		// comes first, always (15723 HIGH-1, b).
		return twiml(p.voiceAskPIN("Hi, this is rysh. Enter your PIN, then press pound."))
	}
	if now.Sub(call.start) > p.voiceMaxSeconds() {
		v.live = nil
		v.mu.Unlock()
		slog.Info("phone: voice call reached voice_max_seconds", "call_sid", sid)
		return twiml("<Say>The call time is up. Goodbye.</Say><Hangup/>")
	}
	if !call.pinOK {
		switch {
		case typed:
			pin, _ := p.voicePIN(from)
			if voicePINMatches(strings.Join(digits, ""), pin) {
				call.pinOK = true
				v.mu.Unlock()
				slog.Info("phone: voice call PIN accepted", "call_sid", sid)
				return twiml(p.voiceGather("Thanks. What should I do?"))
			}
			call.tries++
			if call.tries >= voicePINTries {
				v.live = nil
				v.mu.Unlock()
				slog.Warn("phone: voice call hung up after wrong PINs", "call_sid", sid, "from", from)
				return twiml("<Say>Goodbye.</Say><Hangup/>")
			}
			v.mu.Unlock()
			return twiml(p.voiceAskPIN("That PIN is not right. Enter your PIN, then press pound."))
		case said:
			v.live = nil
			v.mu.Unlock()
			slog.Warn("phone: voice speech before the PIN, call ended", "call_sid", sid)
			return twiml("<Hangup/>")
		}
		v.mu.Unlock()
		return twiml(p.voiceAskPIN("Enter your PIN, then press pound."))
	}
	stir := call.stir
	v.mu.Unlock()

	if said {
		text := voiceClean(strings.Join(speech, " "), voiceSpeechMax)
		if text == "" {
			return twiml(p.voiceGather("Sorry, I did not catch that."))
		}
		im := InboundMessage{
			SenderID: from, SenderName: from, Content: text, ThreadID: sid,
			Metadata: map[string]string{"voice": "true", "call_sid": sid, "to": form.Get("To"), "stir_verstat": stir},
		}
		select {
		case p.inbound <- im:
		default:
			slog.Warn("phone: inbound buffer full, dropping speech", "call_sid", sid)
			return twiml(p.voiceGather("Sorry, I am busy. Please say that again."))
		}
	}
	return p.voiceAwaitReply(call)
}

// voiceAwaitReply speaks the call's waiting reply, or redirects back here to
// wait again (at most voiceMaxRedirects times in a row).
func (p *PhoneAdapter) voiceAwaitReply(call *voiceCall) string {
	t := time.NewTimer(p.voiceWait)
	defer t.Stop()
	select {
	case r := <-call.reply:
		p.voice.mu.Lock()
		call.redirects = 0
		p.voice.mu.Unlock()
		return twiml(`<Say>` + xmlText(r) + `</Say>` + p.voiceGather("Anything else?"))
	case <-t.C:
	}
	p.voice.mu.Lock()
	call.redirects++
	n := call.redirects
	if n > voiceMaxRedirects {
		call.redirects = 0
	}
	p.voice.mu.Unlock()
	if n > voiceMaxRedirects {
		return twiml(p.voiceGather("Still working. Say something to wait, or hang up."))
	}
	return twiml(p.voiceRedirect())
}

// voiceReply takes a Send meant for the live call (thread = its CallSid, to
// its caller) and holds it to be spoken; ok=false means it is not for a call.
func (p *PhoneAdapter) voiceReply(out OutboundMessage) bool {
	p.voice.mu.Lock()
	call := p.voice.live
	p.voice.mu.Unlock()
	if call == nil || out.ThreadID != call.sid || strings.TrimSpace(out.RecipientID) != call.from {
		return false
	}
	text := voiceClean(out.Content, voiceReplyMax)
	if text == "" {
		return true
	}
	select {
	case call.reply <- text:
	default:
		slog.Warn("phone: voice reply dropped (four already waiting)", "call_sid", call.sid)
	}
	return true
}
