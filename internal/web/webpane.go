// SPDX-License-Identifier: Apache-2.0

// Server-side embedded web panes for browser mode (web_electron_roadmap W12).
//
// In the Electron app a web pane is a native WebContentsView overlaid on the
// pane. A plain browser tab cannot embed arbitrary third-party pages
// (X-Frame-Options / CSP) nor attach a debugger — so in web mode the server
// drives a HEADLESS Chromium (internal/cdp, the same engine behind rysh's
// browser automation) and streams JPEG frames + url/title to the pane over
// the existing /ws protocol:
//
//	client → server: webpane_open {pane_id,url,profile} · webpane_navigate
//	                 {pane_id,url} · webpane_back/forward/reload/close {pane_id}
//	server → client: webpane_frame {pane_id,url,title,screenshot,…} (while watched)
//	                 webpane_error {pane_id,error}                  (fail visible)
//
// Availability is advertised in /api/env capabilities.web_pane (needs a
// workspace root for the profile dir and a Chromium binary). When it is
// false, the renderer keeps its explicit "requires the desktop app" note —
// the capability degrades visibly, never silently.
//
// Frames (design 120 S1): while a pane is watched they come from the
// browser's screencast (a frame when the page changes); a browser that cannot
// cast gets a screenshot about once a second. Nothing is pushed unwatched.
//
// Profiles: the pane's browser is shared with the agent's headless executor
// (internal/browserpane), so both use browserinstance.PaneBrowserDir —
// <profile>/headless, NOT the interactive-login profile dir (Chromium locks
// user-data-dirs, and a headed login browser may hold that lock).
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserinstance"
	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/cdp"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// webPaneFrameInterval is how often a live server-side pane pushes a frame
// while at least one stream client is connected.
const webPaneFrameInterval = 1200 * time.Millisecond

// webPaneSession is one server-driven browser bound to a pane.
type webPaneSession struct {
	paneID  string
	profile string

	mu      sync.Mutex
	browser browserpane.Browser
	cancel  context.CancelFunc
	// lease is this session's share of the pane's one browser (design 120
	// S1): the agent's headless executor may hold the same browser.
	lease *browserpane.Lease

	// dispatcher is the sink for forwarded input (webpane_input.go). It is
	// the browser in production; tests inject a recorder.
	dispatcher webPaneDispatcher
	// srcW/srcH are the SOURCE (CSS-pixel) dimensions of the last frame
	// published for this pane — the space input coordinates map into.
	srcW, srcH float64

	// Screencast while watched (design 120 S1). castStop stops the running
	// cast; castFailed keeps the screenshot loop after a cast failed to start;
	// castImg is the latest cast frame, castReady tells the frame loop one
	// arrived (the cast callback runs on the cdp read loop and must not block).
	// url/title are the last probed page, sent with cast frames.
	castStop   func()
	castFailed bool
	castImg    string
	castW      float64
	castH      float64
	castReady  chan struct{}
	url, title string
}

// webPaneCaster is a pane browser that can screencast (*cdp.Browser).
type webPaneCaster interface {
	StartScreencast(onFrame func(jpegB64 string, cssW, cssH float64)) (func(), error)
}

var _ webPaneCaster = (*cdp.Browser)(nil)

// dispatch returns the session's input sink, or nil if it has no live browser.
func (w *webPaneSession) dispatch() webPaneDispatcher {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.dispatcher
}

// sourceSize returns the last published frame's source dimensions.
func (w *webPaneSession) sourceSize() (float64, float64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.srcW, w.srcH
}

// webPaneAvailable reports whether server-side web panes can run here.
func (s *Server) webPaneAvailable() bool {
	wsPath, _ := s.workspaceInfo()
	return wsPath != "" && cdp.FindChromium() != ""
}

// webPaneProfileDir is the persistent Chromium user-data-dir for a web-mode
// pane profile.
// webPaneProfileDir is the pane browser's profile: the same directory the
// headless agent executor uses, because both drive ONE browser per pane
// (design 120 S1) and the agent's logins live there.
func webPaneProfileDir(workDir, profile string) string {
	return browserinstance.PaneBrowserDir(workDir, profile)
}

