// SPDX-License-Identifier: Apache-2.0

//go:build windows

package privfile

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tokenUser is the SID of the process token's user (P8-2): not the file's
// owner field, which reads Administrators for an elevated process.
func tokenUser() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("token user: %w", err)
	}
	return u.User.Sid, nil
}

// ownerOnlySA is a protected DACL with one ACE: the token user, full control.
// Directories carry it to the objects created inside them (OICI).
func ownerOnlySA(dir bool) (*windows.SecurityAttributes, error) {
	u, err := tokenUser()
	if err != nil {
		return nil, err
	}
	inherit := ""
	if dir {
		inherit = "OICI"
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;" + inherit + ";FA;;;" + u.String() + ")")
	if err != nil {
		return nil, fmt.Errorf("owner-only descriptor: %w", err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa, nil
}

// createPrivateTemp creates a new file whose DACL is owner-only AT CREATE
// (P8-1): the bytes never sit under an inherited ACL.
func createPrivateTemp(dir, pattern string) (*os.File, error) {
	sa, err := ownerOnlySA(false)
	if err != nil {
		return nil, err
	}
	for i := 0; i < 10; i++ {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, err
		}
		name := filepath.Join(dir, tempName(pattern, hex.EncodeToString(rnd[:])))
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return nil, err
		}
		h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, 0, sa,
			windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err == windows.ERROR_FILE_EXISTS {
			continue
		}
		if err != nil {
			return nil, &os.PathError{Op: "create", Path: name, Err: err}
		}
		return os.NewFile(uintptr(h), name), nil
	}
	return nil, fmt.Errorf("create temp in %s: too many name collisions", dir)
}

func mkdirPrivate(path string) error {
	sa, err := ownerOnlySA(true)
	if err != nil {
		return err
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err := windows.CreateDirectory(p, sa); err != nil {
		if err == windows.ERROR_ALREADY_EXISTS {
			return &os.PathError{Op: "mkdir", Path: path, Err: os.ErrExist}
		}
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// checkOwnerOnly fails closed (P8-3): an unreadable descriptor, a NULL DACL,
// an ACE type it does not know, or an effective ALLOW ACE (inherit-only ACEs
// skipped) for any SID but the token user, SYSTEM or Administrators.
func checkOwnerOnly(path string, _ os.FileInfo) error {
	// GetNamedSecurityInfo follows reparse points (P8W-3): refuse one first.
	// GetFileAttributes reads the link itself, never its target.
	p16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fmt.Errorf("privfile: %w", err)
	}
	attrs, err := windows.GetFileAttributes(p16)
	if err != nil {
		return fmt.Errorf("privfile: %s: %w", path, err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return fmt.Errorf("privfile: %s is a reparse point (symlink or junction)", path)
	}
	u, err := tokenUser()
	if err != nil {
		return fmt.Errorf("privfile: %w", err)
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return fmt.Errorf("privfile: %w", err)
	}
	admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return fmt.Errorf("privfile: %w", err)
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("privfile: %s: unreadable security descriptor: %w", path, err)
	}
	acl, _, err := sd.DACL()
	if err != nil || acl == nil {
		return fmt.Errorf("privfile: %s has no DACL (everyone has access)", path)
	}
	for i := uint32(0); i < uint32(acl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(acl, i, &ace); err != nil {
			return fmt.Errorf("privfile: %s: ACE %d unreadable: %w", path, i, err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			continue
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		default:
			return fmt.Errorf("privfile: %s: ACE %d has type %d, which this check does not read", path, i, ace.Header.AceType)
		}
		if ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if sid.Equals(u) || sid.Equals(system) || sid.Equals(admins) {
			continue
		}
		return fmt.Errorf("privfile: %s is readable by %s, not only its owner", path, sid.String())
	}
	return nil
}

// tightenDir replaces an existing directory's DACL with the protected
// owner-only one that new children inherit.
func tightenDir(path string) error {
	sa, err := ownerOnlySA(true)
	if err != nil {
		return err
	}
	acl, _, err := sa.SecurityDescriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}
