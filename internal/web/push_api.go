// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// W5 (rysh W-G1): "agent needs you" in this browser. The web UI asks for the rysh server's VAPID key, subscribes
// with the browser's PushManager, and hands the subscription to the daemon, which keeps it on this machine for
// the needs-you push sink (internal/needsyou). Behind the login gate like every route; the token is a header,
// so a cross-site form cannot reach these. Off (notify.needs_you.push unset): 404.

// PushBridge is the daemon side: the server's key, and the local subscription store.
type PushBridge interface {
	PublicKey(ctx context.Context) (string, error)
	Subscribe(endpoint, p256dh, auth string) error
	Unsubscribe(endpoint string) error
}

// SetPush turns the push API on (nil = off). Call before Start.
func (s *Server) SetPush(b PushBridge) {
	s.mu.Lock()
	s.push = b
	s.mu.Unlock()
}

func (s *Server) pushBridge() PushBridge {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.push
}

// pushAvailable is /api/env's capabilities.push.
func (s *Server) pushAvailable() bool { return s.pushBridge() != nil }

func (s *Server) registerPushAPI(r gin.IRouter) {
	r.GET("/sw.js", serveServiceWorker)
	api := r.Group("/api/push")
	api.GET("/key", s.handlePushKey)
	api.POST("/subscribe", s.handlePushSubscribe)
	api.POST("/unsubscribe", s.handlePushUnsubscribe)
}

func (s *Server) handlePushKey(c *gin.Context) {
	b := s.pushBridge()
	if b == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "notifications are off (notify.needs_you.push)"})
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	key, err := b.PublicKey(ctx)
	if err != nil {
		// Never the upstream's words: they may name the key.
		c.JSON(http.StatusBadGateway, gin.H{"error": "the rysh server did not give a notification key"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"public_key": key})
}

// Subscription bounds: a real endpoint is a few hundred bytes, p256dh 87 and auth 22 (base64url).
const (
	maxPushBody     = 8 << 10
	maxPushEndpoint = 2048
	maxPushP256DH   = 128
	maxPushAuth     = 64
)

type pushSubscribeRequest struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256DH string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

func (s *Server) handlePushSubscribe(c *gin.Context) {
	b := s.pushBridge()
	if b == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "notifications are off (notify.needs_you.push)"})
		return
	}
	// Bounded (cli-core review): ten entries of this size at most reach the file.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPushBody)
	var req pushSubscribeRequest
	if err := c.ShouldBindJSON(&req); err != nil || len(req.Endpoint) > maxPushEndpoint ||
		len(req.Keys.P256DH) > maxPushP256DH || len(req.Keys.Auth) > maxPushAuth {
		c.JSON(http.StatusBadRequest, gin.H{"error": "not a push subscription"})
		return
	}
	if err := b.Subscribe(req.Endpoint, req.Keys.P256DH, req.Keys.Auth); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "not a browser push subscription"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) handlePushUnsubscribe(c *gin.Context) {
	b := s.pushBridge()
	if b == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "notifications are off (notify.needs_you.push)"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxPushBody)
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.Endpoint == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "no endpoint"})
		return
	}
	if err := b.Unsubscribe(req.Endpoint); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "could not forget the subscription"})
		return
	}
	c.Status(http.StatusNoContent)
}

// serveServiceWorker answers /sw.js from the embedded web build (rysh-cli-app public/sw.js), at the root so its
// scope is the whole UI; 404 until a build that has it is embedded.
func serveServiceWorker(c *gin.Context) {
	data, err := staticFiles.ReadFile("static/sw.js")
	if err != nil {
		c.Status(http.StatusNotFound)
		return
	}
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "text/javascript; charset=utf-8", data)
}
