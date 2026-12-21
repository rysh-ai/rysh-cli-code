// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

const (
	shBob   = "0b0b0b0b-0000-4000-8000-000000000b0b"
	shCarol = "0c0c0c0c-0000-4000-8000-000000000c0c"
	shGone  = "0d0d0d0d-0000-4000-8000-000000000d0d"
	shPath  = "/api/workspaces/ws1/hosted-runs/abc12345/shares"
)

func TestParseSandboxShareArgs(t *testing.T) {
	for _, c := range []struct {
		args []string
		want sandboxArgs
	}{
		{[]string{"sandbox", "share", "abc12345", "bob@example.com"}, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com"}},
		{[]string{"sandbox", "share", "abc12345", "bob@example.com", "--control"}, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com", Control: true}},
		{[]string{"sandbox", "unshare", "abc12345", shBob}, sandboxArgs{Sub: "unshare", ID: "abc12345", Name: shBob}},
		{[]string{"sandbox", "shares", "abc12345", "--json"}, sandboxArgs{Sub: "shares", ID: "abc12345", JSON: true}},
	} {
		got, err := parseSandboxArgs(c.args)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v = %+v %v, want %+v", c.args, got, err, c.want)
		}
	}
	for _, bad := range [][]string{
		{"sandbox", "share", "abc12345"},
		{"sandbox", "share", "abc12345", "a@b", "c@d"},
		{"sandbox", "unshare", "abc12345"},
		{"sandbox", "unshare", "abc12345", "a@b", "--control"},
		{"sandbox", "shares"},
		{"sandbox", "shares", "abc12345", "x"},
		{"sandbox", "share", "abc12345", "a@b", "--", "x"},
	} {
		if _, err := parseSandboxArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// shareCLIServer answers the share and member routes; shares holds the
// sandbox's share list, sharingOff makes every share route a 404.
type shareCLIServer struct {
	calls      []string
	shares     []hosted.SandboxShare
	sharingOff bool
}

func (s *shareCLIServer) client(t *testing.T) *hosted.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.calls = append(s.calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(b)))
		if r.URL.Path == "/api/workspaces/ws1/members" {
			_, _ = io.WriteString(w, `{"members":[`+
				`{"user_id":"`+shBob+`","email":"Bob@Example.com","name":"Bob","role":"member"},`+
				`{"user_id":"`+shCarol+`","email":"carol@example.com","name":"Carol","role":"observer"}]}`)
			return
		}
		if s.sharingOff || !strings.HasPrefix(r.URL.Path, shPath) {
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
			return
		}
		switch r.Method {
		case "GET":
			_ = json.NewEncoder(w).Encode(map[string]any{"shares": s.shares})
		case "PUT":
			_, _ = w.Write(b)
		case "DELETE":
			w.WriteHeader(204)
		}
	}))
	t.Cleanup(srv.Close)
	return &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "test-only-not-a-credential", WorkspaceID: "ws1"}}
}

func runShare(t *testing.T, c *hosted.Client, a sandboxArgs) (int, string, string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	code, err := sandboxShareDo(context.Background(), c, a, &out, &errb)
	return code, out.String(), errb.String(), err
}

// An e-mail is matched to a member (any case) and its user id is sent; watch
// is the default, --control gives control; the line says what that allows.
func TestSandboxShareByEmail(t *testing.T) {
	s := &shareCLIServer{}
	c := s.client(t)
	code, out, _, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com"})
	if code != 0 || err != nil {
		t.Fatalf("share: %d %v", code, err)
	}
	if want := "PUT " + shPath + ` {"user_id":"` + shBob + `","access":"watch"}`; s.calls[len(s.calls)-1] != want {
		t.Fatalf("calls = %q, want last %q", s.calls, want)
	}
	if !strings.Contains(out, "Bob@Example.com") || !strings.Contains(out, "can watch") {
		t.Fatalf("out = %q", out)
	}
	code, out, _, err = runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "BOB@example.com", Control: true})
	if code != 0 || err != nil {
		t.Fatalf("share --control: %d %v", code, err)
	}
	if want := "PUT " + shPath + ` {"user_id":"` + shBob + `","access":"control"}`; s.calls[len(s.calls)-1] != want {
		t.Fatalf("calls = %q, want last %q", s.calls, want)
	}
	if !strings.Contains(out, "can steer the agent, which can run commands in this sandbox") {
		t.Fatalf("out = %q", out)
	}
}

