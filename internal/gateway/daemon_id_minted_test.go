// SPDX-License-Identifier: Apache-2.0

package gateway

import (
	"context"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
)

// T1b names its answer subject with the server-minted id only, never TC's
// session-name fallback.
func TestDaemonIDMintedReportsTheFallback(t *testing.T) {
	id, minted := DaemonIDMinted(context.Background(), config.UpstreamConfig{}, t.TempDir(), "s", "0123456789abcdef0123456789abcdef")
	if minted || id != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("a fallback, even a hex-shaped one, is not minted: %q %v", id, minted)
	}
}
