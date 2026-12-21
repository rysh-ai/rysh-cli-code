// SPDX-License-Identifier: Apache-2.0

package cdp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Design 120 S3 (web pane typing): insert_text types a viewer's text at the
// page's caret as trusted input, the way a keyboard would: Input.insertText per
// line and a real Enter between lines. It focuses nothing and selects nothing
// (no Runtime.evaluate), so it never moves the caret the viewer placed.
func TestInsertTextTypesAtTheCaretAsTrustedInput(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	b.sessionID = "s1"

	if _, _, err := b.Do("insert_text", json.RawMessage(`{"text":"héllo\nwörld"}`)); err != nil {
		t.Fatalf("insert_text: %v", err)
	}
	ins := f.waitFor(t, "Input.insertText", 2)
	if !strings.Contains(string(ins[0]), `"text":"héllo"`) || !strings.Contains(string(ins[1]), `"text":"wörld"`) {
		t.Fatalf("Input.insertText calls = %s, want one per line", ins)
	}
	keys := f.waitFor(t, "Input.dispatchKeyEvent", 1)
	if !strings.Contains(string(keys[0]), `"key":"Enter"`) {
		t.Fatalf("lines must be joined by a real Enter, got %s", keys[0])
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.methods {
		if m == "Runtime.evaluate" {
			t.Fatal("insert_text ran page JS; it must type at the caret without focusing or selecting")
		}
	}
}

func TestInsertTextNeedsText(t *testing.T) {
	f, url := newFakeDevTools(t)
	b, err := connect(context.Background(), url, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.conn.Close() }()
	b.sessionID = "s1"

	if _, _, err := b.Do("insert_text", json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "insert_text requires params.text") {
		t.Fatalf("insert_text without text = %v, want a visible error", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.methods {
		if strings.HasPrefix(m, "Input.") {
			t.Fatalf("an empty insert_text reached CDP: %s", m)
		}
	}
}
