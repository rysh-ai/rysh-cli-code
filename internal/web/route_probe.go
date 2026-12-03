// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/routeprobe"
)

// Design 119 SS-5 (probe tag), the LAN half: while this session is shared by
// relay, GET /api/route/probe?n=<nonce> answers the tag of the share's route
// key over the session name and the nonce. The client got the key from
// rysh.ai over TLS and takes this address as a route only if the tag
// matches. The route is public (authMiddleware): the client has no LAN login
// yet, and a matched tag only picks the route (security-lead 1390 RK-2). It
// is the one thing the key does here; the key is no login (RK-1).
const routeProbePath = "/api/route/probe"

// SetRouteProbe arms the probe with the current session share's key (a
// copy; the caller may wipe its own) or, with a nil key, disarms it.
func (s *Server) SetRouteProbe(sessionID string, key []byte) {
	s.routeProbeMu.Lock()
	defer s.routeProbeMu.Unlock()
	clear(s.routeProbeKey)
	s.routeProbeKey, s.routeProbeSession = nil, ""
	if len(key) > 0 {
		s.routeProbeKey, s.routeProbeSession = append([]byte(nil), key...), sessionID
	}
}

// RouteProbeArmed reports whether the probe answers (a session share's key
// is set).
func (s *Server) RouteProbeArmed() bool {
	s.routeProbeMu.RLock()
	defer s.routeProbeMu.RUnlock()
	return s.routeProbeKey != nil
}

func (s *Server) registerRouteProbe(r *gin.Engine) {
	r.GET(routeProbePath, s.handleRouteProbe)
}

func (s *Server) handleRouteProbe(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	nonce, err := routeprobe.ParseNonce(c.Query("n"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	s.routeProbeMu.RLock()
	defer s.routeProbeMu.RUnlock()
	if s.routeProbeKey == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "this session is not shared by relay"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"tag": routeprobe.Tag(s.routeProbeKey, s.routeProbeSession, nonce)})
}
