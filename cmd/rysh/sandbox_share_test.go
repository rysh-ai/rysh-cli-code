// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/creack/pty"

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
	if want := "PUT " + shPath + ` {"user_id":"` + shBob + `","access":"watch","client":"cli"}`; s.calls[len(s.calls)-1] != want {
		t.Fatalf("calls = %q, want last %q", s.calls, want)
	}
	if !strings.Contains(out, "Bob@Example.com") || !strings.Contains(out, "can watch") {
		t.Fatalf("out = %q", out)
	}
	ownerAnswers(t, "y\n")
	code, out, _, err = runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "BOB@example.com", Control: true})
	if code != 0 || err != nil {
		t.Fatalf("share --control: %d %v", code, err)
	}
	if want := "PUT " + shPath + ` {"user_id":"` + shBob + `","access":"control","client":"cli","confirm_agent_limits":true}`; s.calls[len(s.calls)-1] != want {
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
	if want := "PUT " + shPath + ` {"user_id":"` + shCarol + `","access":"watch","client":"cli"}`; s.calls[len(s.calls)-1] != want {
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

// T2 3504 (web 99ece3d7, rysh-server c51ab932): every share PUT, watch and
// control, says it came from the CLI ("client":"cli"); the wants above carry it.

// SH-1 CB-4d (T2 3502 WD-1, web 99ece3d7, design r8 section 3d): before every
// control grant the owner reads three lines, word for word, and answers y;
// only then is confirm_agent_limits sent. It is never remembered.
var shareControlLines = []string{
	"With control, they can ask the agents in this sandbox to do anything an agent may do without asking you first.",
	"rysh cannot see all of an agent's permission settings, and it spots a permission prompt by reading the screen, so it can miss one: their keys could answer a prompt meant for you.",
	"If rysh sees that an agent here was started with its permission prompts turned off, it will not give control, and it takes control back if one is started that way later.",
}

// shareAgentMarkers are the agent env markers a control grant refuses under
// (CL-2): each is set by an agent in the commands its tools run.
var shareAgentMarkers = map[string]string{
	"CLAUDECODE": "1", "CLAUDE_CODE_ENTRYPOINT": "cli", "CODEX_SANDBOX": "seatbelt", "GEMINI_CLI": "1",
}

// ownerAnswers makes answer what the owner types at a terminal: stdin and
// stderr are pseudo-terminals (CL-1) and no agent marker is set (CL-2). An
// empty answer is an end of input (^D).
func ownerAnswers(t *testing.T, answer string) {
	t.Helper()
	for k := range shareAgentMarkers {
		t.Setenv(k, "")
	}
	in := shareTTY(t, answer)
	errTTY := shareTTY(t, "")
	oldIn, oldErr := os.Stdin, os.Stderr
	os.Stdin, os.Stderr = in, errTTY
	t.Cleanup(func() { os.Stdin, os.Stderr = oldIn, oldErr })
}

// shareTTY opens a pseudo-terminal, types answer into it (an empty answer
// types ^D) and returns its terminal end.
func shareTTY(t *testing.T, answer string) *os.File {
	t.Helper()
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty: %v", err)
	}
	t.Cleanup(func() { ptmx.Close(); tty.Close() })
	if answer == "" {
		answer = "\x04"
	}
	if _, err := ptmx.WriteString(answer); err != nil {
		t.Fatalf("type: %v", err)
	}
	go func() { _, _ = io.Copy(io.Discard, ptmx) }() // the echo
	return tty
}

// pipeFile returns the read end of a pipe holding text (not a terminal).
func pipeFile(t *testing.T, text string) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	_, _ = w.WriteString(text)
	w.Close()
	t.Cleanup(func() { r.Close() })
	return r
}

