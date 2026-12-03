// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
)

// usageFixture writes one Claude Code reply on 2026-11-21 under a fresh dir.
func usageFixture(t *testing.T) usagehist.Options {
	t.Helper()
	dir := t.TempDir()
	proj := filepath.Join(dir, "projects", "p")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"assistant","timestamp":"2026-11-21T10:00:00Z","requestId":"r1","cwd":"/w/alpha","message":{"id":"m1","model":"claude-opus-4-8","usage":{"input_tokens":1000,"output_tokens":100}}}` + "\n"
	f := filepath.Join(proj, "s.jsonl")
	if err := os.WriteFile(f, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(f, now, now); err != nil {
		t.Fatal(err)
	}
	return usagehist.Options{ClaudeDir: filepath.Join(dir, "projects"), Now: now, WorkspaceOf: func(c string) string { return c }}
}

func TestUsageHistoryTableSaysWhatTheNumbersAre(t *testing.T) {
	var b bytes.Buffer
	if err := runUsageHistory([]string{"usage", "history", "--days", "7"}, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"claude-opus-4-8", "list-price equivalent", "reported by your machine", "2026-11-16", "2026-11-22"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

func TestUsageHistoryByWorkspaceShowsTheBasename(t *testing.T) {
	var b bytes.Buffer
	if err := runUsageHistory([]string{"usage", "history", "--by", "workspace"}, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), "alpha") || strings.Contains(b.String(), "/w/alpha") {
		t.Fatalf("want the basename only:\n%s", b.String())
	}
}

func TestUsageHistoryJSON(t *testing.T) {
	var b bytes.Buffer
	if err := runUsageHistory([]string{"usage", "history", "--json"}, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	var s usagehist.Scan
	if err := json.Unmarshal(b.Bytes(), &s); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b.String())
	}
	if len(s.Rows) != 1 || s.Rows[0].In != 1000 {
		t.Fatalf("rows = %+v", s.Rows)
	}
}

func TestUsageHistoryCSVIsWrittenOnceAndNamed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.csv")
	var b bytes.Buffer
	args := []string{"usage", "history", "--csv", path}
	if err := runUsageHistory(args, usageFixture(t), &b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), path) {
		t.Fatalf("output does not name the file:\n%s", b.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(data), "day,harness,model,workspace,") {
		t.Fatalf("csv = %q, %v", data, err)
	}
	if err := runUsageHistory(args, usageFixture(t), &b); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Fatalf("second write err = %v, want a refusal naming the existing file", err)
	}
}

func TestUsageHistoryRefusesBadArguments(t *testing.T) {
	for _, args := range [][]string{
		{"usage"},
		{"usage", "nope"},
		{"usage", "history", "--days", "14"},
		{"usage", "history", "--by", "member"},
		{"usage", "history", "--csv"},
		{"usage", "history", "--what"},
	} {
		if err := runUsageHistory(args, usageFixture(t), &bytes.Buffer{}); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}
