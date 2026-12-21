// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// security-lead-rysh-code 16132 LOW-1: speaker.json holds the meeting
// transcript, so it is private (0600), also when an older record exists.
func TestWriteSpeakerRecordIsPrivate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "speaker.json")
	if err := os.WriteFile(p, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeSpeakerRecord(dir, speakerRecord{Say: "hey rysh"}); err != nil {
		t.Fatalf("writeSpeakerRecord: %v", err)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("speaker.json mode %v; want 0600", st.Mode().Perm())
	}
	fresh := filepath.Join(dir, "new")
	if err := writeSpeakerRecord(fresh, speakerRecord{}); err != nil {
		t.Fatalf("writeSpeakerRecord (new dir): %v", err)
	}
	st, err = os.Stat(filepath.Join(fresh, "speaker.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("new speaker.json mode %v; want 0600", st.Mode().Perm())
	}
}
