// SPDX-License-Identifier: Apache-2.0

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// ISSUE-BROWSE: the desktop app's issue list and assign-to-rysh go through
// ##trigger issues / assign on the workspace; tokens never leave it.

func TestIssuesAPIList(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	got := fakeWorkspace(t, nc, func(*msg.MsgCLIRyshCommand) msg.MsgCLIResponse {
		return msg.MsgCLIResponse{OK: true, Output: `{"hosts":[],"issues":[]}`}
	})
	for path, want := range map[string]string{
		"/api/control/issues":           "trigger issues --json",
		"/api/control/issues?refresh=1": "trigger issues --json --refresh",
	} {
		*got = nil
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"hosts"`) {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if len(*got) != 1 || (*got)[0].Command != want || (*got)[0].PaneID != "" || !(*got)[0].Quiet {
			t.Errorf("%s: command sent = %+v", path, *got)
		}
	}
}

func TestIssuesAPIAssign(t *testing.T) {
	s, nc, r := newControlTestServer(t)
	got := fakeWorkspace(t, nc, func(*msg.MsgCLIRyshCommand) msg.MsgCLIResponse {
		return msg.MsgCLIResponse{OK: true, Output: `{"status":"sending"}`}
	})
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/control/issues/assign", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := post(`{"trigger":"gh","ref":"#12"}`); w.Code != http.StatusForbidden {
		t.Fatalf("assign without control mode: %d", w.Code)
	}
	s.SetControl(true)
	for _, bad := range []string{
		`{"trigger":"gh","ref":"12"}`,
		`{"trigger":"gh","ref":"#0"}`,
		`{"trigger":"gh x","ref":"#12"}`,
		`{"trigger":"gh;rm","ref":"#12"}`,
		`{"trigger":"","ref":"#12"}`,
		`{"trigger":"gh","ref":"#12 --json --refresh"}`,
		`{"trigger":"gh","ref":"#12","extra":1}`,
		`nope`,
	} {
		if w := post(bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, w.Code)
		}
	}
	if len(*got) != 0 {
		t.Fatalf("a refused assign reached the workspace: %+v", *got)
	}
	w := post(`{"trigger":"gh","ref":"#12"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "sending") {
		t.Fatalf("assign: %d %s", w.Code, w.Body.String())
	}
	if len(*got) != 1 || (*got)[0].Command != "trigger assign gh #12 --json" || (*got)[0].PaneID != "" {
		t.Errorf("command sent = %+v", *got)
	}
}
