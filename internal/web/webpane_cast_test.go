// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
)

// castBrowser is a shareBrowser that also screencasts (cdp.Browser does).
type castBrowser struct {
	shareBrowser
	startErr error

	cmu     sync.Mutex
	onFrame func(string, float64, float64)
	starts  atomic.Int32
	stops   atomic.Int32
	shots   atomic.Int32
}

func (f *castBrowser) Do(action string, params json.RawMessage) (json.RawMessage, string, error) {
	if action == "screenshot" {
		f.shots.Add(1)
	}
	return f.shareBrowser.Do(action, params)
}

func (f *castBrowser) StartScreencast(onFrame func(string, float64, float64)) (func(), error) {
	f.starts.Add(1)
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.cmu.Lock()
	f.onFrame = onFrame
	f.cmu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.stops.Add(1)
			f.cmu.Lock()
			f.onFrame = nil
			f.cmu.Unlock()
		})
	}, nil
}

func (f *castBrowser) frame(data string, w, h float64) bool {
	f.cmu.Lock()
	fn := f.onFrame
	f.cmu.Unlock()
	if fn == nil {
		return false
	}
	fn(data, w, h)
	return true
}

// Design 120 S1: while a pane is watched, its frames come from the browser's
// screencast (no screenshot per tick); the screencast stops when the last
// watcher leaves.
func TestWebPaneFramesComeFromTheScreencastWhileWatched(t *testing.T) {
	reg := browserpane.New()
	fb := &castBrowser{}
	_, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return fb, nil })

	conn := dialStreamWS(t, port)
	sendWSCommand(t, conn, "webpane_open", map[string]any{"pane_id": "p1"})
	readPaneFrame(t, conn, "p1", func(map[string]any) bool { return true })
	waitPane(t, "the screencast to start", func() bool { return fb.starts.Load() == 1 })

	if !fb.frame("CAST1", 640, 480) {
		t.Fatal("no screencast callback")
	}
	f := readPaneFrame(t, conn, "p1", func(f map[string]any) bool { return f["screenshot"] == "CAST1" })
	if f["source_width"] != 640.0 || f["source_height"] != 480.0 || f["controller"] != "agent" {
		t.Fatalf("cast frame = %v, want source 640x480 and the controller", f)
	}
	if w, _ := f["watchers"].([]any); len(w) != 1 {
		t.Fatalf("cast frame watchers = %v", f["watchers"])
	}

	shots := fb.shots.Load()
	time.Sleep(3 * webPaneFrameInterval)
	if n := fb.shots.Load(); n != shots {
		t.Fatalf("%d screenshots taken while the screencast ran", n-shots)
	}
	if fb.starts.Load() != 1 {
		t.Fatalf("screencast started %d times", fb.starts.Load())
	}

	sendWSCommand(t, conn, "webpane_close", map[string]any{"pane_id": "p1"})
	waitPane(t, "the screencast to stop with the last watcher", func() bool { return fb.stops.Load() == 1 })
}

// A screencast that cannot start falls back to the screenshot loop.
func TestWebPaneFallsBackToScreenshotsWhenTheScreencastFails(t *testing.T) {
	reg := browserpane.New()
	fb := &castBrowser{startErr: errors.New("no screencast")}
	_, port := newWebPaneShareServer(t, reg, func(string, string) (browserpane.Browser, error) { return fb, nil })

	conn := dialStreamWS(t, port)
	sendWSCommand(t, conn, "webpane_open", map[string]any{"pane_id": "p1"})
	waitPane(t, "a screencast attempt", func() bool { return fb.starts.Load() >= 1 })
	shots := fb.shots.Load()
	waitPane(t, "screenshot frames after the failed screencast", func() bool { return fb.shots.Load() >= shots+2 })
	readPaneFrame(t, conn, "p1", func(f map[string]any) bool { return f["screenshot"] == "AAAA" })
	if n := fb.starts.Load(); n != 1 {
		t.Fatalf("a failed screencast was retried %d times", n)
	}
}
