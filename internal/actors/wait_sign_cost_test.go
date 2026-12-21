// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/waitsign"
)

// E-115: a busy claude appends to its transcript about every second, and the
// watcher re-read and re-parsed the last 2 MB each time, in every claude
// pane. It now reads only what the transcript grew by.
func TestWaitReaderReadsOnlyWhatTheTranscriptGrew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	var b strings.Builder
	for i := 0; b.Len() < 1<<20; i++ {
		fmt.Fprintf(&b, `{"type":"user","timestamp":"2026-12-02T01:00:00Z","message":{"content":"history line %d"}}`+"\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	const sid = "0f6c1f2e-6a5b-4c3d-8e9f-0a1b2c3d4e5f"
	now := time.Now()
	r := &waitReader{sid: sid, path: path, foundAt: now}
	if st := r.read(sid, now); st.Sign != waitsign.None {
		t.Fatalf("history only: %+v, want no sign", st)
	}
	first := r.readBytes

	ln := `{"type":"assistant","timestamp":"2026-12-02T01:01:00Z","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"description":"Run tests","command":"go test ./..."}}]}}` + "\n"
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(ln); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	later := now.Add(2 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}

	if st := r.read(sid, later); st.Sign != waitsign.Shell {
		t.Fatalf("after the append: %+v, want Shell", st)
	}
	if got := r.readBytes - first; got > int64(len(ln))+4096 {
		t.Fatalf("a %d-byte append re-read %d bytes of the transcript", len(ln), got)
	}
}
