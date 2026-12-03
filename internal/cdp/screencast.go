// SPDX-License-Identifier: Apache-2.0

package cdp

// Screencast (design 120 S1): while a viewer watches a browser pane, its
// frames come from Page.startScreencast instead of a screenshot per second.
// Chrome sends a frame when the page changes and waits for an ack before the
// next one, so every frame is acked, even after a stop. One screencast per
// browser; it follows the active tab (attach moves it).

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/gorilla/websocket"
)

// castParams: JPEG, quality 60, at most 1280 px wide (design 120).
var castParams = map[string]any{"format": "jpeg", "quality": 60, "maxWidth": 1280}

type screencast struct {
	onFrame func(jpegB64 string, cssW, cssH float64)
	session string // the tab the cast runs on; moved by attach
}

// StartScreencast streams the active tab's frames to onFrame until the
// returned stop is called (a second call is a no-op). onFrame gets the base64
// JPEG and the page's CSS-pixel size; it runs on the connection's read loop,
// in frame order, so it must not call the browser.
func (b *Browser) StartScreencast(onFrame func(jpegB64 string, cssW, cssH float64)) (func(), error) {
	b.mu.Lock()
	if b.cast != nil {
		b.mu.Unlock()
		return nil, errors.New("browser: a screencast is already running")
	}
	sid := b.sessionID
	if sid == "" {
		b.mu.Unlock()
		return nil, errors.New("browser: screencast: no attached tab")
	}
	c := &screencast{onFrame: onFrame, session: sid}
	b.cast = c
	b.mu.Unlock()
	if _, err := b.call(sid, "Page.startScreencast", castParams); err != nil {
		b.mu.Lock()
		if b.cast == c {
			b.cast = nil
		}
		b.mu.Unlock()
		return nil, fmt.Errorf("browser: screencast: %w", err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			cur := b.cast == c
			s := c.session
			if cur {
				b.cast = nil
			}
			b.mu.Unlock()
			if cur {
				_, _ = b.call(s, "Page.stopScreencast", nil)
			}
		})
	}, nil
}

// castFrame acks one Page.screencastFrame and hands it to the running cast
// when it came from the cast's tab. Runs on the read loop.
func (b *Browser) castFrame(sessionID string, params json.RawMessage) {
	var e struct {
		Data      string `json:"data"`
		SessionID int    `json:"sessionId"`
		Metadata  struct {
			DeviceWidth  float64 `json:"deviceWidth"`
			DeviceHeight float64 `json:"deviceHeight"`
		} `json:"metadata"`
	}
	if json.Unmarshal(params, &e) != nil {
		return
	}
	b.send(sessionID, "Page.screencastFrameAck", map[string]any{"sessionId": e.SessionID})
	b.mu.Lock()
	c := b.cast
	ok := c != nil && c.session == sessionID
	b.mu.Unlock()
	if ok && e.Data != "" {
		c.onFrame(e.Data, e.Metadata.DeviceWidth, e.Metadata.DeviceHeight)
	}
}

// moveCast restarts a running screencast on the new active tab (attach).
func (b *Browser) moveCast(sessionID string) {
	b.mu.Lock()
	c := b.cast
	var old string
	if c != nil {
		old, c.session = c.session, sessionID
	}
	b.mu.Unlock()
	if c == nil || old == sessionID {
		return
	}
	_, _ = b.call(old, "Page.stopScreencast", nil)
	_, _ = b.call(sessionID, "Page.startScreencast", castParams)
}

// send writes one CDP command without waiting for its answer (the read loop
// drops answers nobody waits for). For acks sent from the read loop itself.
func (b *Browser) send(sessionID, method string, params any) {
	raw, err := json.Marshal(params)
	if err != nil {
		return
	}
	b.mu.Lock()
	b.nextID++
	id := b.nextID
	b.mu.Unlock()
	frame, _ := json.Marshal(cdpFrame{ID: id, Method: method, Params: raw, SessionID: sessionID})
	b.writeMu.Lock()
	_ = b.conn.WriteMessage(websocket.TextMessage, frame)
	b.writeMu.Unlock()
}