// browsers is the pane browser registry shared with the agent executor.
func (s *Server) browsers() *browserpane.Registry {
	if s.browserReg != nil {
		return s.browserReg
	}
	return browserpane.Default
}

// webPaneHolder names a ws client for the pane control lock and the watcher
// list: its device (design 119 S1, design 120 S3), so every tab of one device
// is one holder and a device that reconnects is still the holder. A socket
// with no device (the owner door) is "conn:" and its connection id, which can
// never equal a device id (T2 ledger 1562 LOW-H).
func webPaneHolder(c *wsClient) string {
	if c == nil {
		return "conn:web"
	}
	if id := c.deviceID(); id != "" {
		return id
	}
	if c.sizeClientID == "" {
		return "conn:web"
	}
	return "conn:" + c.sizeClientID
}

// webPaneControlGraceDefault is how long a controller that disconnects keeps
// the pane's control lock (design 120 "Take control"): a phone that drops off
// the network and comes back keeps typing, and the agent waits at most this.
const webPaneControlGraceDefault = 30 * time.Second

// handleWebPaneCommand dispatches the webpane_* ws commands. All work that
// can block (launching Chromium, navigation, screenshots) runs off the
// readPump goroutine; results and errors are pushed as frames/error events.
func (s *Server) handleWebPaneCommand(c *wsClient, action string, data json.RawMessage) {
	var cmd struct {
		PaneID  string `json:"pane_id"`
		URL     string `json:"url"`
		Profile string `json:"profile"`
	}
	if json.Unmarshal(data, &cmd) != nil || cmd.PaneID == "" {
		return
	}

	holder := webPaneHolder(c)
	switch action {
	case "webpane_open":
		s.webPaneWatch(c, cmd.PaneID)
		go s.webPaneOpen(cmd.PaneID, cmd.URL, cmd.Profile)
	case "webpane_close":
		s.webPaneUnwatch(c, cmd.PaneID)
		s.webPaneCloseIfUnwatched(cmd.PaneID)
	case "webpane_take_control":
		if err := s.browsers().TakeControl(cmd.PaneID, holder); err != nil {
			s.pushWebPaneError(cmd.PaneID, err.Error())
			return
		}
		s.webPaneNoteControl(c, cmd.PaneID)
		s.sendWebPaneControl(c, cmd.PaneID)
		go s.webPanePushFrameFor(cmd.PaneID)
	case "webpane_release":
		s.browsers().ReleaseControl(cmd.PaneID, holder)
		s.sendWebPaneControl(c, cmd.PaneID)
		go s.webPanePushFrameFor(cmd.PaneID)
	case "webpane_navigate":
		go s.webPaneDo(holder, cmd.PaneID, "navigate", cmd.URL)
	case "webpane_back":
		go s.webPaneDo(holder, cmd.PaneID, "back", "")
	case "webpane_forward":
		go s.webPaneDo(holder, cmd.PaneID, "forward", "")
	case "webpane_reload":
		go s.webPaneDo(holder, cmd.PaneID, "reload", "")
	case "webpane_input":
		var in webPaneInputCmd
		if json.Unmarshal(data, &in) != nil {
			s.pushWebPaneError(cmd.PaneID, "malformed webpane_input command")
			return
		}
		go s.webPaneInput(holder, in)
	}
}

// webPaneWatch records c as watching paneID (B-7) until it closes the pane or
// disconnects. Runs on c's read goroutine, like every touch of c's maps.
func (s *Server) webPaneWatch(c *wsClient, paneID string) {
	if c == nil {
		return
	}
	if c.watchedPanes == nil {
		c.watchedPanes = map[string]func(){}
	}
	if _, ok := c.watchedPanes[paneID]; ok {
		return // a remount re-sends webpane_open
	}
	c.watchedPanes[paneID] = s.browsers().Watch(paneID, webPaneHolder(c))
}

