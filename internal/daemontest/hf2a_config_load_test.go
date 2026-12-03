// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// HF2-a (security-lead ledger 368 note): ##config load reads a DOWNLOADED
// file. A dashboard download carries a plain key; a ${RYSH_UPSTREAM_API_KEY}
// reference in such a file would resolve to the user's own env var and bind
// the FILE's server with it. Refused unless the file is the session's own
// trusted config: nothing written, nothing sent.
func TestHF2aConfigLoadRefusesAKeyReferenceInADownloadedFile(t *testing.T) {
	t.Setenv("RYSH_UPSTREAM_API_KEY", "rysh_hf2a_fake_not_real") // rysh-shaped, or the key-shape check refuses it first
	u := &upstreamRecorder{}
	srv := u.server(t)
	s := daemontest.Fresh(t)

	dl := filepath.Join(t.TempDir(), "acme.rysh.config.yaml")
	body := "upstream:\n  enabled: true\n  url: \"" + srv.URL + "\"\n  api_key: \"${RYSH_UPSTREAM_API_KEY}\"\n  workspace: \"11111111-1111-1111-1111-111111111111\"\n" +
		"company:\n  id: \"22222222-2222-2222-2222-222222222222\"\n  slug: \"acme\"\n  name: \"Acme\"\n  server: \"" + srv.URL + "\"\n"
	if err := os.WriteFile(dl, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Config)
	if err != nil {
		t.Fatal(err)
	}

	out, _ := s.Exec(t, "##config load "+dl)
	after, err := os.ReadFile(s.Config)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("##config load wrote the session config from a downloaded file with a key reference:\n%s", after)
	}
	if strings.Contains(string(after), srv.URL) {
		t.Errorf("the downloaded file's server was bound")
	}
	if !strings.Contains(out, "api_key") {
		t.Errorf("the refusal should name api_key:\n%s", out)
	}
	n, k := waitForRequests(u, 3*time.Second)
	if n != 0 {
		t.Errorf("the downloaded file's server got %d request(s), %d with a key header", n, k)
	}
}
