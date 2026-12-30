// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A4-3d (rysh-server ad07ad1e): a prompt the agent was not ready for was never
// submitted and may be sent again; one the agent was not seen to answer may
// still run, so the client sends it once and says so.
func TestPromptRefusalsSayWhetherToSendAgain(t *testing.T) {
	const pane = "11111111-1111-4111-8111-111111111111"
	for _, tc := range []struct {
		status       int
		code         string
		want, forbid string
	}{
		{http.StatusConflict, "agent_not_ready", "nothing was submitted", "may still run"},
		{http.StatusBadGateway, "prompt_unanswered", "may still run", "nothing was submitted"},
		{http.StatusConflict, "not_running", "HTTP 409", "nothing was submitted"},
		{http.StatusBadGateway, "", "HTTP 502", "may still run"},
	} {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, `{"error":"echo k-secret","code":"`+tc.code+`"}`)
		}))
		c := &Client{Conn: Conn{URL: srv.URL, APIKey: "k-secret", WorkspaceID: "ws1"}}
		_, err := c.Prompt(context.Background(), "423b54f6fd36fa94", pane, "fix it", 1)
		srv.Close()
		var api *APIError
		if !errors.As(err, &api) || api.Status != tc.status {
			t.Errorf("%d %s: err = %v, want an APIError with that status", tc.status, tc.code, err)
			continue
		}
		if !strings.Contains(api.Msg, tc.want) || strings.Contains(api.Msg, tc.forbid) || strings.Contains(api.Msg, "k-secret") {
			t.Errorf("%d %s: message = %q, want %q and not %q or the key", tc.status, tc.code, api.Msg, tc.want, tc.forbid)
		}
		if calls != 1 {
			t.Errorf("%d %s: the prompt was sent %d times, want 1", tc.status, tc.code, calls)
		}
	}
}
