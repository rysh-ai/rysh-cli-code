// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// The pane line, "[N] <title> id=<uuid>"; the header line carries the tab id.
var pm2PaneID = regexp.MustCompile(`\[\d+\]\s+\S+\s+id=([0-9a-f-]{36})`)

// TestPM2ReservedMetaOverTheBusIsRefused is security-lead ledger 335 PM-2's
// wiring test: a client holding only the session bus (what any bus credential
// holder has) publishes MsgPaneSetMeta for every reserved key straight to a
// live pane's inbox. None may land; a free key sent after them must, which
// also proves the messages were delivered and handled in order.
func TestPM2ReservedMetaOverTheBusIsRefused(t *testing.T) {
	s := daemontest.Fresh(t)

	m := pm2PaneID.FindStringSubmatch(s.MustSucceed(t, "##pane list"))
	if m == nil {
		t.Fatal("no pane id in ##pane list")
	}
	pane := m[1]

	store, err := session.NewStore(config.LoadFrom(s.Config))
	if err != nil {
		t.Fatal(err)
	}
	c, err := cli.Connect(store, s.Name)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	reserved := []string{
		"agent.sandbox", "agent.sandbox_rysh_dir", "agent.tools", "agent.prompt_file",
		// PM-3d: the keys the daemon trusts to resume an agent.
		"claude.session_id", "codex.session_id", "usage_limit.resume", "usage_limit.resume_text",
		// BP: the link to the pane's Boat run.
		"boat.sandbox", "boat.pane",
		// G3b (PM-1b): the approve status only ##review approve writes.
		"review.pr_url", "review.approve.state", "review.approve.detail",
	}
	inbox := msg.T("pane", pane, "inbox")
	send := func(k, v string) {
		t.Helper()
		if err := c.SendToSubject(inbox, &msg.MsgPaneSetMeta{Key: k, Value: v}); err != nil {
			t.Fatalf("send %s: %v", k, err)
		}
	}
	// waitFor polls ##pane list --meta until done(list) or the deadline.
	waitFor := func(done func(string) bool) string {
		t.Helper()
		var list string
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if list = s.MustSucceed(t, "##pane list --meta"); done(list) {
				break
			}
		}
		return list
	}
	anyReserved := func(list string) string {
		for _, k := range reserved {
			if strings.Contains(list, "meta:"+k+"=") {
				return k
			}
		}
		return ""
	}

	// Delivery first: a free key over the same connection lands.
	send("pm2.before", "landed")
	if list := waitFor(func(l string) bool { return strings.Contains(l, "meta:pm2.before=landed") }); !strings.Contains(list, "meta:pm2.before=landed") {
		t.Fatalf("a free key sent over the bus never landed, so the test proves nothing:\n%s", list)
	}

	for _, k := range reserved {
		send(k, "from-the-bus")
	}
	send("pm2.after", "landed")
	list := waitFor(func(l string) bool { return strings.Contains(l, "meta:pm2.after=landed") || anyReserved(l) != "" })
	if k := anyReserved(list); k != "" {
		t.Fatalf("reserved key %s was set over the bus:\n%s", k, list)
	}
	if !strings.Contains(list, "meta:pm2.after=landed") {
		t.Fatalf("the free key sent after the reserved ones never landed:\n%s", list)
	}
}
