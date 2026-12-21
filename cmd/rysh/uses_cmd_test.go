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

// The ids and their order are the server's and the web's (design 150: the
// user_uses CHECK list and web/src/lib/uses.ts USE_IDS).
func TestUsesCatalogIsTheSevenUsesInOrder(t *testing.T) {
	var ids []string
	for _, u := range usesCatalog {
		ids = append(ids, u.ID)
		if u.Title == "" || u.Line == "" || u.Plan == "" {
			t.Errorf("%s has an empty string", u.ID)
		}
	}
	want := []string{"ade", "parallel-agents", "team-handoff", "sandboxes", "company", "assistant", "chatbots"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}
}

func TestParseUsesArgs(t *testing.T) {
	for _, c := range []struct {
		args []string
		json bool
	}{{[]string{"uses"}, false}, {[]string{"uses", "--json"}, true}} {
		got, err := parseUsesArgs(c.args)
		if err != nil || got != c.json {
			t.Errorf("%v = %v %v, want %v", c.args, got, err, c.json)
		}
	}
	for _, bad := range [][]string{{"uses", "ade"}, {"uses", "--wat"}, {"uses", "--json", "x"}} {
		if _, err := parseUsesArgs(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// usesServer answers GET /api/me/uses with status and body, and counts calls.
func usesServer(t *testing.T, status int, body string, calls *int) *hosted.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if r.Method != "GET" || r.URL.Path != "/api/me/uses" {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &hosted.Client{Conn: hosted.Conn{URL: srv.URL, APIKey: "test-only-not-a-credential", WorkspaceID: "ws1"}}
}

func runUses(t *testing.T, c *hosted.Client, asJSON bool) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := usesDo(context.Background(), c, asJSON, &out, &errb)
	return code, out.String(), errb.String()
}

// section is the text between heading and the next line that does not start
// with a space (or the end).
func section(out, heading string) string {
	i := strings.Index(out, heading+"\n")
	if i < 0 {
		return ""
	}
	rest := out[i+len(heading)+1:]
	var b strings.Builder
	for _, l := range strings.SplitAfter(rest, "\n") {
		if l == "" || !strings.HasPrefix(l, " ") {
			break
		}
		b.WriteString(l)
	}
	return b.String()
}

// Picked uses go on top in the fixed order, the rest under "More from rysh";
// an id the CLI does not know is never printed.
func TestUsesPickedOnTop(t *testing.T) {
	var calls int
	c := usesServer(t, 200, `{"chosen":true,"skipped":false,"uses":["sandboxes","nope","ade"],"derived":["chatbots"]}`, &calls)
	code, out, _ := runUses(t, c, false)
	if code != 0 || calls != 1 {
		t.Fatalf("code %d calls %d", code, calls)
	}
	top, more := section(out, "Your uses"), section(out, "More from rysh")
	if !strings.Contains(top, "Agentic development environment") || !strings.Contains(top, "rysh Sandboxes") ||
		strings.Index(top, "Agentic development environment") > strings.Index(top, "rysh Sandboxes") {
		t.Fatalf("top = %q", top)
	}
	if strings.Contains(top, "Website chatbots") || !strings.Contains(more, "Website chatbots") || strings.Contains(more, "rysh Sandboxes") {
		t.Fatalf("more = %q", more)
	}
	if strings.Contains(out, "nope") {
		t.Fatalf("unknown id printed: %q", out)
	}
	if !strings.Contains(out, "Run several coding agents on your machine") || !strings.Contains(out, "Free to start") {
		t.Fatalf("line or plan missing: %q", out)
	}
}

// Nothing picked: the server's derived defaults go on top.
func TestUsesDerivedWhenNothingPicked(t *testing.T) {
	var calls int
	c := usesServer(t, 200, `{"chosen":false,"skipped":false,"uses":[],"derived":["chatbots"]}`, &calls)
	code, out, _ := runUses(t, c, false)
	if code != 0 || !strings.Contains(section(out, "Your uses"), "Website chatbots") || strings.Contains(section(out, "Your uses"), "rysh Sandboxes") {
		t.Fatalf("code %d out %q", code, out)
	}
}

// The server refusing the key (403, uses are read by a signed-in person) or
// not keeping uses (404), or no server at all: every use, exit 0, and a line
// on stderr saying why.
func TestUsesFallsBackToEveryUse(t *testing.T) {
	for name, st := range map[string]int{"key refused": 403, "feature off": 404} {
		var calls int
		c := usesServer(t, st, `{"error":"session_required"}`, &calls)
		code, out, errs := runUses(t, c, false)
		all := section(out, "Uses of rysh")
		if code != 0 || strings.Count(all, "\n") < 7 || !strings.Contains(all, "Personal assistant") || errs == "" {
			t.Errorf("%s: code %d out %q err %q", name, code, out, errs)
		}
		if strings.Contains(out, "Your uses") {
			t.Errorf("%s: claims picked uses: %q", name, out)
		}
	}
	code, out, errs := runUses(t, nil, false)
	if code != 0 || !strings.Contains(section(out, "Uses of rysh"), "Website chatbots") || errs == "" {
		t.Fatalf("no server: code %d out %q err %q", code, out, errs)
	}
}

func TestUsesJSON(t *testing.T) {
	var calls int
	c := usesServer(t, 200, `{"chosen":true,"skipped":false,"uses":["company"],"derived":[]}`, &calls)
	code, out, _ := runUses(t, c, true)
	var got struct {
		FromServer bool      `json:"from_server"`
		Top        []string  `json:"top"`
		Uses       []useInfo `json:"uses"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 {
		t.Fatalf("code %d json %q: %v", code, out, err)
	}
	if !got.FromServer || !reflect.DeepEqual(got.Top, []string{"company"}) || len(got.Uses) != 7 {
		t.Fatalf("json = %+v", got)
	}
	code, out, _ = runUses(t, nil, true)
	got.FromServer, got.Top = true, nil
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || got.FromServer || len(got.Top) != 0 {
		t.Fatalf("no server json: code %d %q %+v", code, out, got)
	}
}
