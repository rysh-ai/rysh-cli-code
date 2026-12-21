// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// EM-CONV b send / discard (contract with channels de070e15 2026-12-10;
// security-lead 16220 M-1):
//
//	POST /api/control/email/drafts/:humanoid/:id/send     {"digest": "<hex sha256>"}
//	POST /api/control/email/drafts/:humanoid/:id/discard  {}
//
// Control mode only, JSON only. The thread view shows each draft's
// channels.DraftDigest; the send carries it back and the humanoid refuses a
// draft that changed. The session first asks the registry whether the
// humanoid runs (not running: 503, nothing sent), then relays
// MsgHumanoidEmailDraftAct on humanoid.<name>.inbox and waits for the reply,
// which comes after the SMTP send: a refusal is 409 with the humanoid's words,
// no answer is 504 and says the mail may have gone out.

const testDraftDigest = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// emailBus fakes the humanoid registry and one humanoid on the bus.
type emailBus struct {
	mu    sync.Mutex
	asked []*msg.MsgHumanoidEmailDraftAct
}

// fakeEmailBus answers the registry with roster and, when reply is non-nil,
// answers mail-bot's draft acts with it.
func fakeEmailBus(t *testing.T, nc *nats.Conn, roster []msg.HumanoidInfo, reply *msg.MsgHumanoidEmailDraftActReply) *emailBus {
	t.Helper()
	codecs := msg.DefaultCodecRegistry()
	b := &emailBus{}
	decode := func(m *nats.Msg) (any, string, bool) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil {
			return nil, "", false
		}
		d, err := codecs.Decode(env.TypeTag, env.Payload)
		return d, env.ReplyTo, err == nil
	}
	reg, err := nc.Subscribe(msg.T("humanoid", "registry", "inbox"), func(m *nats.Msg) {
		d, to, ok := decode(m)
		if _, is := d.(*msg.MsgHumanoidList); !ok || !is {
			return
		}
		re := msg.RequestEnvelope{ReplyTo: to, NC: nc, Codecs: codecs}
		_ = re.Reply(&msg.MsgHumanoidListReply{Humanoids: roster})
	})
	if err != nil {
		t.Fatal(err)
	}
	hum, err := nc.Subscribe(msg.T("humanoid", "mail-bot", "inbox"), func(m *nats.Msg) {
		d, to, ok := decode(m)
		a, is := d.(*msg.MsgHumanoidEmailDraftAct)
		if !ok || !is {
			return
		}
		b.mu.Lock()
		b.asked = append(b.asked, a)
		b.mu.Unlock()
		if reply != nil {
			re := msg.RequestEnvelope{ReplyTo: to, NC: nc, Codecs: codecs}
			r := *reply
			r.DraftID, r.Action = a.DraftID, a.Action
			_ = re.Reply(&r)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reg.Unsubscribe(); _ = hum.Unsubscribe() })
	if err := nc.Flush(); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *emailBus) acts() []*msg.MsgHumanoidEmailDraftAct {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]*msg.MsgHumanoidEmailDraftAct(nil), b.asked...)
}

var mailBotRunning = []msg.HumanoidInfo{{Name: "mail-bot", Active: true}}

func postEmail(t *testing.T, r *gin.Engine, path, contentType, body string) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(body)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func emailControlServer(t *testing.T, control bool) (*nats.Conn, *gin.Engine) {
	t.Helper()
	s, nc, r := newControlTestServer(t)
	s.SetControl(control)
	return nc, r
}

func sendBody(digest string) string { return `{"digest":"` + digest + `"}` }

