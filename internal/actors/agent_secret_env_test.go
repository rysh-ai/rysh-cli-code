// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/policy"
)

// E1-CX daemon side (agent_secret_env.go, EC-3): the daemon writes only
// allow-listed names from the pane's ##secret store, 0600 in a 0700 dir, only
// for a line with an exec-clean branch; leftovers go at the sweep and on pane
// close; the typed line carries names and a path, never a value.

// fakeAgentSecret is a fixture, not credential-shaped.
const fakeAgentSecret = "fixture-agent-secret-b"

const secretPane = "0f0f0f0f-1111-2222-3333-444444444444"

func secretWorkspace(t *testing.T) (*WorkspaceActor, string) {
	t.Helper()
	t.Chdir(t.TempDir()) // isolate from any project-local .rysh/secrets
	home := t.TempDir()
	old := agentSecretsHome
	agentSecretsHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { agentSecretsHome = old })
	withAgentBinary(t, "/opt/rysh/bin/rysh")
	w := &WorkspaceActor{secrets: newSecretStore(nil, map[string]map[string]string{
		"default": {"CURSOR_API_KEY": fakeAgentSecret},
	})}
	return w, home
}

// secretEnvWindowsSkip skips on Windows, where --secret-env is refused on
// purpose (agentenv.SecretEnvSupported: the one-shot file's owner and mode
// checks have no meaning there, so nothing is staged). It first checks that
// refusal: nothing is written and no dir is handed back.
func secretEnvWindowsSkip(t *testing.T, w *WorkspaceActor, home string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		return
	}
	dir, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"CURSOR_API_KEY"})
	if err == nil || dir != "" {
		t.Fatalf("Windows staged a secret-env file: dir %q, err %v", dir, err)
	}
	if _, err := os.Lstat(filepath.Join(home, ".rysh", "agent-secrets")); !os.IsNotExist(err) {
		t.Fatal("Windows wrote under agent-secrets for a refused secret-env")
	}
	t.Skipf("SKIP on windows (NOT a pass): --secret-env is refused there (%v); the one-shot file is checked on unix only", err)
}

func TestStageAgentSecretsWritesTheOneShotFile(t *testing.T) {
	w, home := secretWorkspace(t)
	secretEnvWindowsSkip(t, w, home)
	old := agentSecretSweep
	agentSecretSweep = 50 * time.Millisecond
	t.Cleanup(func() { agentSecretSweep = old })

	dir, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"CURSOR_API_KEY"})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".rysh", "agent-secrets", secretPane); dir != want {
		t.Fatalf("dir = %q, want %q", dir, want)
	}
	if fi, err := os.Lstat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode: %v %v", fi, err)
	}
	p := filepath.Join(dir, "CURSOR_API_KEY")
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(p); string(b) != fakeAgentSecret {
		t.Fatal("the file does not hold the pane's secret")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Lstat(p); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the sweep did not remove the unused file")
		}
		time.Sleep(20 * time.Millisecond)
	}

	if _, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"CURSOR_API_KEY"}); err != nil {
		t.Fatal(err)
	}
	dropAgentSecretDir(secretPane)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("pane close left the dir: %v", err)
	}
}

func TestStageAgentSecretsRefusals(t *testing.T) {
	t.Run("off-list name", func(t *testing.T) {
		w, _ := secretWorkspace(t)
		if _, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"OPENAI_API_KEY"}); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("codex waits for EC-2", func(t *testing.T) {
		w, _ := secretWorkspace(t)
		if _, err := w.stageAgentSecrets(secretPane, nativeAgentCodex, []string{"OPENAI_API_KEY"}); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("policy off", func(t *testing.T) {
		w, _ := secretWorkspace(t)
		w.policy = &policy.Policy{SecretEnvOff: true}
		if _, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"CURSOR_API_KEY"}); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("no exec-clean line (EC-3)", func(t *testing.T) {
		w, home := secretWorkspace(t)
		withAgentBinary(t, "")
		if _, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"CURSOR_API_KEY"}); err == nil {
			t.Fatal("accepted")
		}
		if _, err := os.Lstat(filepath.Join(home, ".rysh", "agent-secrets")); !os.IsNotExist(err) {
			t.Error("something was written for a line with no exec-clean branch")
		}
	})
	t.Run("the environment is never a source", func(t *testing.T) {
		w, _ := secretWorkspace(t)
		w.secrets = newSecretStore(nil, nil)
		t.Setenv("CURSOR_API_KEY", "FAKE-ENV")
		if _, err := w.stageAgentSecrets(secretPane, nativeAgentCursor, []string{"CURSOR_API_KEY"}); err == nil {
			t.Fatal("a value from the process environment was handed over")
		}
	})
	t.Run("a pane id that is a path", func(t *testing.T) {
		w, _ := secretWorkspace(t)
		if _, err := w.stageAgentSecrets("../x", nativeAgentCursor, []string{"CURSOR_API_KEY"}); err == nil {
			t.Fatal("accepted")
		}
	})
}

func TestSecretEnvOnTheExecCleanBranchOnly(t *testing.T) {
	withAgentBinary(t, "/opt/rysh/bin/rysh")
	line := nativeAgentCommand(nativeAgentSpec{Kind: nativeAgentCursor, SecretEnv: []string{"CURSOR_API_KEY"}, SecretDir: "/h/.rysh/agent-secrets/" + secretPane})
	first, rest, _ := strings.Cut(line, " || ")
	if !strings.Contains(first, "--secret-env 'CURSOR_API_KEY' --secret-dir '/h/.rysh/agent-secrets/"+secretPane+"'") {
		t.Fatalf("exec-clean branch lacks the flags: %s", line)
	}
	if strings.Contains(rest, "--secret") {
		t.Errorf("the fallback branch carries the flags: %s", rest)
	}
	if strings.Contains(line, fakeAgentSecret) {
		t.Error("a value reached the typed line")
	}
}

func TestResumeCarriesTheStampedNames(t *testing.T) {
	w, home := secretWorkspace(t)
	p := ansaPane{ID: secretPane, Meta: map[string]string{metaAgentNative: "1", metaAgentKind: nativeAgentCursor, metaAgentSecretEnv: "CURSOR_API_KEY"}}
	deliveries, _, _ := nativeResumePlan([]ansaPane{p}, func(string) (string, error) { return "", nil }, func(string) bool { return true }, nil)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %+v", deliveries)
	}
	d := deliveries[0]
	if d.Kind != nativeAgentCursor || len(d.SecretEnv) != 1 || d.SecretEnv[0] != "CURSOR_API_KEY" {
		t.Fatalf("delivery lost the names: %+v", d)
	}
	// The resume loop stages the files before it types this line, and on
	// Windows that staging refuses, so the line is never typed there.
	secretEnvWindowsSkip(t, w, home)
	if !strings.Contains(d.Command, "--secret-dir '"+filepath.Join(home, ".rysh", "agent-secrets", secretPane)+"'") {
		t.Errorf("resume line lacks the pane's dir: %s", d.Command)
	}
}
