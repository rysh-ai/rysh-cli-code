// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/crashreport"
	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// Design 154 (CRASH-REPORT): `rysh crash-report send <file>` sends a pending
// report with the stored login, and `rysh privacy` lists crash reports with
// the desktop app's on/off state (claims C-3), read from the user-level file
// ~/.rysh/crash-reports/settings.json (off unless it says true).

func TestCrashReportCmdUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"send"}, {"send", "a", "b"}, {"bogus"}} {
		err := crashReportCmd(args, t.TempDir(), func() (string, error) { return t.TempDir(), nil }, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "usage") {
			t.Errorf("%v: want usage, got %v", args, err)
		}
	}
}

func TestCrashReportCmdNotSignedIn(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "pending"), 0o700)
	f := filepath.Join(dir, "pending", "a.json")
	_ = os.WriteFile(f, []byte(`{}`), 0o600)
	err := crashReportCmd([]string{"send", f}, dir, func() (string, error) { return t.TempDir(), nil }, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "not signed in") {
		t.Fatalf("want not signed in, got %v", err)
	}
}

func TestPrivacyListsCrashReportsWithTheAppSetting(t *testing.T) {
	t.Setenv(localonly.EnvVar, "")
	localonly.Set(false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	line := func() string {
		var out bytes.Buffer
		runPrivacyCmd(config.Config{}, &out)
		for _, l := range strings.Split(out.String(), "\n") {
			if strings.Contains(l, "crash-reports:") {
				return l
			}
		}
		t.Fatalf("no crash-reports line:\n%s", out.String())
		return ""
	}
	if l := line(); !strings.Contains(l, " off ") {
		t.Errorf("no settings file: want off, got %q", l)
	}
	d := filepath.Join(home, ".rysh", "crash-reports")
	_ = os.MkdirAll(d, 0o700)
	_ = os.WriteFile(filepath.Join(d, "settings.json"), []byte(`{"sendCrashReports":"true"}`), 0o600)
	if l := line(); !strings.Contains(l, " off ") {
		t.Errorf("non-boolean: want off, got %q", l)
	}
	_ = os.WriteFile(filepath.Join(d, "settings.json"), []byte(`{"sendCrashReports":true}`), 0o600)
	if l := line(); !strings.Contains(l, " on ") {
		t.Errorf("true: want on, got %q", l)
	}
	localonly.Set(true)
	t.Cleanup(func() { localonly.Set(false) })
	if l := line(); !strings.Contains(l, "blocked") {
		t.Errorf("local-only: want blocked, got %q", l)
	}
}

func TestCrashReportExitCodeTellsSentButNotMovedApart(t *testing.T) {
	if c := crashReportExitCode(fmt.Errorf("x: %w", crashreport.ErrSentNotMoved)); c != 3 {
		t.Errorf("sent but not moved: exit %d, want 3", c)
	}
	if c := crashReportExitCode(errors.New("HTTP 400")); c != 1 {
		t.Errorf("refused: exit %d, want 1", c)
	}
}