func (s *Server) webPaneUnwatch(c *wsClient, paneID string) {
	if c == nil {
		return
	}
	if un := c.watchedPanes[paneID]; un != nil {
		un()
		delete(c.watchedPanes, paneID)
	}
}

// webPaneNoteControl remembers that c took paneID's control lock, so its
// disconnect hands control back to the agent.
// sendWebPaneControl answers take_control / release to that connection only:
// frames name the controller by holder id, which a client cannot know is its
// own, so this is how the client learns it holds the lock (B-7).
func (s *Server) sendWebPaneControl(c *wsClient, paneID string) {
	if c == nil {
		return
	}
	ctl := s.browsers().Controller(paneID)
	data, err := json.Marshal(map[string]interface{}{
		"type": "webpane_control",
		"data": map[string]interface{}{
			"pane_id":    paneID,
			"controller": ctl,                             // as on webpane_frame
			"yours":      ctl == "user:"+webPaneHolder(c), // this connection holds the lock
		},
	})
	if err != nil {
		return
	}
	c.trySend(data)
}

func (s *Server) webPaneNoteControl(c *wsClient, paneID string) {
	if c == nil {
		return
	}
	if c.controlPanes == nil {
		c.controlPanes = map[string]bool{}
	}
	c.controlPanes[paneID] = true
}

// releaseWebPanes drops a closing connection's watches at once, and its
// control locks after the grace (releaseWebPaneControlLater). A device whose
// row no longer checks (revoked, expired) or lost the browser scope was cut
// off, not dropped: its locks go at once.
func (s *Server) releaseWebPanes(c *wsClient) {
	if c == nil {
		return
	}
	holder := webPaneHolder(c)
	cutOff := false
	if id := c.deviceID(); id != "" {
		if dev, err := s.devices().Check(id); err != nil || !dev.Has("browser") {
			cutOff = true
		}
	}
	panes := map[string]bool{}
	for paneID, un := range c.watchedPanes {
		un()
		panes[paneID] = true
	}
	for paneID := range c.controlPanes {
		panes[paneID] = true
	}
	c.watchedPanes, c.controlPanes = nil, nil
	for paneID := range panes {
		if s.browsers().Controller(paneID) != "user:"+holder {
			continue
		}
		if cutOff {
			s.browsers().ReleaseControl(paneID, holder)
			s.webPanePushFrameFor(paneID)
			continue
		}
		s.releaseWebPaneControlLater(paneID, holder)
	}
}