// A user id is taken as is when it is a member's; someone who is not a member
// is refused before any share call.
func TestSandboxShareByUserIDAndNonMember(t *testing.T) {
	s := &shareCLIServer{}
	c := s.client(t)
	if code, _, _, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: shCarol}); code != 0 || err != nil {
		t.Fatalf("share by id: %d %v", code, err)
	}
	if want := "PUT " + shPath + ` {"user_id":"` + shCarol + `","access":"watch"}`; s.calls[len(s.calls)-1] != want {
		t.Fatalf("calls = %q", s.calls)
	}
	for _, who := range []string{"dave@example.com", shGone, "bob"} {
		s.calls = nil
		code, _, _, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: who})
		if code == 0 || err == nil || !strings.Contains(err.Error(), "not a member of this workspace") {
			t.Errorf("%s: %d %v, want not a member", who, code, err)
		}
		for _, call := range s.calls {
			if strings.HasPrefix(call, "PUT") {
				t.Errorf("%s: a share call was sent: %q", who, s.calls)
			}
		}
	}
}

func TestSandboxUnshareByEmail(t *testing.T) {
	s := &shareCLIServer{}
	c := s.client(t)
	code, out, _, err := runShare(t, c, sandboxArgs{Sub: "unshare", ID: "abc12345", Name: "carol@example.com"})
	if code != 0 || err != nil {
		t.Fatalf("unshare: %d %v", code, err)
	}
	if want := "DELETE " + shPath + "/" + shCarol; s.calls[len(s.calls)-1] != want {
		t.Fatalf("calls = %q", s.calls)
	}
	if !strings.Contains(out, "carol@example.com") {
		t.Fatalf("out = %q", out)
	}
}

// shares names each member by e-mail with what they may do; a member who
// left is shown by user id; --json prints the server's list.
func TestSandboxSharesList(t *testing.T) {
	s := &shareCLIServer{shares: []hosted.SandboxShare{{UserID: shBob, Access: "control"}, {UserID: shGone, Access: "watch"}}}
	c := s.client(t)
	code, out, _, err := runShare(t, c, sandboxArgs{Sub: "shares", ID: "abc12345"})
	if code != 0 || err != nil {
		t.Fatalf("shares: %d %v", code, err)
	}
	want := "Bob@Example.com\tcan steer the agent, which can run commands in this sandbox\n" + shGone + "\tcan watch\n"
	if out != want {
		t.Fatalf("out = %q, want %q", out, want)
	}
	code, out, _, err = runShare(t, c, sandboxArgs{Sub: "shares", ID: "abc12345", JSON: true})
	if code != 0 || err != nil {
		t.Fatalf("shares --json: %d %v", code, err)
	}
	var got []hosted.SandboxShare
	if err := json.Unmarshal([]byte(out), &got); err != nil || !reflect.DeepEqual(got, s.shares) {
		t.Fatalf("json = %q (%v)", out, err)
	}
	s.shares = nil
	code, out, _, err = runShare(t, c, sandboxArgs{Sub: "shares", ID: "abc12345"})
	if code != 0 || err != nil || !strings.Contains(out, "not shared with anyone") {
		t.Fatalf("empty: %d %v %q", code, err, out)
	}
}

// A 404 from the share routes is sharing being off (or no such sandbox): say
// so in words, never "not found" alone.
func TestSandboxShareNotFoundSaysSharingIsOff(t *testing.T) {
	s := &shareCLIServer{sharingOff: true}
	c := s.client(t)
	for _, a := range []sandboxArgs{
		{Sub: "shares", ID: "abc12345"},
		{Sub: "share", ID: "abc12345", Name: "bob@example.com"},
		{Sub: "unshare", ID: "abc12345", Name: "bob@example.com"},
	} {
		code, _, _, err := runShare(t, c, a)
		if code == 0 || err == nil || !strings.Contains(err.Error(), "sharing is not on for this workspace") {
			t.Errorf("%s: %d %v", a.Sub, code, err)
		}
	}
}
