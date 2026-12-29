// SPDX-License-Identifier: Apache-2.0

package crashreport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// Design 154 (CRASH-REPORT): `rysh crash-report send <file>` is how the desktop
// app sends a report it built, without ever holding the server key. The file
// must be a pending report; it is re-checked against the contract, POSTed to
// /api/me/crash-reports with the stored login, and moved to sent/ only on 201.

const goodReport = `{"kind":"go-panic","panic":"invalid memory address or nil pointer dereference","frames":["github.com/rysh-ai/rysh-cli-code/internal/actors.(*PaneActor).handle","runtime.gopanic"],"version":"v0.2.36","os":"darwin","arch":"arm64","uptime_s":3600}`

func setup(t *testing.T, body string) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pending"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"sendCrashReports":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(dir, "pending", "20261225T100000Z-go-panic.json")
	if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, file
}

type seen struct {
	n          int
	path, auth string
	body       map[string]any
}

func server(t *testing.T, status int, s *seen) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.n++
		s.path, s.auth = r.URL.Path, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &s.body)
		w.WriteHeader(status)
		if status == http.StatusCreated {
			_, _ = io.WriteString(w, `{"id":"00000000-0000-0000-0000-000000000001"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSend201MovesTheReportToSent(t *testing.T) {
	dir, file := setup(t, goodReport)
	var s seen
	srv := server(t, http.StatusCreated, &s)
	res, err := Send(context.Background(), Conn{URL: srv.URL, Key: "test-key"}, dir, file)
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if s.n != 1 || s.path != "/api/me/crash-reports" || s.auth != "Bearer test-key" {
		t.Fatalf("request: n=%d path=%q auth set=%v", s.n, s.path, s.auth != "")
	}
	if s.body["kind"] != "go-panic" || s.body["uptime_s"] != float64(3600) {
		t.Fatalf("body sent: %v", s.body)
	}
	want := filepath.Join(dir, "sent", filepath.Base(file))
	if res.Status != 201 || res.SentPath != want {
		t.Fatalf("result %+v, want 201 and %s", res, want)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("the report is still in pending/")
	}
	if b, _ := os.ReadFile(want); string(b) != goodReport {
		t.Fatal("sent/ copy differs from what was pending")
	}
}

func TestSendRefusalsKeepTheReportPending(t *testing.T) {
	for _, status := range []int{400, 413, 429, 500} {
		dir, file := setup(t, goodReport)
		var s seen
		srv := server(t, status, &s)
		res, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, file)
		if err == nil {
			t.Fatalf("%d: want an error", status)
		}
		if res.Status != status || s.n != 1 {
			t.Fatalf("%d: result %+v, requests %d", status, res, s.n)
		}
		if _, err := os.Stat(file); err != nil {
			t.Fatalf("%d: the report left pending/: %v", status, err)
		}
	}
}

func TestSendLocalOnlyRefusesBeforeAnyRequest(t *testing.T) {
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(false) })
	dir, file := setup(t, goodReport)
	var s seen
	srv := server(t, http.StatusCreated, &s)
	if _, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, file); err == nil || !strings.Contains(err.Error(), "local-only") {
		t.Fatalf("want a local-only refusal, got %v", err)
	}
	if s.n != 0 {
		t.Fatal("a request was made under local-only")
	}
}

func TestSendRefusesAFileOutsidePending(t *testing.T) {
	dir, _ := setup(t, goodReport)
	other := filepath.Join(dir, "other.json")
	_ = os.WriteFile(other, []byte(goodReport), 0o600)
	var s seen
	srv := server(t, http.StatusCreated, &s)
	if _, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, other); err == nil {
		t.Fatal("a file outside pending/ was accepted")
	}
	if s.n != 0 {
		t.Fatal("a request was made")
	}
}

func TestSendRefusesASymlinkEscape(t *testing.T) {
	dir, _ := setup(t, goodReport)
	outside := filepath.Join(t.TempDir(), "x.json")
	_ = os.WriteFile(outside, []byte(goodReport), 0o600)
	link := filepath.Join(dir, "pending", "link.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Skip("no symlinks here")
	}
	var s seen
	srv := server(t, http.StatusCreated, &s)
	if _, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, link); err == nil {
		t.Fatal("a symlink out of pending/ was accepted")
	}
	if s.n != 0 {
		t.Fatal("a request was made")
	}
}

func TestSendDoesNotFollowARedirect(t *testing.T) {
	var hit int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit++; w.WriteHeader(201) }))
	t.Cleanup(target.Close)
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/me/crash-reports", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redir.Close)
	dir, file := setup(t, goodReport)
	if _, err := Send(context.Background(), Conn{URL: redir.URL, Key: "k"}, dir, file); err == nil {
		t.Fatal("a redirect counted as sent")
	}
	if hit != 0 {
		t.Fatal("the redirect was followed (the key went with it)")
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal("the report left pending/")
	}
}

func TestSendRefusesPlainHTTPToANonLoopbackHost(t *testing.T) {
	dir, file := setup(t, goodReport)
	if _, err := Send(context.Background(), Conn{URL: "http://example.invalid", Key: "k"}, dir, file); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("want an https refusal, got %v", err)
	}
}

func TestSendNotSignedIn(t *testing.T) {
	dir, file := setup(t, goodReport)
	if _, err := Send(context.Background(), Conn{}, dir, file); err == nil || !strings.Contains(err.Error(), "signed in") {
		t.Fatalf("want not signed in, got %v", err)
	}
}

func TestSendRefusesAReportOffTheContract(t *testing.T) {
	bad := []string{
		strings.Replace(goodReport, `"go-panic"`, `"made-up"`, 1),
		strings.Replace(goodReport, `"invalid memory address or nil pointer dereference"`, `"open /Users/x/secret"`, 1),
		strings.Replace(goodReport, `"runtime.gopanic"`, `"/Users/x/a.go"`, 1),
		strings.Replace(goodReport, `"runtime.gopanic"`, `"home/x/notes"`, 1),
		strings.Replace(goodReport, `"v0.2.36"`, `"unknown"`, 1),
		strings.Replace(goodReport, `"darwin"`, `"plan9"`, 1),
		strings.Replace(goodReport, `"arm64"`, `"sparc"`, 1),
		strings.Replace(goodReport, `"uptime_s":3600`, `"uptime_s":-1`, 1),
		strings.Replace(goodReport, `"uptime_s":3600`, `"uptime_s":3600,"host":"x"`, 1),
		strings.Replace(goodReport, `,"uptime_s":3600`, ``, 1),
		goodReport + `{}`,
		`{"kind":"renderer-gone:clean-exit","panic":"other","frames":[],"version":"0.2.36","os":"darwin","arch":"arm64","uptime_s":1}`,
		`{"kind":"renderer-gone:oom","panic":"other","frames":["f"],"version":"0.2.36","os":"darwin","arch":"arm64","uptime_s":1}`,
		`{"kind":"main-exception","panic":"other","frames":["a/b"],"version":"0.2.36","os":"darwin","arch":"arm64","uptime_s":1}`,
	}
	for i, b := range bad {
		dir, file := setup(t, b)
		var s seen
		srv := server(t, http.StatusCreated, &s)
		if _, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, file); err == nil {
			t.Errorf("bad report %d was sent", i)
		}
		if s.n != 0 {
			t.Errorf("bad report %d reached the server", i)
		}
	}
}

func TestSendAcceptsTheOtherKinds(t *testing.T) {
	ok := []string{
		`{"kind":"renderer-gone:oom","panic":"other","frames":[],"version":"0.2.36","os":"linux","arch":"x64","uptime_s":1}`,
		`{"kind":"child-gone:GPU:crashed","panic":"other","frames":[],"version":"0.2.36-rc.1","os":"win32","arch":"x64","uptime_s":0}`,
		`{"kind":"main-exception","panic":"other","frames":["readConfig","Object.<anonymous>","?"],"version":"0.2.36+abc","os":"darwin","arch":"arm64","uptime_s":5}`,
		`{"kind":"go-fatal","panic":"concurrent map writes","frames":["github.com/rysh-ai/rysh-cli-shared/sdk.(*Client).Do","?"],"version":"v0.2.36","os":"linux","arch":"amd64","uptime_s":9}`,
	}
	for i, b := range ok {
		dir, file := setup(t, b)
		var s seen
		srv := server(t, http.StatusCreated, &s)
		if _, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, file); err != nil {
			t.Errorf("good report %d refused: %v", i, err)
		}
	}
}

// cli-core review follow-up 1: the command itself honours the app setting
// (off unless settings.json says the boolean true), so "off unless you turn it
// on" holds for `rysh crash-report send` too.
func TestSendRefusedWhileTheSettingIsOff(t *testing.T) {
	for _, settings := range []string{"", `{"sendCrashReports":false}`, `{"sendCrashReports":"true"}`, `not json`} {
		dir, file := setup(t, goodReport)
		p := filepath.Join(dir, "settings.json")
		if settings == "" {
			_ = os.Remove(p)
		} else {
			_ = os.WriteFile(p, []byte(settings), 0o600)
		}
		var s seen
		srv := server(t, http.StatusCreated, &s)
		if _, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, file); err == nil || !strings.Contains(err.Error(), "off") {
			t.Errorf("settings %q: want an off refusal, got %v", settings, err)
		}
		if s.n != 0 {
			t.Errorf("settings %q: a request was made", settings)
		}
	}
	if Enabled(t.TempDir()) {
		t.Error("Enabled with no settings file")
	}
}

// cli-core review follow-up 2: a 201 whose move to sent/ fails is told apart
// (ErrSentNotMoved), so the app does not send the same report again.
func TestSend201ButNotMovedIsToldApart(t *testing.T) {
	dir, file := setup(t, goodReport)
	if err := os.WriteFile(filepath.Join(dir, "sent"), []byte("a file where the dir should be"), 0o600); err != nil {
		t.Fatal(err)
	}
	var s seen
	srv := server(t, http.StatusCreated, &s)
	res, err := Send(context.Background(), Conn{URL: srv.URL, Key: "k"}, dir, file)
	if !errors.Is(err, ErrSentNotMoved) || res.Status != 201 {
		t.Fatalf("want ErrSentNotMoved with 201, got %v %+v", err, res)
	}
}
