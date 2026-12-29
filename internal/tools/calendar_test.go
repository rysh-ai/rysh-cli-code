// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

const calPlaceholder = "RYSHPH-cal-0001"

type calSrv struct {
	srv    *httptest.Server
	method []string
	path   []string
	auth   []string
	body   []string
	status int
	answer string
}

func newCalSrv(t *testing.T) *calSrv {
	t.Helper()
	s := &calSrv{status: http.StatusOK, answer: `{"connected":true}`}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.method, s.path, s.auth, s.body = append(s.method, r.Method), append(s.path, r.URL.Path), append(s.auth, r.Header.Get("Authorization")), append(s.body, string(b))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = io.WriteString(w, s.answer)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func calEnv(base string) func(string) (string, bool) {
	m := map[string]string{CalendarTokenEnv: calPlaceholder, CalendarBaseEnv: base}
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func calRun(t *testing.T, tool *CalendarTool, p map[string]any) *ToolOutput {
	t.Helper()
	b, _ := json.Marshal(p)
	out, err := tool.Execute(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCalendarToolFromEnv(t *testing.T) {
	if CalendarToolFromEnv(calEnv("http://10.0.0.1:7777/c/assistant_calendar_token")) == nil {
		t.Fatal("both variables set: no tool")
	}
	for name, env := range map[string]func(string) (string, bool){
		"none": func(string) (string, bool) { return "", false },
		"no token": func(k string) (string, bool) {
			if k == CalendarBaseEnv {
				return "http://10.0.0.1:7777/c/x", true
			}
			return "", false
		},
		"no base": func(k string) (string, bool) {
			if k == CalendarTokenEnv {
				return calPlaceholder, true
			}
			return "", false
		},
		"bad base":  calEnv("file:///etc/passwd"),
		"no host":   calEnv("http:///c/x"),
		"with user": calEnv("http://u:p@10.0.0.1/c/x"),
	} {
		if CalendarToolFromEnv(env) != nil {
			t.Errorf("%s: a tool was built", name)
		}
	}
}

func TestCalendarToolCallsTheProxyRoutes(t *testing.T) {
	s := newCalSrv(t)
	tool := CalendarToolFromEnv(calEnv(s.srv.URL + "/c/assistant_calendar_token"))
	if tool == nil {
		t.Fatal("no tool")
	}
	if sp := tool.Spec(); sp.Name != "calendar" || len(sp.Parameters) == 0 || sp.Description == "" {
		t.Fatalf("spec: %+v", sp)
	}
	out := calRun(t, tool, map[string]any{"action": "status"})
	if (out.Error != "") || !strings.HasPrefix(out.Content, CalendarDataLabel) || !strings.Contains(out.Content, `"connected":true`) {
		t.Fatalf("status: %+v", out)
	}
	s.answer = `{"busy":[]}`
	calRun(t, tool, map[string]any{"action": "freebusy", "from": "2026-12-21T09:00:00Z", "to": "2026-12-21T17:00:00Z"})
	s.answer = `{"slots":[]}`
	calRun(t, tool, map[string]any{"action": "propose", "from": "2026-12-21T09:00:00Z", "to": "2026-12-21T17:00:00Z", "duration_min": 30, "count": 3})
	s.status, s.answer = http.StatusAccepted, `{"approval_ref":"apr_1","draft":{"title":"Intro"}}`
	out = calRun(t, tool, map[string]any{"action": "book", "title": "Intro", "start": "2026-12-21T10:00:00Z", "end": "2026-12-21T10:30:00Z", "attendees": []string{"a@example.com"}})
	if (out.Error != "") || !strings.Contains(out.Content, "apr_1") || !strings.Contains(strings.ToLower(out.Content), "owner") {
		t.Fatalf("book: %+v, want the held ref and that the owner confirms", out)
	}
	want := [][2]string{{"GET", "/c/assistant_calendar_token/api/v1/assistant/calendar"}, {"POST", "/c/assistant_calendar_token/api/v1/assistant/calendar/freebusy"},
		{"POST", "/c/assistant_calendar_token/api/v1/assistant/calendar/propose"}, {"POST", "/c/assistant_calendar_token/api/v1/assistant/calendar/events"}}
	if len(s.path) != len(want) {
		t.Fatalf("calls %v", s.path)
	}
	for i, w := range want {
		if s.method[i] != w[0] || s.path[i] != w[1] || s.auth[i] != "Bearer "+calPlaceholder {
			t.Errorf("call %d: %s %s auth %q, want %s %s with the placeholder", i, s.method[i], s.path[i], s.auth[i], w[0], w[1])
		}
	}
	var prop map[string]any
	_ = json.Unmarshal([]byte(s.body[2]), &prop)
	if prop["duration_min"] != float64(30) || prop["count"] != float64(3) || prop["from"] != "2026-12-21T09:00:00Z" {
		t.Errorf("propose body: %s", s.body[2])
	}
	var ev map[string]any
	_ = json.Unmarshal([]byte(s.body[3]), &ev)
	if ev["title"] != "Intro" || ev["approval"] != nil && ev["approval"].(map[string]any)["mode"] == "ai" {
		t.Errorf("book body: %s (never ai mode)", s.body[3])
	}
}

func TestCalendarToolRefusesBadInputAndSurfacesErrors(t *testing.T) {
	s := newCalSrv(t)
	tool := CalendarToolFromEnv(calEnv(s.srv.URL + "/c/x"))
	for name, p := range map[string]map[string]any{
		"unknown action":  {"action": "delete"},
		"freebusy no to":  {"action": "freebusy", "from": "2026-12-21T09:00:00Z"},
		"bad time":        {"action": "propose", "from": "monday", "to": "2026-12-21T17:00:00Z", "duration_min": 30, "count": 1},
		"propose no dur":  {"action": "propose", "from": "2026-12-21T09:00:00Z", "to": "2026-12-21T17:00:00Z", "count": 1},
		"book no title":   {"action": "book", "start": "2026-12-21T10:00:00Z", "end": "2026-12-21T10:30:00Z"},
		"book end before": {"action": "book", "title": "x", "start": "2026-12-21T10:30:00Z", "end": "2026-12-21T10:00:00Z"},
	} {
		if out := calRun(t, tool, p); !(out.Error != "") {
			t.Errorf("%s: %+v, want an error", name, out)
		}
	}
	if len(s.path) != 0 {
		t.Fatalf("a refused call reached the server: %v", s.path)
	}
	s.status, s.answer = http.StatusForbidden, `{"error":"outside-prefix"}`
	if out := calRun(t, tool, map[string]any{"action": "status"}); !(out.Error != "") || strings.Contains(out.Content, calPlaceholder) {
		t.Fatalf("403: %+v, want an error without the placeholder", out)
	}
	s.status, s.answer = http.StatusFound, ``
	if out := calRun(t, tool, map[string]any{"action": "status"}); !(out.Error != "") {
		t.Fatalf("3xx: %+v, want an error (no redirect followed)", out)
	}
	s.status, s.answer = http.StatusOK, `{"x":"`+strings.Repeat("a", 200<<10)+`"}`
	if out := calRun(t, tool, map[string]any{"action": "status"}); !(out.Error != "") {
		t.Fatalf("an oversized answer was returned (%d bytes)", len(out.Content))
	}
}

// ASSIST-BOOK (founder 2026-12-27 13:24:03Z): the assistant books without asking; the server's gate (the owner's
// "who books meetings", default the assistant) decides whether a booking goes in at once or is held. Unparsable
// input or an unknown action still asks.
func TestCalendarToolApproval(t *testing.T) {
	tool := CalendarToolFromEnv(calEnv("http://10.0.0.1:7777/c/x"))
	for _, a := range []string{"status", "freebusy", "propose", "book"} {
		if tool.RequiresApproval(json.RawMessage(`{"action":"` + a + `"}`)) {
			t.Errorf("%s asks for approval", a)
		}
	}
	for _, in := range []string{`not json`, `{"action":"delete"}`, `{}`} {
		if !tool.RequiresApproval(json.RawMessage(in)) {
			t.Errorf("%s does not ask", in)
		}
	}
}

// A booked meeting (201) says so; the tool tells the model to book a slot propose answered.
func TestCalendarToolSaysBookedAndProposeFirst(t *testing.T) {
	s := newCalSrv(t)
	tool := CalendarToolFromEnv(calEnv(s.srv.URL + "/c/assistant_calendar_token"))
	if d := tool.Spec().Description; !strings.Contains(d, "propose") || strings.Contains(d, "only a draft") {
		t.Fatalf("description %q", d)
	}
	s.status, s.answer = http.StatusCreated, `{"event_ref":"evr_1","notice":true}`
	out := calRun(t, tool, map[string]any{"action": "book", "title": "Focus", "start": "2026-12-21T10:00:00Z", "end": "2026-12-21T10:30:00Z"})
	if out.Error != "" || !strings.Contains(out.Content, "evr_1") || !strings.Contains(out.Content, "booked") {
		t.Fatalf("book 201: %+v, want the ref and that it is booked", out)
	}
}

// SC-E9: the calendar routes are on a rysh server, so local-only mode sends nothing, for every action.
func TestCalendarToolSendsNothingInLocalOnlyMode(t *testing.T) {
	t.Setenv(localonly.EnvVar, "1")
	s := newCalSrv(t)
	tool := CalendarToolFromEnv(calEnv(s.srv.URL))
	for _, p := range []map[string]any{
		{"action": "status"},
		{"action": "freebusy", "from": "2027-01-04T09:00:00Z", "to": "2027-01-04T17:00:00Z"},
		{"action": "propose", "from": "2027-01-04T09:00:00Z", "to": "2027-01-04T17:00:00Z", "duration_min": 30, "count": 2},
		{"action": "book", "title": "Intro", "start": "2027-01-04T10:00:00Z", "end": "2027-01-04T10:30:00Z"},
	} {
		out := calRun(t, tool, p)
		if out.Error == "" || !strings.Contains(out.Error, "local-only") {
			t.Errorf("%v in local-only mode: %+v, want a local-only refusal", p["action"], out)
		}
	}
	if len(s.path) != 0 {
		t.Fatalf("local-only mode sent %d calendar calls", len(s.path))
	}
}
