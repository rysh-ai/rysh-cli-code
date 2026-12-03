// SPDX-License-Identifier: Apache-2.0

package agentcli

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// security-lead ledger 1089 AC-1: an auth check runs the first binary of that
// name on PATH, so it gets the same scrubbed environment as that agent's
// pane (agentenv.Filter for its kind), never the full rysh environment.
func TestDefaultRunScrubsTheEnvironmentPerKind(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("GH_TOKEN", "synthetic")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "synthetic")
	t.Setenv("META_API_KEY", "synthetic")
	t.Setenv("AI_GATEWAY_API_KEY", "synthetic")
	t.Setenv("FX_PERMISSION_MODE", "full-access")
	names := func(kind string) map[string]bool {
		out, err := DefaultDeps().Run(context.Background(), kind, sh, "-c", "env")
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		m := map[string]bool{}
		for _, ln := range strings.Split(string(out), "\n") {
			if k, _, ok := strings.Cut(ln, "="); ok {
				m[k] = true
			}
		}
		return m
	}
	fx := names("fx")
	if !fx["AI_GATEWAY_API_KEY"] || fx["GH_TOKEN"] || fx["AWS_SECRET_ACCESS_KEY"] || fx["META_API_KEY"] || fx["FX_PERMISSION_MODE"] || !fx["PATH"] {
		t.Errorf("fx check env names: %v", fx)
	}
	muse := names("muse")
	if !muse["META_API_KEY"] || muse["AI_GATEWAY_API_KEY"] || muse["GH_TOKEN"] {
		t.Errorf("muse check env names: %v", muse)
	}
}

// Check passes its kind to Run, so each check gets its own agent's scrub.
func TestCheckPassesItsKindToRun(t *testing.T) {
	var kinds []string
	d := Deps{
		LookPath: func(n string) (string, error) { return "/b/" + n, nil },
		Run: func(_ context.Context, kind, _ string, _ ...string) ([]byte, error) {
			kinds = append(kinds, kind)
			return []byte("Logged in"), nil
		},
		Getenv: func(string) string { return "" },
	}
	for _, k := range []string{"codex", "cursor", "kiro", "fx"} {
		kinds = nil
		Check(context.Background(), k, d)
		if len(kinds) != 1 || kinds[0] != k {
			t.Errorf("%s check ran as %v", k, kinds)
		}
	}
}