func TestEmailThreadShowsDraftDigest(t *testing.T) {
	ws, ann, _ := emailWorkspace(t)
	w := getEmail(t, ws, "/api/control/email/threads/"+ann)
	var body struct {
		Drafts []struct {
			ID     string `json:"id"`
			Digest string `json:"digest"`
		} `json:"drafts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Drafts) != 1 {
		t.Fatalf("thread: %d %.300s", w.Code, w.Body.String())
	}
	want := channels.DraftDigest("ann@example.com", "Re: Order 12", "It ships Monday.", "<a2@x>",
		[]channels.Attachment{{Filename: "label.pdf", ContentType: "application/pdf", Data: []byte("ATTACHMENT-BYTES-NOT-SHOWN")}})
	if body.Drafts[0].Digest != want {
		t.Errorf("draft digest = %q, want channels.DraftDigest of the stored draft %q", body.Drafts[0].Digest, want)
	}
}

func TestEmailDraftActNeedsControl(t *testing.T) {
	nc, r := emailControlServer(t, false)
	bus := fakeEmailBus(t, nc, mailBotRunning, &msg.MsgHumanoidEmailDraftActReply{Ok: true})
	for _, a := range []string{"send", "discard"} {
		w, _ := postEmail(t, r, "/api/control/email/drafts/mail-bot/draft-1/"+a, "application/json", sendBody(testDraftDigest))
		if w.Code != http.StatusForbidden {
			t.Errorf("%s with control off = %d, want 403", a, w.Code)
		}
	}
	if n := len(bus.acts()); n != 0 {
		t.Errorf("%d acts reached the humanoid with control off", n)
	}
}

func TestEmailDraftSendRelaysTheDigest(t *testing.T) {
	nc, r := emailControlServer(t, true)
	bus := fakeEmailBus(t, nc, mailBotRunning, &msg.MsgHumanoidEmailDraftActReply{HumanoidName: "mail-bot", Ok: true})
	w, out := postEmail(t, r, "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", sendBody(testDraftDigest))
	if w.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("send = %d %.300s, want 200 ok", w.Code, w.Body.String())
	}
	acts := bus.acts()
	if len(acts) != 1 || acts[0].DraftID != "draft-1" || acts[0].Action != "send" || acts[0].Digest != testDraftDigest {
		t.Errorf("acts = %+v, want one send of draft-1 carrying the digest", acts)
	}
}

func TestEmailDraftDiscard(t *testing.T) {
	nc, r := emailControlServer(t, true)
	bus := fakeEmailBus(t, nc, mailBotRunning, &msg.MsgHumanoidEmailDraftActReply{HumanoidName: "mail-bot", Ok: true})
	w, out := postEmail(t, r, "/api/control/email/drafts/mail-bot/draft-7/discard", "application/json", `{}`)
	if w.Code != http.StatusOK || out["ok"] != true {
		t.Fatalf("discard = %d %.300s, want 200 ok", w.Code, w.Body.String())
	}
	if acts := bus.acts(); len(acts) != 1 || acts[0].DraftID != "draft-7" || acts[0].Action != "discard" {
		t.Errorf("acts = %+v, want one discard of draft-7", acts)
	}
}

func TestEmailDraftSendRefusedKeepsTheHumanoidsWords(t *testing.T) {
	nc, r := emailControlServer(t, true)
	fakeEmailBus(t, nc, mailBotRunning, &msg.MsgHumanoidEmailDraftActReply{HumanoidName: "mail-bot", Err: channels.ErrDraftChanged.Error()})
	w, out := postEmail(t, r, "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", sendBody(testDraftDigest))
	if w.Code != http.StatusConflict || out["ok"] != false || out["error"] != channels.ErrDraftChanged.Error() {
		t.Errorf("refused send = %d %.300s, want 409 with the humanoid's words", w.Code, w.Body.String())
	}
}

func TestEmailDraftHumanoidNotRunning(t *testing.T) {
	for name, roster := range map[string][]msg.HumanoidInfo{
		"absent":   {{Name: "other", Active: true}},
		"inactive": {{Name: "mail-bot", Active: false}},
	} {
		t.Run(name, func(t *testing.T) {
			nc, r := emailControlServer(t, true)
			bus := fakeEmailBus(t, nc, roster, &msg.MsgHumanoidEmailDraftActReply{Ok: true})
			w, out := postEmail(t, r, "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", sendBody(testDraftDigest))
			if w.Code != http.StatusServiceUnavailable || out["error"] != "start the e-mail humanoid to send" {
				t.Errorf("send = %d %.300s, want 503 start the e-mail humanoid to send", w.Code, w.Body.String())
			}
			if n := len(bus.acts()); n != 0 {
				t.Errorf("%d acts reached a humanoid that does not run", n)
			}
		})
	}
}

func TestEmailDraftNoAnswerMayHaveGoneOut(t *testing.T) {
	if emailActTimeout != 30*time.Second {
		t.Errorf("emailActTimeout = %v, want 30s (the reply comes after the SMTP send)", emailActTimeout)
	}
	orig := emailActTimeout
	emailActTimeout = 200 * time.Millisecond
	t.Cleanup(func() { emailActTimeout = orig })
	nc, r := emailControlServer(t, true)
	bus := fakeEmailBus(t, nc, mailBotRunning, nil)
	w, out := postEmail(t, r, "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", sendBody(testDraftDigest))
	e, _ := out["error"].(string)
	if w.Code != http.StatusGatewayTimeout || !strings.Contains(e, "may have gone out") || !strings.Contains(e, "check the thread") {
		t.Errorf("silent humanoid = %d %.300s, want 504 saying the mail may have gone out", w.Code, w.Body.String())
	}
	if n := len(bus.acts()); n != 1 {
		t.Errorf("acts = %d, want exactly one (no retry)", n)
	}
}

func TestEmailDraftActRefusesBadInput(t *testing.T) {
	cases := []struct{ name, path, ctype, body string }{
		{"bad humanoid", "/api/control/email/drafts/-mail/draft-1/send", "application/json", sendBody(testDraftDigest)},
		{"bad draft id", "/api/control/email/drafts/mail-bot/d1/send", "application/json", sendBody(testDraftDigest)},
		{"long draft id", "/api/control/email/drafts/mail-bot/draft-1234567890/send", "application/json", sendBody(testDraftDigest)},
		{"no digest", "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", `{}`},
		{"short digest", "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", sendBody("abc123")},
		{"upper digest", "/api/control/email/drafts/mail-bot/draft-1/send", "application/json", sendBody(strings.ToUpper(testDraftDigest))},
		{"form post", "/api/control/email/drafts/mail-bot/draft-1/send", "application/x-www-form-urlencoded", "digest=" + testDraftDigest},
		{"plain text", "/api/control/email/drafts/mail-bot/draft-1/discard", "text/plain", `{}`},
		{"not json", "/api/control/email/drafts/mail-bot/draft-1/discard", "application/json", `nope`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			nc, r := emailControlServer(t, true)
			bus := fakeEmailBus(t, nc, mailBotRunning, &msg.MsgHumanoidEmailDraftActReply{Ok: true})
			w, out := postEmail(t, r, tc.path, tc.ctype, tc.body)
			if w.Code != http.StatusBadRequest || out["ok"] != false {
				t.Errorf("%s = %d %.300s, want 400", tc.name, w.Code, w.Body.String())
			}
			if n := len(bus.acts()); n != 0 {
				t.Errorf("%s: %d acts reached the humanoid", tc.name, n)
			}
		})
	}
}
