// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLaunchArgs(t *testing.T) {
	args := launchArgs(LaunchOptions{UserDataDir: "/tmp/x", Headless: true, URL: "https://example.com"})
	joined := strings.Join(args, " ")
	for _, want := range []string{"--remote-debugging-port=0", "--user-data-dir=/tmp/x", "--headless=new"} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q: %s", want, joined)
		}
	}
	// F-46: the target URL must NOT be on the command line. A Chromium launched
	// at a URL auto-repeats every key injected over CDP — one press produced an
	// unbounded ~400/second stream — so Launch starts at about:blank and
	// navigates after attaching. This assertion replaces one that required the
	// opposite; it is the behaviour that was measured, not a convention.
	if strings.Contains(joined, "https://example.com") {
		t.Errorf("the target URL must not be a launch argument (F-46): %s", joined)
	}
	if !strings.HasSuffix(joined, "about:blank") {
		t.Errorf("launch must start at about:blank: %s", joined)
	}
	// Headed launch omits the headless flag.
	headed := strings.Join(launchArgs(LaunchOptions{UserDataDir: "/tmp/x"}), " ")
	if strings.Contains(headed, "--headless") {
		t.Error("headed launch must not pass --headless")
	}
	if !strings.Contains(headed, "about:blank") {
		t.Error("empty URL should default to about:blank")
	}
}

// A temp-dir profile must not touch the macOS keychain (that is what popped
// "A keychain cannot be found" on every e2e launch); a saved profile must keep
// it, or its encrypted cookies become unreadable.
func TestLaunchArgsMockKeychainOnlyForTempProfiles(t *testing.T) {
	tmpProfile := filepath.Join(t.TempDir(), "profile")
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir to stand in for a saved profile")
	}
	savedProfile := filepath.Join(home, ".rysh-test-not-created", "profile")
	if isThrowawayProfile(savedProfile) {
		t.Skip("home is inside the temp dir on this host")
	}
	for _, headless := range []bool{true, false} {
		got := strings.Join(launchArgs(LaunchOptions{UserDataDir: tmpProfile, Headless: headless}), " ")
		if !strings.Contains(got, "--use-mock-keychain") {
			t.Errorf("headless=%v temp profile: missing --use-mock-keychain: %s", headless, got)
		}
		got = strings.Join(launchArgs(LaunchOptions{UserDataDir: savedProfile, Headless: headless}), " ")
		if strings.Contains(got, "--use-mock-keychain") {
			t.Errorf("headless=%v saved profile: must keep the real keychain: %s", headless, got)
		}
	}
	if isThrowawayProfile(os.TempDir()) {
		t.Error("the temp dir itself is not a profile inside it")
	}
}

func TestDevtoolsWaitTimeout(t *testing.T) {
	if d := devtoolsWaitTimeout(LaunchOptions{}); d != 20*time.Second {
		t.Errorf("default wait = %v, want 20s", d)
	}
	if d := devtoolsWaitTimeout(LaunchOptions{WaitTimeout: 50 * time.Second}); d != 50*time.Second {
		t.Errorf("override wait = %v, want 50s", d)
	}
	if d := devtoolsWaitTimeout(LaunchOptions{WaitTimeout: -time.Second}); d != 20*time.Second {
		t.Errorf("negative wait = %v, want default 20s", d)
	}
}

func TestActionParams_TabIDTolerance(t *testing.T) {
	var a actionParams
	if err := json.Unmarshal([]byte(`{"tab_id": 123}`), &a); err != nil || a.TabID != "123" {
		t.Errorf("numeric tab_id: %+v err=%v", a, err)
	}
	var b actionParams
	if err := json.Unmarshal([]byte(`{"tab_id": "target-abc"}`), &b); err != nil || b.TabID != "target-abc" {
		t.Errorf("string tab_id: %+v err=%v", b, err)
	}
}

