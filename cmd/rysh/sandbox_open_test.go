// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// SM-1 (design 149 §4): a sandbox's work session, used from the phone. The
// client prints the FL-3 link (`/fleet/?ws=..&sandbox=..`, ids only) once the
// server says the web relay serves this sandbox and its work session answers,
// and `sandbox open` opens it, waking an asleep sandbox only when asked.

const sm1Key = "test-only-not-a-credential"

// sm1Server is a fake hosted server for one sandbox, abc12345 in ws1.
type sm1Server struct {
	mu       sync.Mutex
	state    string   // state on GET (and on create/resume answers)
	webRelay bool     // web_relay on every answer
	sessions []string // work_session on successive GETs; the last repeats
	gets     int
	resumes  int
}

func (f *sm1Server) view(withSession bool) map[string]any {
	v := map[string]any{"id": "abc12345", "name": "n", "state": f.state, "size": "default"}
	if f.webRelay {
		v["web_relay"] = true
	}
	if withSession && len(f.sessions) > 0 {
		i := f.gets - 1
		if i >= len(f.sessions) {
			i = len(f.sessions) - 1
		}
		if s := f.sessions[i]; s != "" {
			v["work_session"] = s
		}
	}
	return v
}

func (f *sm1Server) start(t *testing.T) *hosted.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sm1Key {
			w.WriteHeader(401)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		base := "/api/v1/workspaces/ws1/sandboxes"
		var v map[string]any
		switch {
		case r.Method == "POST" && r.URL.Path == base:
			f.state = "running"
			v = f.view(false)
		case r.Method == "POST" && r.URL.Path == base+"/abc12345/resume":
			f.resumes++
			f.state = "running"
			v = f.view(false)
		case r.Method == "GET" && r.URL.Path == base+"/abc12345":
			f.gets++
			v = f.view(true)
		default:
			w.WriteHeader(404)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	return &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: sm1Key, WorkspaceID: "ws1"}}
}

// sm1Fast shortens the waits and records what the browser opener was given.
func sm1Fast(t *testing.T) *[]string {
	t.Helper()
	oldPoll, oldWait, oldOpen := sandboxPollEvery, sandboxSessionWaitMax, sandboxOpener
	sandboxPollEvery, sandboxSessionWaitMax = time.Millisecond, 200*time.Millisecond
	var opened []string
	sandboxOpener = func(u string) error { opened = append(opened, u); return nil }
	t.Cleanup(func() { sandboxPollEvery, sandboxSessionWaitMax, sandboxOpener = oldPoll, oldWait, oldOpen })
	return &opened
}

func sm1Link(c *hosted.Client) string {
	return c.URL + "/fleet/?ws=ws1&sandbox=abc12345"
}

// (a) The C-1 block is printed iff the server says web_relay; the link holds
// the two ids and nothing else (no key, no token-shaped value).
func TestSandboxCreatePrintsTheOpenLinkOnlyWithWebRelay(t *testing.T) {
	sm1Fast(t)
	f := &sm1Server{webRelay: true, sessions: []string{"up"}}
	c := f.start(t)
	var out, errb bytes.Buffer
	code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "create"}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("create: code=%d err=%v stderr=%q", code, err, errb.String())
	}
	if !strings.Contains(out.String(), "Open it from your phone") || !strings.Contains(out.String(), "Link: "+sm1Link(c)+"\n") {
		t.Errorf("create with web_relay: stdout lacks the open block with link %s:\n%s", sm1Link(c), out.String())
	}
	u, perr := url.Parse(sm1Link(c))
	if perr != nil || !reflect.DeepEqual(u.Query(), url.Values{"ws": {"ws1"}, "sandbox": {"abc12345"}}) {
		t.Errorf("link query = %v, want ws and sandbox only", u.Query())
	}
	if strings.Contains(out.String()+errb.String(), sm1Key) {
		t.Error("the api key reached the output")
	}

	f2 := &sm1Server{sessions: []string{"up"}}
	c2 := f2.start(t)
	out.Reset()
	errb.Reset()
	code, err = sandboxDo(context.Background(), c2, sandboxArgs{Sub: "create"}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("create without relay: code=%d err=%v", code, err)
	}
	if strings.Contains(out.String()+errb.String(), "/fleet/") || strings.Contains(out.String(), "Open it from your phone") {
		t.Errorf("create without web_relay printed a link:\n%s%s", out.String(), errb.String())
	}
	// (c, second half) no wait on the work session without web_relay.
	if f2.gets != 0 {
		t.Errorf("create without web_relay read the sandbox %d times, want 0 (no session wait)", f2.gets)
	}
}