// releaseDeviceWebPanes hands every pane device id controls back to the agent
// at once, with no grace ("" = every device): a revoke, a watch close or a
// lost browser scope cuts a device off, so neither the owner nor the agent
// waits on it (security-lead-rysh-code 15440 MED-1, T2 ledger 1562 M-1, M-2).
// On a close it runs before the sockets close.
func (s *Server) releaseDeviceWebPanes(id string) {
	ids := map[string]bool{}
	if id != "" {
		ids[id] = true
	} else {
		if rows, err := s.devices().List(); err == nil {
			for _, d := range rows {
				ids[d.ID] = true
			}
		}
		for _, c := range s.deviceConns() {
			if d := c.deviceID(); d != "" {
				ids[d] = true
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	for _, paneID := range s.browsers().ReleaseHolders(func(h string) bool { return ids[h] }) {
		s.webPanePushFrameFor(paneID)
	}
}

// releaseWebPaneControlLater hands paneID's control back to the agent once the
// grace has passed with no open socket of holder. A device that came back (or
// still has another tab open) keeps it and is checked again a grace later; a
// release or a new taker in between ends the wait.
func (s *Server) releaseWebPaneControlLater(paneID, holder string) {
	grace := s.webPaneControlGrace
	if grace <= 0 {
		grace = webPaneControlGraceDefault
	}
	time.AfterFunc(grace, func() {
		if s.browsers().Controller(paneID) != "user:"+holder {
			return
		}
		if s.webPaneHolderConnected(holder) {
			s.releaseWebPaneControlLater(paneID, holder)
			return
		}
		s.browsers().ReleaseControl(paneID, holder)
		s.webPanePushFrameFor(paneID)
	})
}

// webPaneHolderConnected reports whether a socket of holder that may still
// drive (browser scope, T2 ledger 1562 M-2) is open. Only a device comes back
// under the same holder; a connection id never does.
func (s *Server) webPaneHolderConnected(holder string) bool {
	for _, c := range s.deviceConns() {
		if c.deviceID() == holder && c.may("browser") {
			return true
		}
	}
	return false
}

// webPaneCloseIfUnwatched closes the web pane's session once no viewer is
// left; the browser itself stays open while the agent's executor holds it.
func (s *Server) webPaneCloseIfUnwatched(paneID string) {
	if len(s.browsers().Watchers(paneID)) == 0 {
		s.webPaneClose(paneID)
	}
}

func (s *Server) webPanePushFrameFor(paneID string) {
	s.webPaneMu.Lock()
	sess := s.webPanes[paneID]
	s.webPaneMu.Unlock()
	if sess != nil {
		s.pushWebPaneFrame(sess)
	}
}

// paneBrowserLaunch is the pane browser's launch: behind the pane's egress
// proxy, or not at all (design 120 S3b).
func paneBrowserLaunch(ctx context.Context, paneID string, start func(context.Context, cdp.LaunchOptions) (*cdp.Browser, error)) func(dir, url string) (browserpane.Browser, error) {
	return func(dir, url string) (browserpane.Browser, error) {
		return browserpane.LaunchPaneBrowser(paneID, func(proxyPort int, onDevToolsPort func(int)) (browserpane.Browser, error) {
			launchCtx, launchDone := context.WithTimeout(ctx, 45*time.Second)
			defer launchDone()
			b, err := start(launchCtx, cdp.LaunchOptions{UserDataDir: dir, Headless: true, URL: url, ProxyPort: proxyPort, OnDevToolsPort: onDevToolsPort})
			if err != nil {
				return nil, err
			}
			return b, nil
		})
	}
}

// webPaneOpen creates (or reuses) the server-side browser for a pane and
// starts its frame loop. Idempotent per pane+profile: reopening with the same
// profile keeps the live page (mirrors the Electron manager's reattach).
//
// The pane's browser is shared with the agent's executor (design 120 S1):
// opening a pane whose browser already runs attaches to it and only watches —
// url is used only when this open launches the browser, so a remount never
// navigates away from what the agent is doing.
func (s *Server) webPaneOpen(paneID, url, profile string) {
	wsPath, _ := s.workspaceInfo()
	launch := s.webPaneLaunch
	if launch == nil && cdp.FindChromium() == "" {
		wsPath = ""
	}
	if wsPath == "" {
		s.pushWebPaneError(paneID, "server-side web panes unavailable: this rysh server has no workspace/Chromium — use the desktop app for embedded pages")
		return
	}
	profile = browserinstance.SanitizeProfile(profile)

	s.webPaneMu.Lock()
	if s.webPanes == nil {
		s.webPanes = make(map[string]*webPaneSession)
	}
	if sess, ok := s.webPanes[paneID]; ok && sess.profile == profile {
		s.webPaneMu.Unlock()
		s.pushWebPaneFrame(sess)
		return
	} else if ok {
		// Profile changed: tear down and relaunch against the new partition.
		delete(s.webPanes, paneID)
		s.webPaneMu.Unlock()
		sess.close()
		s.webPaneMu.Lock()
	}
	sess := &webPaneSession{paneID: paneID, profile: profile}
	s.webPanes[paneID] = sess
	s.webPaneMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	if launch == nil {
		launch = paneBrowserLaunch(ctx, paneID, cdp.Launch)
	}
	lease, err := s.browsers().Acquire(paneID, profile, func() (browserpane.Browser, error) {
		return launch(webPaneProfileDir(wsPath, profile), url)
	})
	if err != nil {
		cancel()
		s.webPaneMu.Lock()
		if s.webPanes[paneID] == sess {
			delete(s.webPanes, paneID)
		}
		s.webPaneMu.Unlock()
		s.pushWebPaneError(paneID, fmt.Sprintf("server-side browser failed to start: %v", err))
		return
	}

	b := lease.Browser()
	sess.mu.Lock()
	sess.browser = b
	sess.dispatcher = b
	sess.cancel = cancel
	sess.lease = lease
	sess.mu.Unlock()

	s.pushWebPaneFrame(sess)
	go s.webPaneFrameLoop(ctx, sess)
}

// webPaneDo runs a navigation action on a pane's browser and pushes a fresh
// frame (or a visible error).
func (s *Server) webPaneDo(holder, paneID, action, url string) {
	s.webPaneMu.Lock()
	sess := s.webPanes[paneID]
	s.webPaneMu.Unlock()
	if sess == nil {
		s.pushWebPaneError(paneID, "no server-side browser for this pane — reopen the web pane")
		return
	}
	sess.mu.Lock()
	b := sess.browser
	sess.mu.Unlock()
	if b == nil {
		return
	}
	if err := s.browsers().UserInput(paneID, holder); err != nil {
		s.pushWebPaneError(paneID, err.Error())
		return
	}
	var params json.RawMessage
	if action == "navigate" {
		if url == "" {
			return
		}
		p, _ := json.Marshal(map[string]string{"url": url})
		params = p
	}
	if _, _, err := b.Do(action, params); err != nil {
		s.pushWebPaneError(paneID, fmt.Sprintf("%s failed: %v", action, err))
		return
	}
	s.pushWebPaneFrame(sess)
}

// webPaneClose tears down a pane's server-side browser.
func (s *Server) webPaneClose(paneID string) {
	s.webPaneMu.Lock()
	sess := s.webPanes[paneID]
	delete(s.webPanes, paneID)
	s.webPaneMu.Unlock()
	if sess != nil {
		sess.close()
	}
}

// closeAllWebPanes tears down every server-side browser (server Stop).
func (s *Server) closeAllWebPanes() {
	s.webPaneMu.Lock()
	sessions := s.webPanes
	s.webPanes = nil
	s.webPaneMu.Unlock()
	for _, sess := range sessions {
		sess.close()
	}
}

func (w *webPaneSession) close() {
	w.stopCast()
	w.mu.Lock()
	lease := w.lease
	cancel := w.cancel
	w.browser = nil
	w.dispatcher = nil
	w.cancel = nil
	w.lease = nil
	w.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if lease != nil {
		lease.Release() // closes the browser only if the agent does not hold it
	}
}

// A server-side browser used to live until an explicit webpane_close or the
// web server stopping — and no client sends webpane_close (remounts must not
// relaunch the page), so deleting the pane or closing every browser tab left a
// headless Chromium and this loop running for the life of the daemon (F-71).
// The loop now ends its session when the pane is gone, or when no stream
// client has been connected for webPaneIdleTimeout. Both are safe: clients
// re-send webpane_open on every mount and reconnect, which relaunches it, and
// the profile directory keeps cookies across the relaunch.
const (
	webPaneIdleTimeout = 10 * time.Minute
	webPaneCheckEvery  = 30 * time.Second
)

// webPaneFrameLoop pushes frames while the pane is watched — from the
// browser's screencast, or a screenshot roughly once a second when there is
// none — until the session closes or is reaped.
func (s *Server) webPaneFrameLoop(ctx context.Context, sess *webPaneSession) {
	ticker := time.NewTicker(webPaneFrameInterval)
	defer ticker.Stop()
	defer sess.stopCast()
	lastViewer := time.Now()
	lastCheck := time.Now()
	sess.mu.Lock()
	if sess.castReady == nil {
		sess.castReady = make(chan struct{}, 1)
	}
	ready := sess.castReady
	sess.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ready:
			s.pushCastFrame(sess)
		case now := <-ticker.C:
			sess.mu.Lock()
			gone := sess.browser == nil
			sess.mu.Unlock()
			if gone {
				return
			}
			if now.Sub(lastCheck) >= webPaneCheckEvery {
				lastCheck = now
				if reason := s.webPaneReapReason(sess.paneID, now.Sub(lastViewer)); reason != "" {
					slog.Info("webpane: closing server-side browser", "pane", sess.paneID, "reason", reason)
					s.webPaneCloseSession(sess)
					return
				}
			}
			if len(s.browsers().Watchers(sess.paneID)) == 0 {
				sess.stopCast()
				continue
			}
			lastViewer = now
			if sess.ensureCast() {
				s.refreshCastMeta(sess)
				continue
			}
			s.pushWebPaneFrame(sess)
		}
	}
}

// ensureCast starts the session browser's screencast unless it runs, failed
// before, or the browser cannot cast. It reports whether a cast now runs.
func (w *webPaneSession) ensureCast() bool {
	w.mu.Lock()
	if w.castStop != nil {
		w.mu.Unlock()
		return true
	}
	c, ok := w.browser.(webPaneCaster)
	if w.castFailed || !ok {
		w.mu.Unlock()
		return false
	}
	w.mu.Unlock()
	stop, err := c.StartScreencast(w.onCastFrame)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.castFailed = true
		slog.Warn("webpane: screencast failed, using screenshots", "pane", w.paneID, "err", err)
		return false
	}
	if w.browser == nil { // closed meanwhile
		stop()
		return false
	}
	w.castStop = stop
	return true
}

