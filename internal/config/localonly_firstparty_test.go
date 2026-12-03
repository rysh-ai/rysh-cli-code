// SPDX-License-Identifier: Apache-2.0

package config

import (
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// E9-3: one list of first-party hosts — the upstream key rule and local-only agree.
func TestFirstPartyHostsAgree(t *testing.T) {
	var hosts []string
	for _, u := range firstPartyUpstreams {
		p, err := url.Parse(u)
		if err != nil {
			t.Fatal(err)
		}
		hosts = append(hosts, p.Hostname())
	}
	if !slices.Equal(hosts, localonly.FirstPartyHosts) {
		t.Errorf("config %v vs localonly %v", hosts, localonly.FirstPartyHosts)
	}
}

// E9-4: config true + RYSH_LOCAL_ONLY=0 is still local-only (daemon and CLI load the same way).
func TestLocalOnlyConfigTrueBeatsEnvZero(t *testing.T) {
	t.Chdir(tempDir(t))
	t.Cleanup(func() { localonly.Set(false) })
	localonly.Set(false)
	t.Setenv(localonly.EnvVar, "0")
	path := filepath.Join(tempDir(t), "custom.config")
	if err := os.WriteFile(path, []byte("rysh:\n  local_only: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFrom(path, new(strings.Builder))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.LocalOnly || !localonly.Enabled() {
		t.Errorf("env 0 turned off a config true: LocalOnly %v Enabled %v", cfg.LocalOnly, localonly.Enabled())
	}
}
