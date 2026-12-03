// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// checkpoint_api.go — SC-E4. The revert buttons of the web and desktop UI:
//
//	GET  /api/control/panes/:pane/checkpoints               (read, always)
//	POST /api/control/panes/:pane/checkpoints/:n/restore    (control mode only)
//
// Both run the pane's own `##checkpoint` command over the bus, so a restore
// here is the same restore as in the pane: hidden refs only, never the branch,
// index or stash (024:376), the replaced files saved first, and the pane's
// agent told what was undone.

var paneIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

// checkpointCommandTimeout covers a restore of a large tree (the daemon bounds
// one command at two minutes).
const checkpointCommandTimeout = 130 * time.Second

func (s *Server) runPaneCheckpoint(c *gin.Context, command string) {
	pane := c.Param("pane")
	if !paneIDPattern.MatchString(pane) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid pane id"})
		return
	}
	s.runRyshCommandJSON(c, pane, command)
}

// runRyshCommandJSON runs one ## command on the bus (pane "" = the session's
// active pane) and relays its JSON output.
func (s *Server) runRyshCommandJSON(c *gin.Context, pane, command string) {
	reply, err := s.pub.Request(msg.T("ws", "inbox"),
		&msg.MsgCLIRyshCommand{PaneID: pane, Command: command, Quiet: true}, checkpointCommandTimeout)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "workspace unavailable: " + err.Error()})
		return
	}
	resp, ok := reply.(*msg.MsgCLIResponse)
	if !ok {
		c.JSON(http.StatusBadGateway, gin.H{"error": "unexpected reply type"})
		return
	}
	if !resp.OK {
		e := resp.Error
		if e == "" {
			e = resp.Output
		}
		c.JSON(http.StatusConflict, gin.H{"error": e})
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", []byte(resp.Output))
}

func (s *Server) handleCheckpointList(c *gin.Context) {
	s.runPaneCheckpoint(c, "checkpoint list --json")
}

func (s *Server) handleCheckpointRestore(c *gin.Context) {
	n, err := strconv.Atoi(c.Param("n"))
	if err != nil || n < 1 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "checkpoint number must be 1 or more"})
		return
	}
	s.runPaneCheckpoint(c, "checkpoint restore "+strconv.Itoa(n)+" --json")
}
