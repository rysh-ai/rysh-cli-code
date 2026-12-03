// SPDX-License-Identifier: Apache-2.0

package activation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/privfile"
	"github.com/rysh-ai/rysh-cli-code/internal/wintest"
)

// A1 client half: the first agent pane of a signed-in user is reported to
// their server exactly once, with one fixed word and nothing else.

const fakeKey = "fake-activation-key-for-tests"

type fakeServer struct {
	mu     sync.Mutex
	status int
	hang   bool
	calls  int
	bodies []string
	auth   []string
	paths  []string
	srv    *httptest.Server
}

func newFake(t *testing.T, status int) *fakeServer {
	f := &fakeServer{status: status}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.calls++
		f.bodies, f.auth, f.paths = append(f.bodies, string(b)), append(f.auth, r.Header.Get("Authorization")), append(f.paths, r.Method+" "+r.URL.Path)
		st, hang := f.status, f.hang
		f.mu.Unlock()
		if hang {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(st)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func reporter(t *testing.T, env map[string]string) *Reporter {
	return &Reporter{
		StatePath: filepath.Join(t.TempDir(), "state", "activation.json"),
		HTTP:      &http.Client{Timeout: 2 * time.Second},
		UserAgent: "rysh/test",
		Now:       func() time.Time { return time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC) },
		Env:       func(k string) string { return env[k] },
	}
}

func TestReportsOnceWithOneFixedWord(t *testing.T) {
	f := newFake(t, http.StatusNoContent)
	r := reporter(t, nil)
	ctx := context.Background()
	if out, err := r.ReportAgentPane(ctx, Conn{URL: f.srv.URL, Key: fakeKey}); out != Recorded || err != nil {
		t.Fatalf("first report: %v %v", out, err)
	}
	if f.calls != 1 || f.paths[0] != "POST /api/me/activation" || f.auth[0] != "Bearer "+fakeKey {
		t.Fatalf("request = %v %v (auth set: %v)", f.paths, f.calls, len(f.auth) == 1 && f.auth[0] != "")
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(f.bodies[0]), &body); err != nil || len(body) != 1 || body["event"] != "agent_pane" {
		t.Errorf("body = %q, want exactly {\"event\":\"agent_pane\"}", f.bodies[0])
	}
	// The marker holds the server origin and a time: no key, no user, 0600.
	raw, err := os.ReadFile(r.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fakeKey) || !strings.Contains(string(raw), strings.TrimSuffix(f.srv.URL, "/")) {
		t.Errorf("marker = %s", raw)
	}
	if u, err := user.Current(); err == nil && u.Username != "" && strings.Contains(string(raw), u.Username) {
		t.Error("the marker names the login")
	}
	if fi, err := os.Stat(r.StatePath); err != nil || wintest.PermDiffers(t, fi.Mode(), 0o600) {
		t.Errorf("marker mode = %v", fi.Mode().Perm())
	}
	if runtime.GOOS == "windows" {
		if err := privfile.Check(r.StatePath); err != nil {
			t.Errorf("marker not owner-only: %v", err)
		}
	}
	// Again, and from a new Reporter (a restart): nothing is sent.
	for i, rr := range []*Reporter{r, {StatePath: r.StatePath, HTTP: r.HTTP, UserAgent: r.UserAgent, Now: r.Now, Env: r.Env}} {
		if out, _ := rr.ReportAgentPane(ctx, Conn{URL: f.srv.URL, Key: fakeKey}); out != Already {
			t.Errorf("report %d after the marker: %v, want Already", i+2, out)
		}
	}
	if f.calls != 1 {
		t.Errorf("%d requests, want 1", f.calls)
	}
}

func TestFailuresLeaveNoMarker(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		status int
		want   Outcome
	}{{http.StatusUnauthorized, NotSignedIn}, {http.StatusTooManyRequests, Retry}, {http.StatusInternalServerError, Retry}, {http.StatusBadRequest, Refused},
		// A server before A1 has no route (404); a key refused for writes (403).
		{http.StatusNotFound, Refused}, {http.StatusForbidden, Refused}} {
		f := newFake(t, c.status)
		r := reporter(t, nil)
		if out, _ := r.ReportAgentPane(ctx, Conn{URL: f.srv.URL, Key: fakeKey}); out != c.want {
			t.Errorf("%d: %v, want %v", c.status, out, c.want)
		}
		if _, err := os.Stat(r.StatePath); err == nil {
			t.Errorf("%d left a marker: the next start would never report", c.status)
		}
		// The next start (fresh Reporter, server now OK) reports.
		f.mu.Lock()
		f.status = http.StatusNoContent
		f.mu.Unlock()
		if out, _ := (&Reporter{StatePath: r.StatePath, HTTP: r.HTTP, Now: r.Now, Env: r.Env}).ReportAgentPane(ctx, Conn{URL: f.srv.URL, Key: fakeKey}); out != Recorded {
			t.Errorf("after %d, the next start did not report: %v", c.status, out)
		}
	}
	// The server down: Retry, no marker.
	f := newFake(t, http.StatusNoContent)
	url := f.srv.URL
	f.srv.Close()
	r := reporter(t, nil)
	if out, _ := r.ReportAgentPane(ctx, Conn{URL: url, Key: fakeKey}); out != Retry {
		t.Errorf("server down: %v, want Retry", out)
	}
	if _, err := os.Stat(r.StatePath); err == nil {
		t.Error("server down left a marker")
	}
}