// (c) create waits for work_session up (absent = not ready), and at the cap
// says so and exits 0 with no link.
func TestSandboxCreateWaitsForTheWorkSession(t *testing.T) {
	sm1Fast(t)
	f := &sm1Server{webRelay: true, sessions: []string{"", "starting", "up"}}
	c := f.start(t)
	var out, errb bytes.Buffer
	code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "create"}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("create: code=%d err=%v", code, err)
	}
	if f.gets != 3 {
		t.Errorf("GETs = %d, want 3 (absent, starting, up)", f.gets)
	}
	if !strings.Contains(out.String(), "Link: "+sm1Link(c)) {
		t.Errorf("no link after the session came up:\n%s", out.String())
	}

	g := &sm1Server{webRelay: true, sessions: []string{"starting"}}
	cg := g.start(t)
	out.Reset()
	errb.Reset()
	code, err = sandboxDo(context.Background(), cg, sandboxArgs{Sub: "create"}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("create at the cap: code=%d err=%v, want 0 (the sandbox is usable)", code, err)
	}
	if !strings.Contains(errb.String(), "its rysh session is not answering yet") || !strings.Contains(errb.String(), "sandbox open abc12345") {
		t.Errorf("at the cap: stderr lacks the not-answering line:\n%s", errb.String())
	}
	if strings.Contains(out.String(), "/fleet/") {
		t.Errorf("at the cap a link was printed:\n%s", out.String())
	}
}

// (d) --json carries open_url: the link with web_relay, empty without.
func TestSandboxCreateJSONOpenURL(t *testing.T) {
	sm1Fast(t)
	for _, relay := range []bool{true, false} {
		f := &sm1Server{webRelay: relay, sessions: []string{"up"}}
		c := f.start(t)
		var out, errb bytes.Buffer
		if code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "create", JSON: true}, nil, &out, &errb); err != nil || code != 0 {
			t.Fatalf("relay=%v: code=%d err=%v", relay, code, err)
		}
		var got map[string]any
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("relay=%v: stdout is not one JSON object: %v\n%s", relay, err, out.String())
		}
		want := ""
		if relay {
			want = sm1Link(c)
		}
		if u, ok := got["open_url"].(string); !ok || u != want {
			t.Errorf("relay=%v: open_url = %#v, want %q", relay, got["open_url"], want)
		}
		if got["id"] != "abc12345" {
			t.Errorf("relay=%v: the sandbox fields are gone from the JSON: %v", relay, got)
		}
	}
}

// (b) open: a running sandbox prints and opens the link; an asleep one prints
// the asleep line and exits 3 without opening; --wake resumes once, then opens.
func TestSandboxOpen(t *testing.T) {
	opened := sm1Fast(t)
	f := &sm1Server{state: "running", webRelay: true, sessions: []string{"up"}}
	c := f.start(t)
	var out, errb bytes.Buffer
	code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "open", ID: "abc12345"}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("open: code=%d err=%v stderr=%q", code, err, errb.String())
	}
	if !strings.Contains(out.String(), sm1Link(c)) || !reflect.DeepEqual(*opened, []string{sm1Link(c)}) {
		t.Errorf("open: stdout %q, opened %v; want the link printed and opened once", out.String(), *opened)
	}

	*opened = nil
	out.Reset()
	if code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "open", ID: "abc12345", NoOpen: true}, nil, &out, &errb); err != nil || code != 0 {
		t.Fatalf("open --no-open: code=%d err=%v", code, err)
	}
	if !strings.Contains(out.String(), sm1Link(c)) || len(*opened) != 0 {
		t.Errorf("--no-open: stdout %q, opened %v; want printed only", out.String(), *opened)
	}

	a := &sm1Server{state: "suspended", webRelay: true, sessions: []string{"up"}}
	ca := a.start(t)
	out.Reset()
	errb.Reset()
	code, err = sandboxDo(context.Background(), ca, sandboxArgs{Sub: "open", ID: "abc12345"}, nil, &out, &errb)
	if code != 3 || err != nil {
		t.Errorf("open asleep: code=%d err=%v, want 3 and no error", code, err)
	}
	if !strings.Contains(errb.String(), "sandbox abc12345 is asleep") || !strings.Contains(errb.String(), "sandbox open abc12345 --wake") {
		t.Errorf("open asleep: stderr lacks the asleep line:\n%s", errb.String())
	}
	if a.resumes != 0 || len(*opened) != 0 {
		t.Errorf("open asleep without --wake: resumes=%d opened=%v, want none", a.resumes, *opened)
	}

	out.Reset()
	errb.Reset()
	code, err = sandboxDo(context.Background(), ca, sandboxArgs{Sub: "open", ID: "abc12345", Wake: true}, nil, &out, &errb)
	if err != nil || code != 0 {
		t.Fatalf("open --wake: code=%d err=%v stderr=%q", code, err, errb.String())
	}
	if a.resumes != 1 || !reflect.DeepEqual(*opened, []string{sm1Link(ca)}) {
		t.Errorf("open --wake: resumes=%d opened=%v, want 1 resume then the link opened", a.resumes, *opened)
	}

	n := &sm1Server{state: "running", sessions: []string{"up"}}
	cn := n.start(t)
	*opened = nil
	out.Reset()
	errb.Reset()
	code, err = sandboxDo(context.Background(), cn, sandboxArgs{Sub: "open", ID: "abc12345"}, nil, &out, &errb)
	if code == 0 || len(*opened) != 0 || strings.Contains(out.String(), "/fleet/") {
		t.Errorf("open without web_relay: code=%d err=%v opened=%v stdout=%q; want a refusal and no link", code, err, *opened, out.String())
	}
	// V034-PHONE (claims 024): there is no rysh phone app, so the refusal names none.
	if err == nil || !strings.HasSuffix(err.Error(), "the server does not offer its web view to you") || strings.Contains(strings.ToLower(err.Error()), "phone") {
		t.Errorf("open without web_relay: error %v, want it to end at \"does not offer its web view to you\" and name no phone", err)
	}
}

