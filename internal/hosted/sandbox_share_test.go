// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// errShareNotBuilt was the RED stubs' error; no call may answer with it.
var errShareNotBuilt = errors.New("sandbox sharing: not built")

const (
	shareKey  = "test-only-not-a-credential"
	shareBob  = "0b0b0b0b-0000-4000-8000-000000000b0b"
	shareCall = "/api/workspaces/ws1/hosted-runs/abc12345/shares"
)

// shareServer records each call as "METHOD path body" and answers like the
// server's share and member routes.
func shareServer(t *testing.T, calls *[]string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+shareKey {
			w.WriteHeader(401)
			return
		}
		b, _ := io.ReadAll(r.Body)
		*calls = append(*calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(b)))
		switch {
		case r.Method == "GET" && r.URL.Path == shareCall:
			_, _ = io.WriteString(w, `{"shares":[{"user_id":"`+shareBob+`","access":"control","granted_by":"me"}]}`)
		case r.Method == "PUT" && r.URL.Path == shareCall:
			_, _ = w.Write(b)
		case r.Method == "DELETE" && r.URL.Path == shareCall+"/"+shareBob:
			w.WriteHeader(204)
		case r.Method == "GET" && r.URL.Path == "/api/workspaces/ws1/members":
			_, _ = io.WriteString(w, `{"members":[{"user_id":"`+shareBob+`","email":"bob@example.com","name":"Bob","role":"member"}],"org_access":null}`)
		default:
			w.WriteHeader(404)
			_, _ = io.WriteString(w, `{"error":"not found"}`)
		}
	}))
	t.Cleanup(srv.Close)
	return &Client{Conn: Conn{URL: srv.URL, APIKey: shareKey, WorkspaceID: "ws1"}}
}

func TestSandboxSharesListsTheServerRoute(t *testing.T) {
	var calls []string
	c := shareServer(t, &calls)
	got, err := c.SandboxShares(context.Background(), "abc12345")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UserID != shareBob || got[0].Access != "control" {
		t.Fatalf("shares = %+v", got)
	}
	if len(calls) != 1 || calls[0] != "GET "+shareCall {
		t.Fatalf("calls = %q", calls)
	}
}

func TestSandboxSharePutsUserAndAccess(t *testing.T) {
	var calls []string
	c := shareServer(t, &calls)
	if err := c.SandboxShare(context.Background(), "abc12345", shareBob, "watch"); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || !strings.HasPrefix(calls[0], "PUT "+shareCall+" ") {
		t.Fatalf("calls = %q", calls)
	}
	var body map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(calls[0], "PUT "+shareCall+" ")), &body); err != nil {
		t.Fatal(err)
	}
	// T2 3504: every share PUT says it came from the CLI.
	if len(body) != 3 || body["user_id"] != shareBob || body["access"] != "watch" || body["client"] != "cli" {
		t.Fatalf("body = %v", body)
	}
}

func TestSandboxUnshareDeletesTheMember(t *testing.T) {
	var calls []string
	c := shareServer(t, &calls)
	if err := c.SandboxUnshare(context.Background(), "abc12345", shareBob); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0] != "DELETE "+shareCall+"/"+shareBob {
		t.Fatalf("calls = %q", calls)
	}
}

func TestWorkspaceMembersReadsTheMemberList(t *testing.T) {
	var calls []string
	c := shareServer(t, &calls)
	got, err := c.WorkspaceMembers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UserID != shareBob || got[0].Email != "bob@example.com" || got[0].Role != "member" {
		t.Fatalf("members = %+v", got)
	}
}

// Nothing malformed reaches the server: a bad sandbox id, a user id that is
// not a uuid (no path tricks in the DELETE), an access other than watch or
// control.
func TestSandboxShareRefusesBadInputBeforeAnyCall(t *testing.T) {
	var calls []string
	c := shareServer(t, &calls)
	ctx := context.Background()
	for name, err := range map[string]error{
		"bad sandbox id": c.SandboxShare(ctx, "../x", shareBob, "watch"),
		"bad user id":    c.SandboxShare(ctx, "abc12345", "bob", "watch"),
		"bad access":     c.SandboxShare(ctx, "abc12345", shareBob, "admin"),
		"unshare path":   c.SandboxUnshare(ctx, "abc12345", "../../members"),
		"unshare id":     c.SandboxUnshare(ctx, "nope!", shareBob),
	} {
		if err == nil || errors.Is(err, errShareNotBuilt) {
			t.Errorf("%s: err = %v, want a refusal", name, err)
		}
	}
	if _, err := c.SandboxShares(ctx, "ABC"); err == nil || errors.Is(err, errShareNotBuilt) {
		t.Errorf("shares bad id: err = %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("calls = %q, want none", calls)
	}
}

// A 404 (sharing off, or no such sandbox) keeps its status for the caller.
func TestSandboxSharesKeepsTheNotFoundStatus(t *testing.T) {
	var calls []string
	c := shareServer(t, &calls)
	_, err := c.SandboxShares(context.Background(), "def12345")
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != 404 {
		t.Fatalf("err = %v, want an APIError 404", err)
	}
}
