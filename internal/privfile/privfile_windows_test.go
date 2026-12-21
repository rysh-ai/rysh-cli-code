// SPDX-License-Identifier: Apache-2.0

//go:build windows

package privfile

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// P8-5 (security-lead ledger 479): read the DACL back instead of a mode.

func testTokenUser(t *testing.T) string {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("token user: %v", err)
	}
	return u.User.Sid.String()
}

func saFor(t *testing.T, sddl string) *windows.SecurityAttributes {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatalf("SDDL %q: %v", sddl, err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa
}

// fileWithSDDL creates path holding "x" under exactly the given descriptor.
func fileWithSDDL(t *testing.T, path, sddl string) {
	t.Helper()
	p, _ := windows.UTF16PtrFromString(path)
	h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, saFor(t, sddl), windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	f := os.NewFile(uintptr(h), path)
	f.Write([]byte("x"))
	f.Close()
}

func dirWithSDDL(t *testing.T, path, sddl string) {
	t.Helper()
	p, _ := windows.UTF16PtrFromString(path)
	if err := windows.CreateDirectory(p, saFor(t, sddl)); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
}

// readBack returns the DACL's protected bit and its ACEs (type, flags, SID).
type aceInfo struct {
	typ, flags uint8
	sid        string
}

func readBack(t *testing.T, path string) (bool, []aceInfo) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("read descriptor %s: %v", path, err)
	}
	ctl, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		t.Fatalf("DACL of %s: %v (nil=%v)", path, err, acl == nil)
	}
	var out []aceInfo
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			t.Fatal(err)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		out = append(out, aceInfo{ace.Header.AceType, ace.Header.AceFlags, sid.String()})
	}
	return ctl&windows.SE_DACL_PROTECTED != 0, out
}

func wantOneOwnerACE(t *testing.T, path, user string) {
	t.Helper()
	prot, aces := readBack(t, path)
	if !prot {
		t.Errorf("%s: DACL is not protected (it inherits)", path)
	}
	if len(aces) != 1 || aces[0].typ != windows.ACCESS_ALLOWED_ACE_TYPE || aces[0].sid != user {
		t.Errorf("%s: ACEs %+v, want exactly one ALLOW for the token user %s", path, aces, user)
	}
}

func TestWindowsWriteFileIsOneProtectedOwnerACE(t *testing.T) {
	u := testTokenUser(t)
	p := filepath.Join(t.TempDir(), "token")
	if err := WriteFile(p, []byte("s")); err != nil {
		t.Fatal(err)
	}
	wantOneOwnerACE(t, p, u)
}

func TestWindowsCreateTempIsOneProtectedOwnerACE(t *testing.T) {
	u := testTokenUser(t)
	f, err := CreateTemp(t.TempDir(), ".machine-secret-*")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	wantOneOwnerACE(t, f.Name(), u)
}

func TestWindowsWriteFileOverALooseFileTightensIt(t *testing.T) {
	u := testTokenUser(t)
	p := filepath.Join(t.TempDir(), "token")
	fileWithSDDL(t, p, "D:P(A;;FA;;;"+u+")(A;;FR;;;WD)")
	if err := WriteFile(p, []byte("s")); err != nil {
		t.Fatal(err)
	}
	wantOneOwnerACE(t, p, u)
}

func TestWindowsMkdirAllIsOneProtectedOwnerACE(t *testing.T) {
	u := testTokenUser(t)
	d := filepath.Join(t.TempDir(), "a", "b")
	if err := MkdirAll(d); err != nil {
		t.Fatal(err)
	}
	wantOneOwnerACE(t, d, u)
	wantOneOwnerACE(t, filepath.Dir(d), u)
}

