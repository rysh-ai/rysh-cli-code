// SPDX-License-Identifier: Apache-2.0

package web

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"regexp"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

// ISSUE-BROWSE: the desktop app's issue list and assign-to-rysh. Both run a
// ##trigger command on the workspace, which holds the tokens; nothing here
// reads a secret or calls a host.

// issueAssignMaxBody bounds an assign request.
const issueAssignMaxBody = 1 << 10

var issueRefPattern = regexp.MustCompile(`^#[1-9][0-9]{0,9}$`)

func (s *Server) handleIssuesList(c *gin.Context) {
	cmd := "trigger issues --json"
	if c.Query("refresh") == "1" {
		cmd += " --refresh"
	}
	s.runRyshCommandJSON(c, "", cmd)
}

func (s *Server) handleIssueAssign(c *gin.Context) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, issueAssignMaxBody))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unreadable body"})
		return
	}
	var req struct {
		Trigger string `json:"trigger"`
		Ref     string `json:"ref"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || dec.More() {
		c.JSON(http.StatusBadRequest, gin.H{"error": `body must be {"trigger": "<name>", "ref": "#<n>"}`})
		return
	}
	if !trigger.ValidName(req.Trigger) || !issueRefPattern.MatchString(req.Ref) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad trigger name or issue ref"})
		return
	}
	s.runRyshCommandJSON(c, "", "trigger assign "+req.Trigger+" "+req.Ref+" --json")
}
