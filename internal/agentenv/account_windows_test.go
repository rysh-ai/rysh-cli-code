// SPDX-License-Identifier: Apache-2.0

//go:build windows

package agentenv

import (
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// P8b (security-lead ledger 479 P8-6): on Windows the "world-readable" token
// is a DACL that lets Everyone read it; exec-clean refuses it through
// privfile.Check, the same way it refuses a 0644 file on Unix.
func TestExecCleanRefusesAnEveryoneReadableAccountDACL(t *testing.T) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("token user: %v", err)
	}
	home := t.TempDir()
	dir := ClaudeAccountDir(home)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + u.User.Sid.String() + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	p := ClaudeAccountTokenFile(dir)
	name, _ := windows.UTF16PtrFromString(p)
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("create %s: %v", p, err)
	}
	f := os.NewFile(uintptr(h), p)
	if _, err := f.Write([]byte(fakeAccountToken + "\n")); err != nil {
		t.Fatal(err)
	}
	f.Close()

	env, _, stderr := runMain(t, "claude", home)
	if v, _ := countName(env, ClaudeOAuthTokenEnv); v != "FAKE-OLD" {
		t.Fatal("an Everyone-readable token file was used")
	}
	if !strings.Contains(stderr, "readable by others") || strings.Contains(stderr, fakeAccountToken) {
		t.Fatalf("stderr = %q", stderr)
	}
}