// C-5 on get: an asleep sandbox gets the wake line on stderr; stdout stays the row.
func TestSandboxGetAsleepLine(t *testing.T) {
	sm1Fast(t)
	f := &sm1Server{state: "suspended"}
	c := f.start(t)
	var out, errb bytes.Buffer
	if code, err := sandboxDo(context.Background(), c, sandboxArgs{Sub: "get", ID: "abc12345"}, nil, &out, &errb); err != nil || code != 0 {
		t.Fatalf("get: code=%d err=%v", code, err)
	}
	if !strings.Contains(errb.String(), "sandbox abc12345 is asleep") {
		t.Errorf("get asleep: stderr lacks the asleep line: %q", errb.String())
	}
	if strings.Contains(out.String(), "asleep") {
		t.Errorf("get asleep: the line went to stdout: %q", out.String())
	}
	// V034-PHONE (claims 024): the wake line names the command only, no phone app.
	if !strings.Contains(errb.String(), " sandbox open abc12345 --wake\n") || strings.Contains(strings.ToLower(errb.String()), "phone") {
		t.Errorf("get asleep: stderr %q, want the wake line to end at \"sandbox open abc12345 --wake\" and name no phone app", errb.String())
	}
}

func TestParseSandboxOpen(t *testing.T) {
	for _, c := range []struct {
		args []string
		want sandboxArgs
	}{
		{[]string{"sandbox", "open", "abc12345"}, sandboxArgs{Sub: "open", ID: "abc12345"}},
		{[]string{"sandbox", "open", "abc12345", "--wake", "--no-open"}, sandboxArgs{Sub: "open", ID: "abc12345", Wake: true, NoOpen: true}},
	} {
		got, err := parseSandboxArgs(c.args)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: got %+v err %v, want %+v", c.args, got, err, c.want)
		}
	}
	for _, bad := range [][]string{{"sandbox", "open"}, {"sandbox", "get", "abc12345", "--wake"}, {"sandbox", "create", "--no-open"}} {
		if _, err := parseSandboxArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// 5b62aedb 16683 fix 1: the link is made only for https, or http on a
// loopback host (a local dev server); any other server address gives none.
func TestSandboxOpenURLSchemes(t *testing.T) {
	for _, c := range []struct {
		server string
		ok     bool
	}{
		{"https://rysh.ai", true},
		{"https://dev.rysh.ai/", true},
		{"http://127.0.0.1:8080", true},
		{"http://localhost:8080", true},
		{"http://[::1]:8080", true},
		{"http://rysh.ai", false},
		{"http://10.0.0.5:8080", false},
		{"ftp://rysh.ai", false},
		{"javascript://rysh.ai", false},
	} {
		c0 := &hosted.Client{Conn: hosted.Conn{URL: c.server, WorkspaceID: "ws1"}}
		got := sandboxOpenURL(c0, "abc12345")
		if (got != "") != c.ok {
			t.Errorf("%s: link %q, want a link=%v", c.server, got, c.ok)
		}
	}
}

// 5b62aedb 16683 fix 2: the link reaches the opener as one argv element on
// every OS; on windows not through `cmd /c start`, which splits it at '&'.
func TestSandboxOpenArgv(t *testing.T) {
	link := "https://rysh.ai/fleet/?ws=ws1&sandbox=abc12345"
	for goos, want := range map[string][]string{
		"darwin":  {"open", link},
		"linux":   {"xdg-open", link},
		"windows": {"rundll32", "url.dll,FileProtocolHandler", link},
	} {
		if got := sandboxOpenArgv(goos, link); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: argv %q, want %q", goos, got, want)
		}
	}
}
