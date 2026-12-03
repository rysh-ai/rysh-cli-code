// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// ARCH (0.2.22): the archived list is a read; archive and unarchive are
// control-mode writes, each the pane's own ##pane command over the bus.
func TestArchiveAPIListIsARead(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	got := fakeWorkspace(t, nc, func(*msg.MsgCLIRyshCommand) msg.MsgCLIResponse {
		return msg.MsgCLIResponse{OK: true, Output: `{"panes":[{"id":"pane-2","archived_at":"2026-11-22T18:00:00Z"}]}`}
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/control/archived", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"id":"pane-2"`) {
		t.Fatalf("archived list: %d %s", w.Code, w.Body.String())
	}
	if len(*got) != 1 || (*got)[0].Command != "pane archived --json" || !(*got)[0].Quiet {
		t.Errorf("command sent = %+v", *got)
	}
}

func TestArchiveAPIWritesNeedControlMode(t *testing.T) {
	s, nc, r := newControlTestServer(t)
	got := fakeWorkspace(t, nc, func(c *msg.MsgCLIRyshCommand) msg.MsgCLIResponse {
		if strings.HasPrefix(c.Command, "pane unarchive") {
			return msg.MsgCLIResponse{OK: false, Error: `pane "pane-1" is not archived`}
		}
		return msg.MsgCLIResponse{OK: true, Output: `{"id":"pane-1","archived":true,"archived_at":"2026-11-22T18:00:00Z"}`}
	})
	post := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		return w
	}
	for _, p := range []string{"/api/control/panes/pane-1/archive", "/api/control/panes/pane-1/unarchive"} {
		if w := post(p); w.Code != http.StatusForbidden {
			t.Fatalf("%s without control mode: %d", p, w.Code)
		}
	}
	if len(*got) != 0 {
		t.Fatal("a refused archive reached the workspace")
	}
	s.SetControl(true)
	if w := post("/api/control/panes/..%2Fx/archive"); w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
		t.Errorf("bad pane id: %d", w.Code)
	}
	w := post("/api/control/panes/pane-1/archive")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"archived":true`) {
		t.Fatalf("archive: %d %s", w.Code, w.Body.String())
	}
	if c := (*got)[len(*got)-1]; c.Command != "pane archive --pane pane-1 --json" || c.PaneID != "pane-1" {
		t.Errorf("command sent = %+v", c)
	}
	if w := post("/api/control/panes/pane-1/unarchive"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "not archived") {
		t.Fatalf("unarchive refusal: %d %s", w.Code, w.Body.String())
	}
	if c := (*got)[len(*got)-1]; c.Command != "pane unarchive --pane pane-1 --json" {
		t.Errorf("command sent = %+v", c)
	}
}
