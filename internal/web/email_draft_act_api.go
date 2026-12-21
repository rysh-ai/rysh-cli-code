// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"regexp"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// email_draft_act_api.go — EM-CONV b: the owner's send / discard of a
// humanoid's e-mail draft from the web thread view (contract with channels
// de070e15 2026-12-10; security-lead 16220 M-1).
//
//	POST /api/control/email/drafts/:humanoid/:id/send     {"digest": "<hex sha256>"}
//	POST /api/control/email/drafts/:humanoid/:id/discard  {}
//
// Control mode only (requireControl) and JSON only, so a cross-site form
// cannot post it. A send carries the channels.DraftDigest the thread view
// showed; the humanoid checks it and approves under its draft lock
// (DraftStore.ApproveIfDigest). The registry is asked first, so a humanoid
// that does not run is a 503 and nothing is relayed. The humanoid answers
// after the SMTP send: a refusal is 409 with its words, and no answer is a
// 504 that says the mail may have gone out, never an invitation to press
// again. Logs carry the humanoid name and draft id only.

var (
	emailDraftIDRe = regexp.MustCompile(`^draft-[0-9]{1,9}$`)
	emailDigestRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// emailActBodyMax caps the request body ({"digest": ...} is under 100 bytes).
const emailActBodyMax = 1 << 10

func (s *Server) handleEmailDraftAct(c *gin.Context) {
	name, id, action := c.Param("humanoid"), c.Param("id"), c.Param("action")
	if action != "send" && action != "discard" {
		emailFail(c, http.StatusNotFound, "no such action")
		return
	}
	if !emailHumanoidDirRe.MatchString(name) || !emailDraftIDRe.MatchString(id) {
		emailFail(c, http.StatusBadRequest, "bad humanoid name or draft id")
		return
	}
	if mt, _, err := mime.ParseMediaType(c.GetHeader("Content-Type")); err != nil || mt != "application/json" {
		emailFail(c, http.StatusBadRequest, "send JSON")
		return
	}
	var body struct {
		Digest string `json:"digest"`
	}
	data, err := io.ReadAll(io.LimitReader(c.Request.Body, emailActBodyMax+1))
	if err != nil || len(data) > emailActBodyMax || json.Unmarshal(data, &body) != nil {
		emailFail(c, http.StatusBadRequest, "send JSON")
		return
	}
	if action == "send" && !emailDigestRe.MatchString(body.Digest) {
		emailFail(c, http.StatusBadRequest, "the draft digest is missing: reload and look again")
		return
	}
	if action == "discard" {
		body.Digest = ""
	}

	if !s.emailHumanoidRuns(name) {
		emailFail(c, http.StatusServiceUnavailable, "start the e-mail humanoid to send")
		return
	}
	reply, err := s.pub.Request(msg.T("humanoid", name, "inbox"),
		&msg.MsgHumanoidEmailDraftAct{DraftID: id, Action: action, Digest: body.Digest}, emailActTimeout)
	// The shared publisher's timeout carries no sentinel, and an error cannot
	// prove the act was not delivered: every failure here may have sent mail.
	if err != nil {
		slog.Warn("web: e-mail draft act unanswered", "humanoid", name, "draft", id, "action", action)
		emailFail(c, http.StatusGatewayTimeout, "no answer from the e-mail humanoid in "+emailActTimeout.String()+
			"; the mail may have gone out: check the thread before pressing again")
		return
	}
	r, ok := reply.(*msg.MsgHumanoidEmailDraftActReply)
	if !ok {
		emailFail(c, http.StatusBadGateway, "unexpected reply from the e-mail humanoid")
		return
	}
	if !r.Ok {
		slog.Info("web: e-mail draft act refused", "humanoid", name, "draft", id, "action", action)
		emailFail(c, http.StatusConflict, r.Err)
		return
	}
	slog.Info("web: e-mail draft act done", "humanoid", name, "draft", id, "action", action)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// emailHumanoidRuns asks the registry whether name is an active humanoid.
func (s *Server) emailHumanoidRuns(name string) bool {
	reply, err := s.pub.Request(msg.T("humanoid", "registry", "inbox"), &msg.MsgHumanoidList{}, 2*time.Second)
	if err != nil {
		return false
	}
	r, ok := reply.(*msg.MsgHumanoidListReply)
	if !ok {
		return false
	}
	for _, h := range r.Humanoids {
		if h.Name == name {
			return h.Active
		}
	}
	return false
}
