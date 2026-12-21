// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// PANE-HANDOFF FE-5 (v0.2.30): ##boat back is off while security-lead row
// 2168 (PH-1, PH-2) holds what a sandbox's archive may write here. It refuses
// before any call to the server, so the session stays whole in its sandbox,
// and it writes nothing here.
func TestBoatBackIsOffUntilTheHoldIsFixed(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	t.Setenv("RYSH_HOSTED_DIR", t.TempDir())
	w := &WorkspaceActor{}
	w.cfg.Upstream.Enabled = true
	w.cfg.Upstream.URL = srv.URL
	w.cfg.Upstream.APIKey = "rysh_test_boat_back_off_key"
	w.cfg.Upstream.Workspace = "ws-1"
	into := filepath.Join(t.TempDir(), "into")

	for _, args := range [][]string{{"back", backSBX, "--into", into}, {"back", "--into"}} {
		var out strings.Builder
		err := w.handleBoatCommand(&out, "", args)
		if err == nil || !strings.Contains(err.Error(), "##boat back is off in this release") {
			t.Errorf("##boat %s: err = %v, want the hold's refusal", strings.Join(args, " "), err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if n := hits.Load(); n != 0 {
		t.Errorf("the server got %d calls: the way back must refuse before any", n)
	}
	if _, err := os.Stat(into); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the way back wrote %s (stat: %v)", into, err)
	}
}

// While it is off, nothing offers ##boat back (5c3a1839 row 2175 PO-1): not
// the usage, and not the hand-over after a move, with or without the move's
// record kept.
func TestNothingOffersBoatBackWhileItIsOff(t *testing.T) {
	if strings.Contains(boatUsage, "##boat back") {
		t.Errorf("the usage offers ##boat back: %s", boatUsage)
	}
	m, err := bpPlan(t).Manifest()
	if err != nil {
		t.Fatal(err)
	}
	const pane = "11111111-2222-4333-8444-555555555555"
	for _, sandbox := range []string{backSBX, "not a sandbox id"} { // the second: the record is not kept
		t.Setenv("RYSH_HOSTED_DIR", t.TempDir())
		nc := startInProcessNATS(t)
		w := &WorkspaceActor{pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())}
		rec := recordSubject(t, nc, msg.T("pane", ">"))
		w.onBoatMoved(&boatMovedMsg{sourcePane: "src-pane", pane: "bp-pane", manifest: m,
			res: boatMoveResult{Sandbox: hosted.Sandbox{ID: sandbox}, RemotePane: pane}})
		settle(t, nc)
		_, payloads := rec.seen()
		handOver := false
		for _, p := range payloads {
			handOver = handOver || strings.Contains(string(p), "moved to Boat")
			if strings.Contains(string(p), "##boat back") {
				t.Errorf("sandbox %q: the hand-over offers ##boat back: %s", sandbox, p)
			}
		}
		if !handOver {
			t.Errorf("sandbox %q: no hand-over was sent (%d messages)", sandbox, len(payloads))
		}
	}
}
