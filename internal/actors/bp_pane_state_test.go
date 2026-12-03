// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"reflect"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// BP pane state (session-persist's slice of "Run this pane in Boat"): after a
// move the local pane keeps its id, name, place and agent stamps, and carries
// boat.sandbox / boat.pane. The agent now runs in the sandbox, so a restart
// must not start it again locally (that would fork the session), and the
// sandbox's remote tab must come back.

const (
	bpSandbox = "0123abcd4567ef89"
	bpPane    = "11111111-2222-3333-4444-555555555555"
)

func bpAgentPane(id string, extra map[string]string) ansaPane {
	m := map[string]string{metaAgentNative: nativeAgentClaude, metaAgentKind: nativeAgentClaude,
		metaClaudeSessionID: "22222222-3333-4444-5555-666666666666", metaAgentCwd: "/w"}
	for k, v := range extra {
		m[k] = v
	}
	return ansaPane{ID: id, Meta: m}
}

func TestBPMovedPaneIsNotResumedLocally(t *testing.T) {
	if !resumableAgentPane(bpAgentPane("p-local", nil)) {
		t.Fatal("an ordinary agent pane is no longer resumable")
	}
	if resumableAgentPane(bpAgentPane("p-moved", map[string]string{boatMetaSandbox: bpSandbox, boatMetaPane: bpPane})) {
		t.Error("a pane whose agent runs in Boat would be resumed locally on restart: two agents on one session")
	}
}

func TestBPLinkKeysAreReservedAndRestorableWhenWellFormed(t *testing.T) {
	for k, v := range map[string]string{boatMetaSandbox: bpSandbox, boatMetaPane: bpPane} {
		if metaKeyReserved(k) == "" {
			t.Errorf("%s is not reserved: an agent could fake or cut the link", k)
		}
		if got := sinkMeta(t, &PaneActor{id: "bp-" + k}, &msg.MsgPaneSetMeta{Key: k, Value: v}); got[k] != "" {
			t.Errorf("the pane applied %s from the bus without a grant", k)
		}
		if ok, why := restorableMeta(k, v); !ok {
			t.Errorf("a well-formed %s is not restored (%s): a restart would forget the pane lives in Boat", k, why)
		}
	}
	for k, bad := range map[string]string{boatMetaSandbox: "../etc", boatMetaPane: "x; touch y"} {
		if ok, _ := restorableMeta(k, bad); ok {
			t.Errorf("a malformed %s %q is restored", k, bad)
		}
	}
}

func TestBPLinkStampIsGranted(t *testing.T) {
	nc := startInProcessNATS(t)
	w := &WorkspaceActor{pub: msg.NewNATSPublisher(nc, msg.DefaultCodecRegistry())}
	w.stampBoatLink("bp-pane", bpSandbox, bpPane)
	time.Sleep(50 * time.Millisecond)
	for k, v := range map[string]string{boatMetaSandbox: bpSandbox, boatMetaPane: bpPane} {
		if !takeReservedPaneMetaGrant("bp-pane", k, v) {
			t.Errorf("%s was sent without a grant: the pane sink would refuse it", k)
		}
	}
}

func TestBPRemoteArgsAreOnePath(t *testing.T) {
	// One remote-tab path for the move, ##hosted attach and the restart
	// re-attach: the same alias, so a second attach is a duplicate, not a
	// second tab.
	want := []string{hosted.Alias(bpSandbox), "--ssh-config", "/cfg/ssh", "--session", hosted.SessionName, "--dir", hosted.WorkDir, "--bin", "/usr/local/bin/rysh_local"}
	if got := hostedRemoteArgs(bpSandbox, "/cfg/ssh"); !reflect.DeepEqual(got, want) {
		t.Errorf("hostedRemoteArgs = %v, want %v", got, want)
	}
}
