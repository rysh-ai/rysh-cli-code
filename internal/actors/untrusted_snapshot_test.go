// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// desktop's S1 gap (contract worker branch out/desktop-untrusted-notice-contract.md):
// every client learns on connect that the workspace is untrusted, from the
// snapshot itself; trusted means both fields are absent.
func TestSnapshotCarriesWorkspaceTrust(t *testing.T) {
	w := &WorkspaceActor{cfg: config.Config{WorkspaceUntrusted: true, WorkspaceTrustWhy: "not approved on this machine; review it and run: ##workspace trust"}}
	var snap domain.WorkspaceSnapshot
	w.snapshotTrust(&snap)
	b, _ := json.Marshal(snap)
	if !strings.Contains(string(b), `"workspace_untrusted":true`) || !strings.Contains(string(b), `"workspace_trust_why":"not approved on this machine`) {
		t.Fatalf("untrusted snapshot: %s", b)
	}
	w.cfg.WorkspaceUntrusted, w.cfg.WorkspaceTrustWhy = false, ""
	var trusted domain.WorkspaceSnapshot
	w.snapshotTrust(&trusted)
	b, _ = json.Marshal(trusted)
	if strings.Contains(string(b), "workspace_untrusted") || strings.Contains(string(b), "workspace_trust_why") {
		t.Fatalf("a trusted snapshot must omit both fields: %s", b)
	}
}