// wantControlRefused runs a control grant and wants it refused before any
// share call, with an error that names the web share panel.
func wantControlRefused(t *testing.T, why string) {
	t.Helper()
	s := &shareCLIServer{}
	c := s.client(t)
	code, _, _, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com", Control: true})
	if code == 0 || err == nil || !strings.Contains(err.Error(), "control not given") || !strings.Contains(err.Error(), "share panel") {
		t.Errorf("%s: %d %v, want control not given, naming the web share panel", why, code, err)
	}
	for _, call := range s.calls {
		if strings.HasPrefix(call, "PUT ") {
			t.Errorf("%s: a share call was made: %q", why, call)
		}
	}
}

// SH-1 CB-4d CL-1 (T2 3504): a control grant needs stdin AND stderr to be
// terminals, so a piped y (an agent in the owner's session) never confirms;
// no flag skips the question.
func TestSandboxShareControlNeedsATerminal(t *testing.T) {
	t.Run("stdin a pipe", func(t *testing.T) {
		ownerAnswers(t, "y\n")
		os.Stdin = pipeFile(t, "y\n")
		wantControlRefused(t, "stdin a pipe")
	})
	t.Run("stderr a pipe", func(t *testing.T) {
		ownerAnswers(t, "y\n")
		_, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe: %v", err)
		}
		t.Cleanup(func() { w.Close() })
		os.Stderr = w
		wantControlRefused(t, "stderr a pipe")
	})
}

// SH-1 CB-4d CL-2 (T2 3504, recommended): a control grant is refused inside
// an agent's tool call, even at a terminal and with a y.
func TestSandboxShareControlRefusedInsideAnAgent(t *testing.T) {
	for k, v := range shareAgentMarkers {
		t.Run(k, func(t *testing.T) {
			ownerAnswers(t, "y\n")
			t.Setenv(k, v)
			wantControlRefused(t, k+"="+v)
		})
	}
}

func TestSandboxShareControlAsksTheOwnerEveryTime(t *testing.T) {
	s := &shareCLIServer{}
	c := s.client(t)
	for i := 0; i < 2; i++ {
		ownerAnswers(t, "y\n")
		code, _, errOut, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com", Control: true})
		if code != 0 || err != nil {
			t.Fatalf("grant %d: %d %v", i+1, code, err)
		}
		for _, line := range shareControlLines {
			if !strings.Contains(errOut, line) {
				t.Fatalf("grant %d did not show the owner, word for word: %q\nshown: %q", i+1, line, errOut)
			}
		}
		if !strings.Contains(errOut, "I understand. Give control this time. [y/N]") {
			t.Fatalf("grant %d did not ask the owner: %q", i+1, errOut)
		}
		if want := "PUT " + shPath + ` {"user_id":"` + shBob + `","access":"control","client":"cli","confirm_agent_limits":true}`; s.calls[len(s.calls)-1] != want {
			t.Fatalf("grant %d calls = %q, want last %q", i+1, s.calls, want)
		}
	}
}

func TestSandboxShareControlNotGivenWithoutAYes(t *testing.T) {
	s := &shareCLIServer{}
	c := s.client(t)
	for _, answer := range []string{"", "\n", "n\n", "no\n", "yes please\n", "Y es\n"} {
		s.calls = nil
		ownerAnswers(t, answer)
		code, _, _, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com", Control: true})
		if code == 0 || err == nil || !strings.Contains(err.Error(), "control not given") {
			t.Errorf("answer %q: %d %v, want control not given", answer, code, err)
		}
		for _, call := range s.calls {
			if strings.HasPrefix(call, "PUT ") {
				t.Errorf("answer %q: a share call was made: %q", answer, call)
			}
		}
	}
	// Watch asks nothing and sends no confirm.
	s.calls = nil
	if code, _, errOut, err := runShare(t, c, sandboxArgs{Sub: "share", ID: "abc12345", Name: "bob@example.com"}); code != 0 || err != nil || strings.Contains(errOut, "[y/N]") {
		t.Fatalf("watch: %d %v, asked: %q", code, err, errOut)
	}
}
