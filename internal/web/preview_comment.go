// SPDX-License-Identifier: Apache-2.0

package web

// PREVIEW-2 (sprint 0.2.30): POST /api/panes/:id/comment {x, y, note} turns a
// click on a preview pane's page into one prompt for that pane's agent (the
// source pane: the pane whose dev server the preview shows), by the
// ##ansa prompt route. x and y are viewport CSS pixels, the space webpane
// frames are drawn in.
//
// It puts page content into an agent's prompt, so it is the owner's act only:
// the owner door (the desktop app on this machine), never a device, whatever
// its scopes. It works on a preview pane only (##preview, profile
// preview-<port>), never on a plain web pane, whose page may be anyone's site.
// The page's words reach the agent fenced as untrusted (browserpane.Comment).
// The crop is saved owner-only under <workspace>/.rysh/preview-comments.

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
)

// commentRouteTimeout bounds the wait for ansa to deliver the prompt.
var commentRouteTimeout = 15 * time.Second

// paneIDForFile is what a pane id may be to name a crop file.
var paneIDForFile = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

func (s *Server) registerCommentAPI(r gin.IRoutes) {
	r.POST("/api/panes/:id/comment", s.handlePaneComment)
}

func (s *Server) handlePaneComment(c *gin.Context) {
	if _, owner := c.Get(ctxOwnerKey); !owner {
		c.JSON(http.StatusForbidden, gin.H{"error": "a preview comment is sent from the owner's own app on this machine only"})
		return
	}
	var req struct {
		X    float64 `json:"x"`
		Y    float64 `json:"y"`
		Note string  `json:"note"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Note) == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "a comment needs x, y and a note"})
		return
	}
	if req.X < 0 || req.Y < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "the point is off the page"})
		return
	}
	paneID := c.Param("id")
	s.webPaneMu.Lock()
	sess := s.webPanes[paneID]
	s.webPaneMu.Unlock()
	var b browserpane.Browser
	profile := ""
	if sess != nil {
		sess.mu.Lock()
		b, profile = sess.browser, sess.profile
		sess.mu.Unlock()
	}
	if b == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "no web pane is open in that pane"})
		return
	}
	if !strings.HasPrefix(profile, "preview-") {
		c.JSON(http.StatusConflict, gin.H{"error": "comments are for a preview pane only (##preview)"})
		return
	}
	capt, err := browserpane.CaptureAt(b, req.X, req.Y)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": err.Error()})
		return
	}
	cm := browserpane.Comment{Capture: capt, PaneID: paneID, Note: req.Note}
	if len(capt.Shot) > 0 {
		if p, err := s.saveCommentShot(paneID, capt.Shot); err == nil {
			cm.ShotPath = p
		}
	}
	fence, err := browserpane.NewFence()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	err = browserpane.Deliver(cm, fence, func(to, prompt string) error {
		reply, err := s.pub.Request(msg.AnsaInboxSubject(), msg.NewAnsaRoute("", to, msg.AnsaModePrompt, prompt), commentRouteTimeout)
		if err != nil {
			return err
		}
		res, ok := reply.(*msg.MsgAnsaRouteResult)
		if !ok {
			return fmt.Errorf("unexpected reply %T", reply)
		}
		if !res.OK {
			return errors.New(res.Error)
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "the comment did not reach the pane: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "pane_id": paneID, "screenshot": cm.ShotPath != ""})
}

// saveCommentShot writes a crop owner-only under the workspace and returns
// its path.
func (s *Server) saveCommentShot(paneID string, shot []byte) (string, error) {
	ws, _ := s.workspaceInfo()
	if ws == "" || !paneIDForFile.MatchString(paneID) {
		return "", errors.New("preview comment: nowhere to save the crop")
	}
	dir := filepath.Join(ws, ".rysh", "preview-comments")
	if err := privfile.MkdirAll(dir); err != nil {
		return "", err
	}
	p := filepath.Join(dir, fmt.Sprintf("%s-%d.png", paneID, time.Now().UnixNano()))
	return p, privfile.WriteFile(p, shot)
}
