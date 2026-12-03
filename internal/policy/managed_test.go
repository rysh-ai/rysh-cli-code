// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// SC-E8 (design out/surpass-e8-design.md, security-lead GO ledger 441): the
// managed: section is read only from the org file (the central document from
// rysh.ai, or a local policy.org_file), never from the agent-writable project
// file; env.set is an allow-list (E8-1).

func orgFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "org.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const managedDoc = `managed:
  default_model: claude-sonnet-5-5
  models_allowed: [claude-sonnet-5-5, claude-opus-5-5]
  env:
    set:
      HTTPS_PROXY: http://proxy.corp:3128
      no_proxy: localhost
      LC_ALL: en_GB.UTF-8
      TZ: Europe/London
      ORG_TEAM: platform
    deny: [OPENAI_BASE_URL]
  privacy:
    snat_locked: true
    shares: "off"
    memory: "off"
`

func TestManagedFromTheOrgFile(t *testing.T) {
	r := Merge(LoadOrg(orgFile(t, managedDoc)), Load(t.TempDir())).ManagedRules()
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	if r.DefaultModel != "claude-sonnet-5-5" || !reflect.DeepEqual(r.ModelsAllowed, []string{"claude-opus-5-5", "claude-sonnet-5-5"}) {
		t.Fatalf("models: %+v", r)
	}
	if r.EnvSet["HTTPS_PROXY"] != "http://proxy.corp:3128" || len(r.EnvSet) != 5 || !reflect.DeepEqual(r.EnvDeny, []string{"OPENAI_BASE_URL"}) {
		t.Fatalf("env: %+v", r)
	}
	if !r.SNATLocked || !r.SharesOff || !r.MemoryOff {
		t.Fatalf("privacy: %+v", r)
	}
	want := []string{"default_model", "env.deny", "env.set", "models_allowed", "privacy.memory", "privacy.shares", "privacy.snat_locked"}
	if !reflect.DeepEqual(r.Keys, want) {
		t.Fatalf("keys = %v", r.Keys)
	}
	if !r.Active() {
		t.Fatal("not active")
	}
}

func TestManagedFromTheProjectFileIsIgnored(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(managedDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*Policy{
		"no org":   Load(dir),
		"with org": Merge(LoadOrg(orgFile(t, "bash:\n  deny: [x]\n")), Load(dir)),
	} {
		r := p.ManagedRules()
		if r.Active() || r.DefaultModel != "" || len(r.EnvSet) != 0 || r.SNATLocked {
			t.Errorf("%s: the project file's managed: was applied: %+v", name, r)
		}
		if !r.ProjectIgnored {
			t.Errorf("%s: no warning that the project's managed: is ignored", name)
		}
	}
}

func TestManagedEnvIsAnAllowList(t *testing.T) {
	for _, name := range []string{
		"PATH", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "NODE_OPTIONS", "PYTHONPATH", "BASH_ENV",
		"PROMPT_COMMAND", "GIT_SSH_COMMAND", "SSL_CERT_FILE", "REQUESTS_CA_BUNDLE", "OPENAI_BASE_URL",
		"ANTHROPIC_BASE_URL", "GITHUB_TOKEN", "ORG", "org_x", "LC_", "HOME", "Https_Proxy",
		"ORG_API_KEY", "ORG_DEPLOY_TOKEN", "ORG_DB_PASSWORD",
	} {
		p := LoadOrg(orgFile(t, "managed:\n  env:\n    set:\n      "+name+": x\n"))
		if p.Err == nil {
			t.Errorf("env.set %s parsed", name)
		}
	}
	for _, name := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY", "no_proxy", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "ORG_TEAM", "ORG_A1"} {
		p := LoadOrg(orgFile(t, "managed:\n  env:\n    set:\n      "+name+": x\n"))
		if p.Err != nil {
			t.Errorf("env.set %s refused: %v", name, p.Err)
		}
	}
}

func TestManagedValueRules(t *testing.T) {
	bad := []string{
		"managed:\n  env:\n    set:\n      TZ: \"a\\nb\"\n",
		"managed:\n  env:\n    set:\n      TZ: \"" + strings.Repeat("x", 1025) + "\"\n",
		"managed:\n  bogus: 1\n",
		"managed:\n  privacy:\n    shares: maybe\n",
		"managed:\n  privacy:\n    log_level_max: warn\n",
		"managed:\n  default_model: claude-opus-5-5\n  models_allowed: [claude-sonnet-5-5]\n",
		"managed:\n  default_model: \"bad model\"\n",
		"managed:\n  env:\n    deny: [\"BAD NAME\"]\n",
	}
	for _, doc := range bad {
		if p := LoadOrg(orgFile(t, doc)); p.Err == nil {
			t.Errorf("parsed: %q", doc)
		}
	}
	var many strings.Builder
	many.WriteString("managed:\n  env:\n    set:\n")
	for i := 0; i < 33; i++ {
		many.WriteString("      ORG_V" + string(rune('A'+i%26)) + string(rune('A'+i/26)) + ": x\n")
	}
	if p := LoadOrg(orgFile(t, many.String())); p.Err == nil {
		t.Error("33 env names parsed (cap 32)")
	}
}

func TestManagedMemoryOffTurnsMemoryOff(t *testing.T) {
	m := Merge(LoadOrg(orgFile(t, "managed:\n  privacy:\n    memory: \"off\"\n")), Load(t.TempDir()))
	if r := m.MemoryRules(); r.Enabled || r.Inject {
		t.Fatalf("memory rules = %+v", r)
	}
}

func TestManagedFailsClosedWithTheOrgFile(t *testing.T) {
	r := Merge(LoadOrg(orgFile(t, "managed:\n  env:\n    set:\n      PATH: /tmp\n")), Load(t.TempDir())).ManagedRules()
	if r.Err == nil {
		t.Fatal("a refused managed: did not fail the rules")
	}
}

func TestManagedSummaryNamesNoValue(t *testing.T) {
	r := Merge(LoadOrg(orgFile(t, managedDoc)), Load(t.TempDir())).ManagedRules()
	s := r.Summary()
	if strings.Contains(s, "proxy.corp") || strings.Contains(s, "platform") || !strings.Contains(s, "env.set") || !strings.Contains(s, "HTTPS_PROXY") {
		t.Fatalf("summary = %q", s)
	}
}
