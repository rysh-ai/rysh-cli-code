// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ---------------------------------------------------------------------------
// The reports dir (daily report, weekly digest and their markers) is written
// by the daemon on a timer, outside any sandbox, and a pane can write there.
// So a write never goes through a link a pane planted: the dir must be a real
// directory (made owner-only when missing), and each file is a fresh O_EXCL
// temp file renamed over the name, which replaces a link instead of following
// it (security-lead-rysh-code row 15854 MED-1, N-1). A read never follows a
// link and never waits on a FIFO (LOW-1).
// ---------------------------------------------------------------------------

// reportMarkerCap bounds a marker read: a longer file is no marker.
const reportMarkerCap = 64

// openReportsDir opens dir for the daemon's writes: a real directory, not a
// link, still the same directory once opened.
func openReportsDir(dir string) (*os.Root, error) {
	fi, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return nil, err
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		fi, err = os.Lstat(dir)
	}
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("reports: %s is not a directory (a link is refused)", dir)
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	if st, err := r.Stat("."); err != nil || !os.SameFile(fi, st) {
		r.Close()
		return nil, fmt.Errorf("reports: %s changed while it was opened", dir)
	}
	return r, nil
}

// writeReportFile replaces dir/name with data, owner-only, never through a
// link (see above).
func writeReportFile(dir, name string, data []byte) error {
	r, err := openReportsDir(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	tmp := "." + name + ".tmp-" + rand.Text()
	f, err := r.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|artifactNoFollow, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = r.Rename(tmp, name)
	}
	if werr != nil {
		_ = r.Remove(tmp)
	}
	return werr
}

// openRegularNoFollow opens path for reading only if it is a regular file
// reached without a link; a FIFO neither blocks the open nor is read.
func openRegularNoFollow(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|reportReadFlags, 0)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("reports: %s is not a regular file", filepath.Base(path))
	}
	return f, nil
}

// readReportMarker is a marker's trimmed text, or "" (missing, not a regular
// file, or over reportMarkerCap bytes).
func readReportMarker(path string) string {
	f, err := openRegularNoFollow(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, reportMarkerCap+1))
	if err != nil || len(b) > reportMarkerCap {
		return ""
	}
	return strings.TrimSpace(string(b))
}
