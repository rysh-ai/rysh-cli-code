// SPDX-License-Identifier: Apache-2.0

//go:build unix

package main

// RED 17 (design 127, security-lead 15412 LOW-3): in the production wiring,
// SIGINT and SIGTERM close compareDeps.Interrupt, so an interrupted compare
// removes its worktrees (R4). A guard handler is registered first, so a missing
// wiring fails this test instead of killing the test binary.

import (
	"io"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

func TestCompareProductionWiring_SignalsCloseInterrupt(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			guard := make(chan os.Signal, 1)
			signal.Notify(guard, sig)
			defer signal.Stop(guard)

			deps, stop := newCompareDeps(config.Config{}, "", io.Discard)
			defer stop()
			if deps.Run == nil {
				t.Fatal("the production deps have no run seam")
			}
			if deps.Interrupt == nil {
				t.Fatal("the production deps have no interrupt channel")
			}
			if err := syscall.Kill(os.Getpid(), sig); err != nil {
				t.Fatal(err)
			}
			select {
			case <-deps.Interrupt:
			case <-time.After(5 * time.Second):
				t.Fatalf("%s did not close compareDeps.Interrupt", sig)
			}
		})
	}
}
