// SPDX-License-Identifier: Apache-2.0

package approvals

import (
	"errors"
	"time"
)

// lockWait bounds how long Record and Forget wait for another process to
// release the approvals lock: a holder that never lets go makes them fail
// with ErrLocked, never hang. Tests shorten it.
var lockWait = 10 * time.Second

// ErrLocked is returned when another process holds the approvals lock for
// longer than lockWait.
var ErrLocked = errors.New("the approvals file is locked by another process; try again")

// lockFile takes the cross-process lock on path+".lock" (beside the approvals
// file — never the file itself, which each save replaces by rename) and
// returns its release. A lock file that is a link is refused, never
// followed; the wait for another holder is bounded by lockWait.
func lockFile(path string) (func(), error) {
	f, err := openLock(path + ".lock")
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	delay := 5 * time.Millisecond
	for {
		ok, err := tryLock(f)
		if err != nil {
			f.Close()
			return nil, err
		}
		if ok {
			return func() {
				unlock(f)
				f.Close()
			}, nil
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, ErrLocked
		}
		time.Sleep(delay)
		if delay < 100*time.Millisecond {
			delay *= 2
		}
	}
}