func TestJSStr(t *testing.T) {
	got := jsStr(`he said "hi" </script>` + "\nnewline")
	if !strings.HasPrefix(got, `"`) || strings.Contains(got, "\n") {
		t.Errorf("jsStr must produce a single-line JS literal: %s", got)
	}
}

// TestIntegration_HeadlessBrowser exercises the real pipeline against a local
// Chromium: launch → navigate (loopback http page) → observe → interact → screenshot →
// tabs. Skipped when no browser binary is available (CI without Chromium).
func TestIntegration_HeadlessBrowser(t *testing.T) {
	if FindChromium() == "" {
		t.Skip("no Chromium/Chrome binary available")
	}
	if testing.Short() {
		t.Skip("short mode")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 50s wait inside the 60s ctx: the 20s default flaked on CI under -race
	// (cold Chromium start + race-instrumented siblings on a loaded runner).
	b, err := Launch(ctx, LaunchOptions{UserDataDir: settledTempDir(t), Headless: true, WaitTimeout: 50 * time.Second})
	if err != nil {
		t.Fatalf("launch: %v", err)
	}
	defer b.Close()

	// Served over loopback http: rysh browsers open http(s) pages only
	// (design 120 B-1), so the page is no longer a data: URL.
	page := servePage(t, `<html><head><title>rysh-test</title></head><body>`+
		`<h1 id="hd">Hello Rysh</h1>`+
		`<input id="name" placeholder="type here">`+
		`<button id="btn" data-testid="go" onclick="document.getElementById('hd').innerText='Clicked'">Go</button>`+
		`</body></html>`)

	do := func(action, params string) json.RawMessage {
		t.Helper()
		res, _, err := b.Do(action, json.RawMessage(params))
		if err != nil {
			t.Fatalf("%s: %v", action, err)
		}
		return res
	}

	// navigate + get_text
	do("navigate", `{"url":`+jsStr(page)+`}`)
	txt := string(do("get_text", `{}`))
	if !strings.Contains(txt, "Hello Rysh") {
		t.Fatalf("get_text: %s", txt)
	}

	// type via CSS selector, read back via get_value
	do("type", `{"selector":"#name","text":"halil"}`)
	if v := string(do("get_value", `{"selector":"#name"}`)); !strings.Contains(v, "halil") {
		t.Fatalf("get_value: %s", v)
	}

	// click via testid: selector, verify the DOM changed (observe→act→verify)
	do("click", `{"selector":"testid:go"}`)
	if txt := string(do("get_text", `{"selector":"#hd"}`)); !strings.Contains(txt, "Clicked") {
		t.Fatalf("click did not take effect: %s", txt)
	}

	// get_elements with attributes
	els := string(do("get_elements", `{"selector":"button","attributes":["data-testid"]}`))
	if !strings.Contains(els, `"data-testid":"go"`) {
		t.Fatalf("get_elements: %s", els)
	}

	// execute_js
	if v := string(do("execute_js", `{"code":"1+41"}`)); !strings.Contains(v, "42") {
		t.Fatalf("execute_js: %s", v)
	}

	// screenshot returns base64 PNG data
	_, shot, err := b.Do("screenshot", json.RawMessage(`{}`))
	if err != nil || len(shot) < 100 {
		t.Fatalf("screenshot: len=%d err=%v", len(shot), err)
	}

	// tabs: new_tab → get_tabs(2) → switch back by index → close the extra
	do("new_tab", `{"url":"about:blank"}`)
	tabs := string(do("get_tabs", `{}`))
	if !strings.Contains(tabs, "rysh-test") {
		t.Fatalf("get_tabs should list the original page: %s", tabs)
	}
	do("switch_tab", `{"url_pattern":"*127.0.0.1*"}`)
	if txt := string(do("get_text", `{"selector":"#hd"}`)); !strings.Contains(txt, "Clicked") {
		t.Fatalf("switch_tab landed on wrong tab: %s", txt)
	}
}
