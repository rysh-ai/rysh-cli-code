// SPDX-License-Identifier: Apache-2.0

package web

import "github.com/gin-gonic/gin"

// archive_api.go — ARCH (0.2.22). Archive a pane (an agent chat): hidden,
// kept running with its conversation, restorable.
//
//	GET  /api/control/archived                  (read, always)
//	POST /api/control/panes/:pane/archive       (control mode only)
//	POST /api/control/panes/:pane/unarchive     (control mode only)
//
// Each runs the pane's own `##pane archive|unarchive|archived` over the bus,
// so the web and the pane share one implementation. A refusal (already
// archived, not archived, no such pane) is a 409 with the daemon's words.

func (s *Server) handleArchivedPanes(c *gin.Context) {
	s.runRyshCommandJSON(c, "", "pane archived --json")
}

func (s *Server) handlePaneArchive(c *gin.Context) {
	s.runPaneCheckpoint(c, "pane archive --pane "+c.Param("pane")+" --json")
}

func (s *Server) handlePaneUnarchive(c *gin.Context) {
	s.runPaneCheckpoint(c, "pane unarchive --pane "+c.Param("pane")+" --json")
}
