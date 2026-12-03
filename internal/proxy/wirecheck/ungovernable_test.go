// SPDX-License-Identifier: Apache-2.0

package wirecheck

import (
	"context"
	"strings"
	"testing"
	"time"
)

// SC-E1: `##proxy check cursor-agent` answers at once that the proxy cannot
// govern it, without looking for the binary or starting a probe.
func TestRun_UngovernableCLIIsRefusedUpFront(t *testing.T) {
	_, err := Run(context.Background(), "cursor-agent", time.Second, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "cannot govern") {
		t.Fatalf("err = %v", err)
	}
}
