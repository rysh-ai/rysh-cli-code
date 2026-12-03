// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// fakeWorkspace answers MsgCLIRyshCommand on ws.inbox and records the commands.
func fakeWorkspace(t *testing.T, nc *nats.Conn, reply func(cmd *msg.MsgCLIRyshCommand) msg.MsgCLIResponse) *[]msg.MsgCLIRyshCommand {
	t.Helper()
	var mu sync.Mutex
	var got []msg.MsgCLIRyshCommand
	_, err := nc.Subscribe(msg.T("ws", "inbox"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagCLIRyshCommand || env.ReplyTo == "" {
			return
		}
		var cmd msg.MsgCLIRyshCommand
		_ = json.Unmarshal(env.Payload, &cmd)
		mu.Lock()
		got = append(got, cmd)
		mu.Unlock()
		payload, _ := json.Marshal(reply(&cmd))
		out, _ := json.Marshal(msg.NATSEnvelope{TypeTag: msg.TagCLIResponse, Payload: payload})
		_ = nc.Publish(env.ReplyTo, out)
	})
	if err != nil {
		t.Fatal(err)
	}
	return &got
}

func TestCheckpointAPIList(t *testing.T) {
	_, nc, r := newControlTestServer(t)
	got := fakeWorkspace(t, nc, func(*msg.MsgCLIRyshCommand) msg.MsgCLIResponse {
		return msg.MsgCLIResponse{OK: true, Output: `[{"n":1,"label":"turn 3","time":"2026-11-19T10:00:00Z"}]`}
	})
	req := httptest.NewRequest(http.MethodGet, "/api/control/panes/pane-1/checkpoints", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"label":"turn 3"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if len(*got) != 1 || (*got)[0].PaneID != "pane-1" || (*got)[0].Command != "checkpoint list --json" || !(*got)[0].Quiet {
		t.Errorf("command sent = %+v", *got)
	}
}

func TestCheckpointAPIRestoreNeedsControlMode(t *testing.T) {
	s, nc, r := newControlTestServer(t)
	got := fakeWorkspace(t, nc, func(*msg.MsgCLIRyshCommand) msg.MsgCLIResponse {
		return msg.MsgCLIResponse{OK: true, Output: `{"restored_to":2}`}
	})
	post := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := post("/api/control/panes/pane-1/checkpoints/2/restore"); w.Code != http.StatusForbidden {
		t.Fatalf("restore without control mode: %d", w.Code)
	}
	if len(*got) != 0 {
		t.Fatal("a refused restore reached the workspace")
	}
	s.SetControl(true)
	if w := post("/api/control/panes/pane-1/checkpoints/x/restore"); w.Code != http.StatusBadRequest {
		t.Errorf("bad checkpoint number: %d", w.Code)
	}
	w := post("/api/control/panes/pane-1/checkpoints/2/restore")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "restored_to") {
		t.Fatalf("restore: %d %s", w.Code, w.Body.String())
	}
	if len(*got) != 1 || (*got)[0].Command != "checkpoint restore 2 --json" || (*got)[0].PaneID != "pane-1" {
		t.Errorf("command sent = %+v", *got)
	}
}
