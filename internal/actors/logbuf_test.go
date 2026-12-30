// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"log/slog"
	"strings"
	"sync"
	"testing"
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

func (b *logBuf) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}

// The race of the v0.2.38 whole run r5: a worker logs while a test empties
// and reads the buffer. Run with -race.
func TestLogBufTakesLinesDuringAReset(t *testing.T) {
	var logs logBuf
	l := slog.New(slog.NewTextHandler(&logs, nil))
	stop, done := make(chan struct{}), make(chan struct{})
	started := make(chan struct{})
	go func() {
		defer close(done)
		l.Warn("left-over worker")
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
				l.Warn("left-over worker")
			}
		}
	}()
	<-started
	for i := 0; i < 200; i++ {
		logs.Reset()
		_ = logs.String()
	}
	close(stop)
	<-done
	logs.Reset()
	l.Warn("own line")
	if got := logs.String(); !strings.Contains(got, "own line") || strings.Contains(got, "left-over") {
		t.Fatalf("after the reset the buffer holds %q, want only the own line", got)
	}
}
