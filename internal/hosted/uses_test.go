// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestMyUsesReadsTheCallersUses(t *testing.T) {
	const key = "test-only-not-a-credential"
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"chosen":true,"skipped":false,"uses":["ade","sandboxes"],"derived":["chatbots"]}`)
	}))
	defer srv.Close()
	c := &Client{Conn: Conn{URL: srv.URL, APIKey: key, WorkspaceID: "ws1"}}
	st, err := c.MyUses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := UsesState{Chosen: true, Uses: []string{"ade", "sandboxes"}, Derived: []string{"chatbots"}}
	if !reflect.DeepEqual(st, want) {
		t.Fatalf("state = %+v, want %+v", st, want)
	}
	if len(got) != 1 || got[0] != "GET /api/me/uses Bearer "+key {
		t.Fatalf("calls = %q", got)
	}
}

// A refusal keeps its status, so the caller can tell a key refused (403) from
// the feature being off (404).
func TestMyUsesKeepsTheRefusalStatus(t *testing.T) {
	for _, status := range []int{403, 404} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, `{"error":"session_required"}`)
		}))
		c := &Client{Conn: Conn{URL: srv.URL, APIKey: "test-only-not-a-credential", WorkspaceID: "ws1"}}
		_, err := c.MyUses(context.Background())
		srv.Close()
		var ae *APIError
		if !errors.As(err, &ae) || ae.Status != status {
			t.Errorf("%d: err = %v, want an APIError %d", status, err, status)
		}
	}
}
