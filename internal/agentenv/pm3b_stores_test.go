// SPDX-License-Identifier: Apache-2.0

package agentenv

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// PM-3b fixes from channels' second read (design 101):
// (4) a session dir moved by session.dir / RYSH_SESSION_DIR leaves no record in
//     <RyshDir>/sessions, so the daemon passes its resolved store on the line;
// (5) each store is matched as given AND symlink-resolved (macOS /var vs
//     /private/var), like RyshDir and Workspace.

func TestPM3bTypedLineCarriesTheDaemonsStore(t *testing.T) {
	SetBinaryForTest("/opt/rysh/bin/rysh")
	line := SandboxedTypedLine(Claude, "box", "/w/.rysh", "/w", "claude --session-id s1", "/data/nats")
	if !strings.Contains(line, " --bus-data-dir '/data/nats' ") {
		t.Fatalf("the launch line does not pass the store: %s", line)
	}
	if strings.Index(line, "--bus-data-dir") > strings.Index(line, " -- claude") {
		t.Fatal("--bus-data-dir must come before the agent command")
	}
	// No store given: the line is exactly as before.
	if got := SandboxedTypedLine(Claude, "box", "/w/.rysh", "/w", "claude"); strings.Contains(got, "--bus-data-dir") {
		t.Fatalf("an empty store list added a flag: %s", got)
	}
}

func TestPM3bExecCleanRefusesARelativeStore(t *testing.T) {
	var out, errb bytes.Buffer
	rc := Main([]string{"--sandbox", "box", "--rysh-dir", "/w/.rysh", "--workspace", "/w", "--bus-data-dir", "rel/nats", "--", "claude"},
		nil, &out, &errb, func(string, []string, []string) error { t.Fatal("must not exec"); return nil })
	if rc != 2 || !strings.Contains(errb.String(), "--bus-data-dir") {
		t.Fatalf("rc=%d stderr=%q, want 2 naming --bus-data-dir", rc, errb.String())
	}
}

func TestPM3bStoresMergeFlagsRecordsAndResolvedLinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(root, "real", "nats")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "real"), link); err != nil {
		t.Fatal(err)
	}
	rysh := filepath.Join(root, "ws", ".rysh")
	recorded := filepath.Join(root, "recorded", "nats")
	if err := os.MkdirAll(filepath.Join(rysh, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	rec, err := json.Marshal(map[string]string{"nats_data_dir": recorded}) // a Windows path's \ must be escaped
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rysh, "sessions", "a.json"), rec, 0o600); err != nil {
		t.Fatal(err)
	}
	got := sandboxStores(rysh, []string{filepath.Join(link, "nats")})
	for _, want := range []string{filepath.Join(link, "nats"), real, recorded} {
		found := false
		for _, g := range got {
			if g == want {
				found = true
			}
		}
		if !found {
			t.Errorf("stores %q miss %s", got, want)
		}
	}
}
