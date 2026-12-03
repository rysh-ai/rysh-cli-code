// SPDX-License-Identifier: Apache-2.0

package wirecheck

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/proxy"
)

// T3-1b (b2), security-lead AC-1: the probe against a REAL vendor binary.
//
// Skipped unless WIRECHECK_REAL_CLI is the absolute path of a vendor binary
// and WIRECHECK_REAL_AS the profile name it runs as (agy, grok, kiro-cli, …).
// No sign-in is needed: the probe gives the CLI a dummy key and the profile's
// key-path environment (grok: an empty GROK_HOME; agy: a scratch HOME whose
// settings pick the Gemini API key). Run it under a sandbox that denies every
// network connection except loopback, so a CLI that ignores its base URL
// fails to reach its vendor instead of reaching it:
//
//	sandbox-exec -p '(version 1)(allow default)(deny network*)
//	  (allow network* (remote ip "localhost:*"))(allow network* (local ip "localhost:*"))' go test …
func TestRun_RealVendorCLI(t *testing.T) {
	bin, as := os.Getenv("WIRECHECK_REAL_CLI"), os.Getenv("WIRECHECK_REAL_AS")
	if bin == "" || as == "" {
		t.Skip("WIRECHECK_REAL_CLI / WIRECHECK_REAL_AS unset: no real vendor binary to probe")
	}
	if !filepath.IsAbs(bin) {
		t.Fatalf("WIRECHECK_REAL_CLI=%s is not absolute", bin)
	}
	prof, ok := proxy.ProfileFor(as)
	if !ok {
		t.Fatalf("no profile %q", as)
	}
	dir := t.TempDir()
	if err := os.Symlink(bin, filepath.Join(dir, as)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	res, err := Run(context.Background(), as, 3*time.Minute, t.TempDir())
	t.Logf("verdict: %s", strings.TrimSpace(res.String()))
	t.Logf("requests %d, planted %d, SNAT tokens %d, cli error %q, err %v",
		res.Requests, res.Planted, res.Tokens, res.CLIError, err)
	if !prof.Governable() {
		if err == nil || !strings.Contains(err.Error(), "cannot govern") {
			t.Fatalf("an ungovernable CLI was probed: %+v, %v", res, err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if !res.Governed {
		t.Fatalf("%s is not governed: %s", as, res.Reason)
	}
}

// grok speaks the xai dialect, which is OpenAI-shaped: the stub reply must be
// a chat completion, or a real grok reads the probe's answer as malformed.
func TestStubBodyIsShapedForEveryDialect(t *testing.T) {
	for _, d := range []string{"openai", "xai"} {
		var c struct {
			Object  string
			Choices []json.RawMessage
		}
		if err := json.Unmarshal([]byte(stubBody(d)), &c); err != nil || c.Object != "chat.completion" || len(c.Choices) != 1 {
			t.Errorf("%s stub = %s", d, stubBody(d))
		}
	}
}
