// SPDX-License-Identifier: Apache-2.0

package web

import (
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// VOICE-PANE: besides the owner's private door (VO-3), /api/voice/transcribe
// serves a paired device that holds the control scope, so a phone can dictate
// into a pane it may already type into. Each such device is held to
// voiceDeviceLimit transcriptions per voiceDeviceWindow: the provider and its
// bill are the owner's.
const (
	voiceDeviceLimit  = 10
	voiceDeviceWindow = time.Minute
)

// voiceDevice returns the approved device behind the request when it may
// transcribe: it holds control. The owner's private door is not a device.
func voiceDevice(c *gin.Context) (Device, bool) {
	v, ok := c.Get(ctxDeviceKey)
	if !ok {
		return Device{}, false
	}
	d, ok := v.(Device)
	if !ok || !d.Approved() || d.Revoked() || !d.Has("control") {
		return Device{}, false
	}
	return d, true
}

// voiceLimiter counts each device's transcriptions in a sliding window.
type voiceLimiter struct {
	mu   sync.Mutex
	seen map[string][]time.Time
}

// allow records one transcription for id at now, or reports false when id
// already had voiceDeviceLimit inside the window.
func (l *voiceLimiter) allow(id string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = map[string][]time.Time{}
	}
	kept := l.seen[id][:0]
	for _, t := range l.seen[id] {
		if now.Sub(t) < voiceDeviceWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) >= voiceDeviceLimit {
		l.seen[id] = kept
		return false
	}
	l.seen[id] = append(kept, now)
	return true
}