func TestWindowsCheckRefuses(t *testing.T) {
	u := testTokenUser(t)
	dir := t.TempDir()
	for name, sddl := range map[string]string{
		"everyone":      "D:P(A;;FA;;;" + u + ")(A;;FR;;;WD)",
		"users":         "D:P(A;;FA;;;" + u + ")(A;;FR;;;BU)",
		"authenticated": "D:P(A;;FA;;;" + u + ")(A;;FR;;;AU)",
		"null-dacl":     "D:NO_ACCESS_CONTROL",
	} {
		p := filepath.Join(dir, name)
		fileWithSDDL(t, p, sddl)
		if err := Check(p); err == nil {
			t.Errorf("Check passed a %s file", name)
		}
	}
}

func TestWindowsCheckRefusesAFileUnderAPermissiveParent(t *testing.T) {
	u := testTokenUser(t)
	d := filepath.Join(t.TempDir(), "open")
	dirWithSDDL(t, d, "D:P(A;OICI;FA;;;"+u+")(A;OICI;FR;;;WD)")
	f := filepath.Join(d, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Check(f); err == nil {
		t.Error("Check passed a file that inherits Everyone from its parent")
	}
	if err := Check(d); err == nil {
		t.Error("Check passed a dir that grants Everyone")
	}
	if err := MkdirAll(d); err == nil {
		t.Error("MkdirAll accepted an existing dir that grants Everyone")
	}
}

func TestWindowsCheckAcceptsAProfileDefault(t *testing.T) {
	u := testTokenUser(t)
	d := filepath.Join(t.TempDir(), "profile")
	dirWithSDDL(t, d, "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;"+u+")")
	f := filepath.Join(d, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{d, f} {
		if err := Check(p); err != nil {
			t.Errorf("Check refused a profile-default %s: %v", p, err)
		}
	}
}

func TestWindowsCheckSkipsInheritOnlyAndDenyACEs(t *testing.T) {
	u := testTokenUser(t)
	d := filepath.Join(t.TempDir(), "d")
	dirWithSDDL(t, d, "D:P(A;OICI;FA;;;"+u+")(A;OICIIO;FR;;;WD)(D;;FA;;;BU)")
	if err := Check(d); err != nil {
		t.Errorf("Check refused a dir whose only extra ALLOW is inherit-only: %v", err)
	}
	f := filepath.Join(d, "f")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Check(f); err == nil {
		t.Error("Check passed a file that inherited the Everyone ACE")
	}
}

func TestWindowsMkdirAllOwnerOnlyNewDirsOnly(t *testing.T) {
	u := testTokenUser(t)
	open := filepath.Join(t.TempDir(), "open")
	dirWithSDDL(t, open, "D:P(A;OICI;FA;;;"+u+")(A;OICI;FR;;;WD)")
	d := filepath.Join(open, "a", "b")
	if err := MkdirAllOwnerOnly(d); err != nil {
		t.Fatal(err)
	}
	wantOneOwnerACE(t, d, u)
	wantOneOwnerACE(t, filepath.Dir(d), u)
	if _, aces := readBack(t, open); len(aces) != 2 {
		t.Errorf("existing dir ACEs changed: %+v", aces)
	}
}

func TestWindowsTightenDir(t *testing.T) {
	u := testTokenUser(t)
	d := filepath.Join(t.TempDir(), "d")
	dirWithSDDL(t, d, "D:P(A;OICI;FA;;;"+u+")(A;OICI;FR;;;WD)")
	if err := TightenDir(d); err != nil {
		t.Fatal(err)
	}
	wantOneOwnerACE(t, d, u)
}

// P8W-3 (ledger 503): GetNamedSecurityInfo follows reparse points, so Check
// refuses one before reading any descriptor.
func TestWindowsCheckRefusesAReparsePoint(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := WriteFile(target, []byte("s")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlink privilege on this host: %v", err)
	}
	if err := Check(link); err == nil {
		t.Fatal("Check passed a symlink to an owner-only file")
	}
	if err := checkOwnerOnly(link, nil); err == nil {
		t.Fatal("checkOwnerOnly read through a reparse point")
	}
}