func TestNothingIsSentWhenItMustNotBe(t *testing.T) {
	ctx := context.Background()
	f := newFake(t, http.StatusNoContent)
	for _, c := range []struct {
		name string
		conn Conn
		env  map[string]string
		want Outcome
	}{
		{"no server", Conn{Key: fakeKey}, nil, NotSignedIn},
		{"no key", Conn{URL: f.srv.URL}, nil, NotSignedIn},
		{"opted out", Conn{URL: f.srv.URL, Key: fakeKey}, map[string]string{"RYSH_NO_ACTIVATION": "1"}, OptedOut},
		{"plain http to a remote host", Conn{URL: "http://rysh.example.invalid", Key: fakeKey}, nil, BadURL},
	} {
		if out, _ := reporter(t, c.env).ReportAgentPane(ctx, c.conn); out != c.want {
			t.Errorf("%s: %v, want %v", c.name, out, c.want)
		}
	}
	if f.calls != 0 {
		t.Errorf("%d request(s) sent where none may be", f.calls)
	}
}

func TestAHungServerTimesOut(t *testing.T) {
	f := newFake(t, http.StatusNoContent)
	f.hang = true
	r := reporter(t, nil)
	r.HTTP = &http.Client{Timeout: 300 * time.Millisecond}
	start := time.Now()
	if out, _ := r.ReportAgentPane(context.Background(), Conn{URL: f.srv.URL, Key: fakeKey}); out != Retry {
		t.Errorf("hung server: %v, want Retry", out)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("a hung server held the report %v", d)
	}
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://rysh.ai":              "https://rysh.ai",
		"https://rysh.ai/":             "https://rysh.ai",
		"https://rysh.ai:8443/api/x?y": "https://rysh.ai:8443",
		"http://127.0.0.1:9000":        "http://127.0.0.1:9000",
	} {
		if got, err := Origin(in); err != nil || got != want {
			t.Errorf("Origin(%q) = %q %v, want %q", in, got, err, want)
		}
	}
}

// C3 (cli-core): a redirect is never followed — the key would go to whatever
// host the answer names. The report counts as not done (no marker).
func TestARedirectIsNotFollowed(t *testing.T) {
	other := newFake(t, http.StatusNoContent)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.srv.URL+"/api/me/activation", http.StatusFound)
	}))
	t.Cleanup(redir.Close)
	r := reporter(t, nil)
	out, _ := r.ReportAgentPane(context.Background(), Conn{URL: redir.URL, Key: fakeKey})
	if out == Recorded || out == Already {
		t.Errorf("a 302 counted as reported: %v", out)
	}
	if other.calls != 0 {
		t.Errorf("the redirect was followed: %d request(s) reached the other host", other.calls)
	}
	if _, err := os.Stat(r.StatePath); err == nil {
		t.Errorf("a 302 left a marker")
	}
}
