// SPDX-License-Identifier: Apache-2.0

package upstream

import (
	"bytes"
	"sync"
)

// logBuf captures the default logger in a test. A worker left over from an
// earlier test can still log through it, so every use takes the lock.
type logBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
