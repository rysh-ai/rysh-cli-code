// SPDX-License-Identifier: Apache-2.0

package actors

import "github.com/rysh-ai/rysh-cli-code/internal/domain"

// snapshotTrust puts the workspace's trust state into the snapshot: the state
// at daemon start, cleared by ##ws trust. It does not re-hash the config files
// per snapshot; an edit while running is caught where those files are read
// again (WT-6) and shows here after the next start.
func (w *WorkspaceActor) snapshotTrust(snap *domain.WorkspaceSnapshot) {
	snap.WorkspaceUntrusted = w.cfg.WorkspaceUntrusted
	snap.WorkspaceTrustWhy = ""
	if w.cfg.WorkspaceUntrusted {
		snap.WorkspaceTrustWhy = w.cfg.WorkspaceTrustWhy
	}
}
