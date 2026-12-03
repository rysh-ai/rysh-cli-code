// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package privfile

import (
	"fmt"
	"os"
	"syscall"
)

func createPrivateTemp(dir, pattern string) (*os.File, error) {
	f, err := os.CreateTemp(dir, pattern) // 0600 from creation
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

func mkdirPrivate(path string) error {
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700) // the umask may have narrowed it; never widen past 0700
}

func checkOwnerOnly(path string, fi os.FileInfo) error {
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("privfile: %s is reachable by other users (mode %v)", path, fi.Mode().Perm())
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("privfile: %s is not owned by this user", path)
	}
	return nil
}

func tightenDir(path string) error { return os.Chmod(path, 0o700) }
