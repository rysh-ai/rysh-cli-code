// SPDX-License-Identifier: Apache-2.0

package web

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// Hub maintains the set of active WebSocket clients and broadcasts messages
// to all of them. Modelled after the Gorilla WebSocket chat example.
type Hub struct {
	clients     map[*wsClient]bool
	broadcast   chan hubMessage
	register    chan *wsClient
	unregister  chan *wsClient
	streamCount atomic.Int32 // number of registered ?stream=1 (content-plane) clients
	// plainCount is the number of registered clients that did NOT opt into the
	// content plane. They are the only consumers of the blind full-snapshot
	// poll, which is expensive enough (a whole workspace's pane content) that
	// pollSnapshots checks this before building one at all.
	plainCount atomic.Int32
	// streamMu guards streamSet, the registered stream clients. clients is
	// owned by the hub goroutine; streamPaneVT runs on its own and needs to ask
	// which panes any client is looking at, so it reads this copy instead.
	streamMu  sync.Mutex
	streamSet map[*wsClient]struct{}
	// onCount, when set (before run starts), is invoked with the new total
	// client count on every register/unregister transition. Runs on the hub
	// goroutine — keep it cheap (the session-record presence update is a
	// small file write on rare connect/disconnect events).
	onCount func(n int)
}

// notifyCount reports the current client count to the listener, if any.
func (h *Hub) notifyCount() {
	if h.onCount != nil {
		h.onCount(len(h.clients))
	}
}

// hubMessage is a broadcast payload with an optional recipient predicate. When
// to == nil it goes to every client; otherwise only to clients for which
// to(client) returns true (used to route layout-only/content-stream messages to
// opted-in clients and full snapshots to the rest).
type hubMessage struct {
	data []byte
	to   func(*wsClient) bool
}

func newHub() *Hub {
	return &Hub{
		clients:    make(map[*wsClient]bool),
		streamSet:  make(map[*wsClient]struct{}),
		broadcast:  make(chan hubMessage, 64),
		register:   make(chan *wsClient),
		unregister: make(chan *wsClient),
	}
}

// sendAll broadcasts data to every connected client.
func (h *Hub) sendAll(data []byte) { h.broadcast <- hubMessage{data: data} }

// sendWhere broadcasts data only to clients for which to(client) is true.
func (h *Hub) sendWhere(data []byte, to func(*wsClient) bool) {
	h.broadcast <- hubMessage{data: data, to: to}
}

// hasStream reports whether any client opted into the content plane.
func (h *Hub) hasStream() bool { return h.streamCount.Load() > 0 }

// hasPlain reports whether any client still needs the blind full-snapshot poll
// (i.e. did NOT opt into the content plane).
func (h *Hub) hasPlain() bool { return h.plainCount.Load() > 0 }

// streamClients returns the registered stream clients. Safe from any goroutine.
func (h *Hub) streamClients() []*wsClient {
	h.streamMu.Lock()
	defer h.streamMu.Unlock()
	out := make([]*wsClient, 0, len(h.streamSet))
	for c := range h.streamSet {
		out = append(out, c)
	}
	return out
}

// countClient adjusts the per-kind client counters by delta. Every add/remove
// of a client goes through here so the two counters cannot drift apart.
func (h *Hub) countClient(c *wsClient, delta int32) {
	if c.streamContent {
		h.streamCount.Add(delta)
		h.streamMu.Lock()
		if delta > 0 {
			h.streamSet[c] = struct{}{}
		} else {
			delete(h.streamSet, c)
		}
		h.streamMu.Unlock()
		return
	}
	h.plainCount.Add(delta)
}

func (h *Hub) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			for client := range h.clients {
				client.closeSend()
				delete(h.clients, client)
			}
			return
		case client := <-h.register:
			h.clients[client] = true
			h.countClient(client, 1)
			h.notifyCount()
		case client := <-h.unregister:
			if _, ok := h.clients[client]; ok {
				delete(h.clients, client)
				client.closeSend()
				h.countClient(client, -1)
				h.notifyCount()
			}
		case message := <-h.broadcast:
			dropped := false
			for client := range h.clients {
				if message.to != nil && !message.to(client) {
					continue
				}
				if !client.trySend(message.data) {
					// Client too slow — disconnect.
					delete(h.clients, client)
					client.closeSend()
					h.countClient(client, -1)
					dropped = true
				}
			}
			if dropped {
				h.notifyCount()
			}
		}
	}
}

// ---------------------------------------------------------------------------
// WebSocket client
// ---------------------------------------------------------------------------

const (
	writeWait  = 10 * time.Second
	pongWait   = 60 * time.Second
	pingPeriod = (pongWait * 9) / 10
)