// onCastFrame keeps the latest frame and wakes the frame loop. It runs on the
// cdp read loop: no blocking, no browser calls.
func (w *webPaneSession) onCastFrame(img string, cssW, cssH float64) {
	w.mu.Lock()
	w.castImg, w.castW, w.castH = img, cssW, cssH
	ready := w.castReady
	w.mu.Unlock()
	if ready != nil {
		select {
		case ready <- struct{}{}:
		default:
		}
	}
}

// stopCast stops a running screencast (the last watcher left, or close).
func (w *webPaneSession) stopCast() {
	w.mu.Lock()
	stop := w.castStop
	w.castStop = nil
	w.castImg = ""
	w.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// pushCastFrame sends the latest screencast frame with the last probed
// url/title. Its CSS size becomes the input mapping space.
func (s *Server) pushCastFrame(sess *webPaneSession) {
	sess.mu.Lock()
	img, w, h := sess.castImg, sess.castW, sess.castH
	url, title := sess.url, sess.title
	if img != "" && w > 0 && h > 0 {
		sess.srcW, sess.srcH = w, h
	}
	casting := sess.castStop != nil
	sess.mu.Unlock()
	if img == "" || !casting {
		return
	}
	if w <= 0 || h <= 0 {
		w, h = sess.sourceSize()
	}
	s.sendWebPaneFrame(sess.paneID, url, title, img, w, h)
}

// refreshCastMeta probes url/title while a screencast runs (a static page
// sends no cast frames) and re-sends the last frame when either changed; with
// no cast frame yet it sends a screenshot frame so a viewer sees the page.
func (s *Server) refreshCastMeta(sess *webPaneSession) {
	sess.mu.Lock()
	b := sess.browser
	sess.mu.Unlock()
	if b == nil {
		return
	}
	url, title, _, _, ok := probeWebPane(b)
	if !ok {
		return
	}
	sess.mu.Lock()
	changed := url != sess.url || title != sess.title
	sess.url, sess.title = url, title
	have := sess.castImg != ""
	sess.mu.Unlock()
	switch {
	case !have:
		s.pushWebPaneFrame(sess)
	case changed:
		s.pushCastFrame(sess)
	}
}

// webPaneReapReason reports why a pane's server-side browser should close, or
// "" to keep it. A snapshot with a Partial tab cannot prove the pane is gone.
func (s *Server) webPaneReapReason(paneID string, unwatched time.Duration) string {
	if unwatched >= webPaneIdleTimeout {
		return "no viewer"
	}
	snap := s.snapshotMessageStructural()
	if snap == nil {
		return ""
	}
	for _, t := range snap.Tabs {
		if t.Partial {
			return ""
		}
	}
	for p := range domain.PanesInWorkspace(snap) {
		if p.ID == paneID {
			return ""
		}
	}
	return "pane closed"
}

// webPaneCloseSession closes sess and forgets it, unless the pane has since
// been reopened onto a different session.
func (s *Server) webPaneCloseSession(sess *webPaneSession) {
	s.webPaneMu.Lock()
	if s.webPanes[sess.paneID] == sess {
		delete(s.webPanes, sess.paneID)
	}
	s.webPaneMu.Unlock()
	sess.close()
}

// pushWebPaneFrame captures url/title + a JPEG screenshot and broadcasts a
// webpane_frame to stream clients.
func (s *Server) pushWebPaneFrame(sess *webPaneSession) {
	sess.mu.Lock()
	b := sess.browser
	sess.mu.Unlock()
	if b == nil {
		return
	}

	// Source dimensions ride along with url/title: they are the CSS-pixel
	// space input coordinates must be mapped into (webpane_input.go), and the
	// client needs them to hit-test against the frame's SOURCE size rather
	// than whatever size it scaled the image to.
	url, title, srcW, srcH, probed := probeWebPane(b)

	_, shot, err := b.Do("screenshot", json.RawMessage(`{"format":"jpeg","quality":55}`))
	if err != nil {
		return
	}
	if probed {
		sess.mu.Lock()
		sess.url, sess.title = url, title
		sess.mu.Unlock()
	}

	// Remember the source size so forwarded input can be mapped into it. Keep
	// the previous value if this probe failed — a stale-but-real size still
	// maps better than none, and none is a visible error.
	if srcW > 0 && srcH > 0 {
		sess.mu.Lock()
		sess.srcW, sess.srcH = srcW, srcH
		sess.mu.Unlock()
	} else {
		srcW, srcH = sess.sourceSize()
	}
	s.sendWebPaneFrame(sess.paneID, url, title, shot, srcW, srcH)
}

// probeWebPane reads the page's url, title and CSS viewport size.
func probeWebPane(b browserpane.Browser) (url, title string, w, h float64, ok bool) {
	raw, _, err := b.Do("execute_js", json.RawMessage(`{"code":"JSON.stringify({url:location.href,title:document.title,w:window.innerWidth,h:window.innerHeight})"}`))
	if err != nil {
		return "", "", 0, 0, false
	}
	var wrap struct {
		Result string `json:"result"`
	}
	if json.Unmarshal(raw, &wrap) != nil || wrap.Result == "" {
		return "", "", 0, 0, false
	}
	var pg struct {
		URL   string  `json:"url"`
		Title string  `json:"title"`
		W     float64 `json:"w"`
		H     float64 `json:"h"`
	}
	if json.Unmarshal([]byte(wrap.Result), &pg) != nil {
		return "", "", 0, 0, false
	}
	return pg.URL, pg.Title, pg.W, pg.H, true
}

// sendWebPaneFrame broadcasts one webpane_frame to stream clients.
func (s *Server) sendWebPaneFrame(paneID, url, title, shot string, srcW, srcH float64) {
	data, err := json.Marshal(map[string]interface{}{
		"type": "webpane_frame",
		"data": map[string]interface{}{
			"pane_id":       paneID,
			"url":           url,
			"title":         title,
			"screenshot":    shot, // base64 JPEG
			"source_width":  srcW, // hit-test against THESE, not the displayed size
			"source_height": srcH,
			"controller":    s.browsers().Controller(paneID), // "agent" | "user:<holder>"
			"watchers":      s.browsers().Watchers(paneID),   // B-7
		},
	})
	if err != nil {
		return
	}
	s.hub.sendWhere(data, func(c *wsClient) bool { return c.streamContent })
}

// pushWebPaneError surfaces a web-pane failure in the UI (fail visible).
func (s *Server) pushWebPaneError(paneID, errMsg string) {
	data, err := json.Marshal(map[string]interface{}{
		"type": "webpane_error",
		"data": map[string]interface{}{"pane_id": paneID, "error": errMsg},
	})
	if err != nil {
		return
	}
	s.hub.sendAll(data)
}
