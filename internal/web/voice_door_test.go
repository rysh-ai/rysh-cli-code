// SPDX-License-Identifier: Apache-2.0

package web

// VOICE-PANE (sprint 0.2.27 row, merged 0.2.30): push-to-talk from the phone
// into a chosen pane. /api/voice/transcribe opens on the shared door to a
// paired device that holds the control scope, and only to it; a view-only or
// browser-only device, a pending one and a request with no login stay refused,
// as does every request while VO-3 holds for the door. Each device has its own
// rate limit, so one phone cannot run up the owner's provider bill.

import (
	"context"
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
)

// startVoiceReach starts a reach server with voice on and a fake transcriber
// that counts its calls.
func startVoiceReach(t *testing.T) (*reachFixture, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	x := startReachServerWith(t, func(s *Server) {
		s.SetVoice(VoiceSettings{Enabled: true, Provider: "local"})
		s.transcribeFn = func(context.Context, VoiceSettings, string) (string, error) {
			calls.Add(1)
			return "open the pull request", nil
		}
	})
	return x, calls
}

func postVoice(t *testing.T, x *reachFixture, token string) (int, map[string]any) {
	t.Helper()
	code, body := reachDo(t, http.MethodPost, x.url("/api/voice/transcribe"), token, "OPUSDATA",
		map[string]string{"Content-Type": "audio/webm;codecs=opus"})
	out := map[string]any{}
	_ = json.Unmarshal([]byte(body), &out)
	return code, out
}

func TestVoiceTranscribeSharedDoorPairedControlOnly(t *testing.T) {
	x, calls := startVoiceReach(t)
	a := x.approved(t, "view", "control")

	code, out := postVoice(t, x, a.Token)
	if code != http.StatusOK || out["transcript"] != "open the pull request" {
		t.Fatalf("paired control device on the shared door = %d %v, want 200 with the transcript", code, out)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("transcriber called %d times, want 1", n)
	}

	// No login: refused before the transcriber.
	if code, _ := postVoice(t, x, ""); code != http.StatusUnauthorized {
		t.Fatalf("no login = %d, want 401", code)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("transcriber called %d times after a refused request, want 1", n)
	}
}

func TestVoiceTranscribeSharedDoorRefusesViewScope(t *testing.T) {
	x, calls := startVoiceReach(t)
	for _, scopes := range [][]string{{"view"}, {"view", "browser"}} {
		d := x.approved(t, scopes...)
		if code, out := postVoice(t, x, d.Token); code != http.StatusForbidden {
			t.Fatalf("device with %v = %d %v, want 403", scopes, code, out)
		}
	}
	// A pending device (logged in, not approved) is refused too.
	p := x.login(t)
	if code, out := postVoice(t, x, p.Token); code != http.StatusForbidden {
		t.Fatalf("pending device = %d %v, want 403", code, out)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("transcriber called %d times for refused devices, want 0", n)
	}
}

// One device past its limit gets 429; another device is still served.
func TestVoiceTranscribeSharedDoorRateLimitedPerDevice(t *testing.T) {
	x, _ := startVoiceReach(t)
	a := x.approved(t, "view", "control")
	b := x.approved(t, "view", "control")

	limited := 0
	for i := 0; i < 40 && limited == 0; i++ {
		code, out := postVoice(t, x, a.Token)
		switch code {
		case http.StatusOK:
		case http.StatusTooManyRequests:
			limited = i + 1
		default:
			t.Fatalf("device a request %d = %d %v, want 200 or 429", i+1, code, out)
		}
	}
	if limited < 2 {
		t.Fatalf("device a never reached its limit in 40 requests (or was limited on the first; limited at %d)", limited)
	}
	if code, out := postVoice(t, x, b.Token); code != http.StatusOK {
		t.Fatalf("device b after device a's limit = %d %v, want 200", code, out)
	}
}

// security-lead-rysh-code 15672 LOW-1: a revoked device's token is refused
// with 401 before the door rule, and nothing is transcribed.
func TestVoiceTranscribeSharedDoorRefusesRevokedDevice(t *testing.T) {
	x, calls := startVoiceReach(t)
	a := x.approved(t, "view", "control")
	if _, err := x.s.DeviceAdmin().Revoke(a.DeviceID); err != nil {
		t.Fatal(err)
	}
	if code, out := postVoice(t, x, a.Token); code != http.StatusUnauthorized {
		t.Fatalf("revoked device = %d %v, want 401", code, out)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("transcriber called %d times for a revoked device, want 0", n)
	}
}

// 15672 LOW-2 + T2 ledger 1801 INFO: the limit is 10 a minute, so the 11th
// recording inside the minute is the first 429, and it leaves an audit row
// for the device.
func TestVoiceTranscribeRateLimitIsTenAMinuteAndAudited(t *testing.T) {
	x, calls := startVoiceReach(t)
	a := x.approved(t, "view", "control")
	for i := 1; i <= 10; i++ {
		if code, out := postVoice(t, x, a.Token); code != http.StatusOK {
			t.Fatalf("request %d = %d %v, want 200", i, code, out)
		}
	}
	if code, out := postVoice(t, x, a.Token); code != http.StatusTooManyRequests {
		t.Fatalf("request 11 = %d %v, want 429", code, out)
	}
	if n := calls.Load(); n != 10 {
		t.Fatalf("transcriber called %d times, want 10 (the 429 is refused before it)", n)
	}
	if !auditHas(t, x.dir, "voice_transcribe", a.DeviceID) {
		t.Fatal("no voice_transcribe audit line for the rate-limited device")
	}
}