// wsClient is a middleman between the WebSocket connection and the hub.
type wsClient struct {
	hub  *Hub
	conn *websocket.Conn
	send chan []byte
	// streamContent: the client opted into the content plane — it receives
	// layout-only snapshots (event-driven) plus per-pane content deltas, instead
	// of the heavy full snapshot on the 200ms poll. Set from the ?stream=1 query
	// param at connect; immutable thereafter.
	streamContent bool
	// sizeClientID identifies this connection in pane size arbitration (see
	// msg.MsgPaneResize): a pane sizes its PTY to the smallest viewport showing
	// it, so two app windows on one pane must be told apart. Assigned at
	// connect; immutable thereafter.
	sizeClientID string
	// watchedPanes / controlPanes: web panes this connection watches (unwatch
	// funcs) and may hold the control lock on (design 120 S1), released when
	// it closes. Touched only on the read goroutine.
	watchedPanes map[string]func()
	controlPanes map[string]bool
	// sizedPanes records which panes this connection has claimed a size on, so
	// the claims can be withdrawn when the socket closes. A pane cannot test a
	// web client's liveness the way it tests a TUI's pid, so this release is
	// the ONLY thing that stops a closed window from clamping a pane forever.
	// Written from the read pump and read on disconnect.
	sizedPanes map[string]bool
	// sendMu guards send against close. The hub closes send when a client
	// disconnects or falls behind, while request handlers (board_get,
	// completion, clipboard) reply from other goroutines — an unguarded
	// `c.send <- frame` after the close panics with "send on closed channel"
	// and takes the whole daemon down. The hub closes only via closeSend, and
	// every targeted reply goes through trySend.
	sendMu     sync.Mutex
	sendClosed bool
	// vt is which panes' live VT frames this client wants (see visible_panes.go).
	vt vtFilter
	// ownerDoor is true when the client connected through the owner's own app
	// door (privateDoorOpen: private listener on loopback, control mode, not
	// forwarded, the per-launch secret): the desktop app on this machine. Only
	// such a client may run the pane-acting task verbs (SC-E2) or merge a PR
	// (SC-C2 G3-2). Set at connect; immutable thereafter.
	ownerDoor bool
	// mode is the stream mode the relay offered (ws_mode.go, SH-1 C2): modeNone,
	// modeWatch or modeControl. Set at connect; immutable thereafter.
	mode string
	// login is the verified login JWT the client connected with (zero when it
	// came through the owner door or presented none). C5-REMOTE task verbs from
	// the logged-in door check who it was issued to and when. Set at connect;
	// immutable thereafter.
	login jwtClaims
	// device is the registry row of the device this client logged in as
	// (design 119 S1; zero on the owner door). watchDeviceConns refreshes it
	// and closes the socket when the row stops being usable; tokens are what
	// it presented, re-verified each check, so a new signing key closes it
	// too. route and source are for the audit lines.
	devMu         sync.Mutex
	device        Device
	tokens        []string
	route, source string
}

// trySend hands one frame to this connection without blocking. It reports
// false — and drops the frame — when the connection is gone or its buffer is
// full; callers reply to a polling client, so a dropped frame costs one refresh.
func (c *wsClient) trySend(frame []byte) bool {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.sendClosed {
		return false
	}
	select {
	case c.send <- frame:
		return true
	default:
		return false
	}
}

// closeSend closes the send channel exactly once, after which trySend drops.
func (c *wsClient) closeSend() {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if !c.sendClosed {
		c.sendClosed = true
		close(c.send)
	}
}

// writePump pumps messages from the hub to the WebSocket connection.
func (c *wsClient) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()

	for {
		select {
		case message, ok := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				// Hub closed the channel.
				_ = c.conn.WriteMessage(websocket.CloseMessage, []byte{})
				return
			}
			// A no-op unless permessage-deflate was negotiated at upgrade.
			c.conn.EnableWriteCompression(len(message) >= compressMinBytes)
			if err := c.conn.WriteMessage(websocket.TextMessage, message); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// readPump pumps messages from the WebSocket connection to the server.
func (c *wsClient) readPump(server *Server) {
	defer func() {
		// Withdraw this window's pane size claims BEFORE unregistering. A pane
		// sizes its PTY to the smallest viewport showing it, and it cannot test
		// whether a web client is still there the way it tests a TUI's pid — so
		// without this a closed app window would clamp every pane it had sized
		// for the life of the daemon.
		server.releasePaneSizes(c)
		server.releaseWebPanes(c)
		server.dropDeviceConn(c)
		c.hub.unregister <- c
		c.conn.Close()
	}()

	// 64KB was too small for browser_result commands, which carry a base64
	// screenshot (~100KB+): gorilla/websocket rejects an over-limit frame and
	// closes the connection, so the reply was dropped and the browser_action
	// tool timed out. Allow large inbound command frames.
	c.conn.SetReadLimit(32 * 1024 * 1024)
	_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		_ = c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, message, err := c.conn.ReadMessage()
		if err != nil {
			return
		}

		var wsMsg struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(message, &wsMsg) != nil {
			continue
		}

		if wsMsg.Type == "command" {
			var cmd struct {
				Action string          `json:"action"`
				Params json.RawMessage `json:"params,omitempty"`
			}
			if json.Unmarshal(wsMsg.Data, &cmd) == nil {
				// Design 119 S1: the device's scope decides first.
				if need := wsCommandScope(cmd.Action); !c.may(need) {
					server.refuseCommand(c, cmd.Action, need)
					continue
				}
				// SH-1 C2: then the mode the relay asked for (none = as before).
				if ok, why := modeAllows(c.mode, cmd.Action, cmd.Params, server.controlPaneGate); !ok {
					server.refuseByMode(c, cmd.Action, why)
					continue
				}
				// Routed through the client-aware dispatcher so request/reply
				// exchanges (completion, W7) can answer THIS client only;
				// everything else falls through to the broadcast handler.
				server.handleClientCommand(c, cmd.Action, cmd.Params)
			}
		}
	}
}
