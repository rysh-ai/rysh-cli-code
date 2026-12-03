// SPDX-License-Identifier: Apache-2.0

package actors

// Design 120 S3b: the session's egress source for pane browsers. Each pane
// browser gets its own proxy (browserpane.LaunchPaneBrowser); these are its
// rules.

import (
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/browserpane"
	"github.com/rysh-ai/rysh-cli-code/internal/browserpane/egress"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/paneports"
	"github.com/rysh-ai/rysh-cli-code/internal/policy"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
)

// browserEgressFor builds the egress source.
//
//   - mode and allowlist: the merged browser policy as it is on disk at each
//     connection (a broken file is egress off, policy.BrowserRules);
//   - a pane whose sandbox profile has no network gets egress off for its
//     browser's life, and a profile that does not resolve counts as no network;
//   - loopback only to ports the pane's own processes listen on (S2 scan),
//     never the session's listeners or the DevTools port (LaunchBehindEgress).
//
// paneInfo gives the pane's meta and shell pid; ok=false means the pane is
// unknown, which is egress off.
func browserEgressFor(ryshDir, orgFile string, central *atomic.Pointer[string], audit *egress.Audit,
	reg *browserpane.Registry, paneInfo func(paneID string) (meta map[string]string, shellPID int, ok bool),
	scan func(roots map[string]int) ([]paneports.Listener, error)) browserpane.EgressSource {
	return func(paneID string) (egress.Config, error) {
		meta, shellPID, known := paneInfo(paneID)
		networkOff := !known || paneSandboxNetworkOff(ryshDir, meta)
		rules := func() egress.Rules {
			if networkOff {
				return egress.Rules{Mode: egress.Off}
			}
			org := strings.TrimSpace(orgFile)
			if org == "" && central != nil {
				if p := central.Load(); p != nil {
					if _, err := os.Stat(*p); err == nil {
						org = *p
					}
				}
			}
			br := policy.Merge(policy.LoadOrg(org), policy.Load(ryshDir)).BrowserRules()
			return egress.Rules{Mode: egress.Mode(br.Egress), Allow: br.Allow, LoopbackPorts: func() []int {
				if shellPID <= 0 || scan == nil {
					return nil
				}
				ls, err := scan(map[string]int{paneID: shellPID})
				if err != nil {
					return nil
				}
				var out []int
				for _, l := range ls {
					if l.Pane == paneID {
						out = append(out, l.Port)
					}
				}
				return out
			}}
		}
		return egress.Config{Rules: rules, Audit: audit, Pane: paneID,
			Controller: func() string { return reg.Controller(paneID) }}, nil
	}
}

// paneSandboxNetworkOff: the pane runs under a sandbox profile (design 066)
// without network, or under one that does not resolve.
func paneSandboxNetworkOff(ryshDir string, meta map[string]string) bool {
	name := strings.TrimSpace(meta[metaAgentSandbox])
	if name == "" {
		return false
	}
	dir := ryshDir
	if d := strings.TrimSpace(meta[metaAgentSandboxDir]); d != "" {
		dir = d
	}
	p, err := sandbox.Resolve(dir, name)
	return err != nil || !p.Network
}

// paneInfoFromSnapshot reads a pane's meta and shell pid from the workspace
// snapshot (off the actor goroutine).
func paneInfoFromSnapshot(pub *msg.NATSPublisher) func(string) (map[string]string, int, bool) {
	return func(paneID string) (map[string]string, int, bool) {
		if pub == nil {
			return nil, 0, false
		}
		reply, err := pub.Request(msg.T("ws", "snapshot"), &msg.MsgGetWorkspaceSnapshot{}, 2*time.Second)
		if err != nil {
			return nil, 0, false
		}
		snap, ok := reply.(*msg.MsgWorkspaceSnapshotReply)
		if !ok {
			return nil, 0, false
		}
		for p := range domain.PanesInWorkspace(&snap.Snapshot) {
			if p.ID == paneID {
				return p.Meta, p.ShellPID, true
			}
		}
		return nil, 0, false
	}
}

// setBrowserEgress makes this workspace the source of its pane browsers'
// egress rules.
func (w *WorkspaceActor) setBrowserEgress() {
	browserpane.SetEgressSource(browserEgressFor(w.cfg.RyshDir, w.cfg.Policy.OrgFile, &w.centralPolicySeen,
		egress.NewAudit(w.cfg.RyshDir), browserpane.Default, paneInfoFromSnapshot(w.pub), paneports.DefaultTools().Scan))
}
