// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/teamapprove"
)

// T1b daemon half, wired: local pane.<id>.approval.request -> POST; the
// daemon's own literal upstream answer subject -> the local gate's response
// subject; a local answer -> close. Two in-process NATS servers stand in for
// the local session bus and the upstream server.

type t1bFakeAPI struct {
	mu     sync.Mutex
	posts  []teamapprove.Request
	closes []string
}

func (f *t1bFakeAPI) Post(_ context.Context, r teamapprove.Request) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts = append(f.posts, r)
	return nil
}

// PostSelf records a self record like a team one (SC-C5b A1).
func (f *t1bFakeAPI) PostSelf(ctx context.Context, r teamapprove.Request) error {
	return f.Post(ctx, r)
}

// PostShare records a share record like a team one (SHARED-PANES TG-8).
func (f *t1bFakeAPI) PostShare(ctx context.Context, r teamapprove.Request) error {
	return f.Post(ctx, r)
}

func (f *t1bFakeAPI) Close(_ context.Context, id, reason string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closes = append(f.closes, id+":"+reason)
	return nil
}

func (f *t1bFakeAPI) snapshot() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.posts), append([]string(nil), f.closes...)
}

const t1bDaemon = "0123456789abcdef0123456789abcdef"

func t1bWait(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTeamApprovalsRunnerEndToEnd(t *testing.T) {
	local := newABLATestNATS(t)
	up := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(local, msg.DefaultCodecRegistry())
	api := &t1bFakeAPI{}
	b := &teamapprove.Bridge{
		API:      api,
		DaemonID: t1bDaemon,
		Policy: func(string) teamapprove.Policy {
			return teamapprove.Policy{Trusted: true, Team: true, Share: teamapprove.ShareControl}
		},
		Redact: func(s string) string { return s },
	}
	r, err := startTeamApprovalsRunner(local, pub, up, "ws1", b)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Stop()

	// The local gate's view: every response published for pane p1.
	var mu sync.Mutex
	var got []msg.MsgApprovalResponse
	sub, err := local.Subscribe(msg.T("pane", "p1", "approval", "response"), func(m *nats.Msg) {
		var env msg.NATSEnvelope
		if json.Unmarshal(m.Data, &env) != nil || env.TypeTag != msg.TagApprovalResponse {
			return
		}
		var resp msg.MsgApprovalResponse
		if json.Unmarshal(env.Payload, &resp) == nil {
			mu.Lock()
			got = append(got, resp)
			mu.Unlock()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	_ = local.Flush()

	send := func(id string) {
		if err := pub.Send(msg.T("pane", "p1", "approval", "request"), &msg.MsgApprovalRequest{RequestID: id, Type: msg.ApprovalTypeDestructive, Description: "rm -rf build"}); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(subject, id, decision string) {
		b, _ := json.Marshal(teamapprove.Answer{RequestID: id, Decision: decision, ApproverID: "user-9"})
		if err := up.Publish(subject, b); err != nil {
			t.Fatal(err)
		}
		_ = up.Flush()
	}

	send("r1")
	t1bWait(t, "the POST for r1", func() bool { n, _ := api.snapshot(); return n == 1 })

	// Another daemon's subject reaches nothing here.
	answer("ws.ws1.approvals.answer.ffffffffffffffffffffffffffffffff", "r1", "deny")
	answer("ws.ws1.approvals.answer."+t1bDaemon, "r1", "approve")
	t1bWait(t, "the remote approve at the local gate", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	if len(got) != 1 || got[0].RequestID != "r1" || got[0].Decision != msg.DecisionYes {
		t.Fatalf("local gate got %+v", got)
	}
	mu.Unlock()
	if _, closes := api.snapshot(); len(closes) != 0 {
		t.Fatalf("the echo of a remote answer POSTed close: %v", closes)
	}

	// A local answer first: close is POSTed.
	send("r2")
	t1bWait(t, "the POST for r2", func() bool { n, _ := api.snapshot(); return n == 2 })
	if err := pub.Send(msg.T("pane", "p1", "approval", "response"), &msg.MsgApprovalResponse{RequestID: "r2", Decision: msg.DecisionNo}); err != nil {
		t.Fatal(err)
	}
	t1bWait(t, "close for r2", func() bool { _, c := api.snapshot(); return fmt.Sprint(c) == "[r2:answered]" })

	// Stop: nothing more is read.
	r.Stop()
	send("r3")
	time.Sleep(200 * time.Millisecond)
	if n, _ := api.snapshot(); n != 2 {
		t.Fatalf("a stopped runner still POSTs: %d", n)
	}
}

// Contract test 6: a daemon without a single literal answer subject does not
// start (no wildcard, no fallback id).
func TestTeamApprovalsRunnerRefusesAWildcardSubject(t *testing.T) {
	local := newABLATestNATS(t)
	up := newABLATestNATS(t)
	pub := msg.NewNATSPublisher(local, msg.DefaultCodecRegistry())
	for _, c := range [][2]string{{"ws1", "my-session"}, {"*", t1bDaemon}, {"ws1", ">"}} {
		b := &teamapprove.Bridge{API: &t1bFakeAPI{}, DaemonID: c[1]}
		if r, err := startTeamApprovalsRunner(local, pub, up, c[0], b); err == nil {
			r.Stop()
			t.Errorf("started with workspace %q daemon %q", c[0], c[1])
		}
	}
}

// T1-2: only a pane shared on its own, in control mode, counts as a control
// share; a view share, a tab share and an unshared pane do not.
func TestPaneShareIndex(t *testing.T) {
	ix := newPaneShareIndex()
	ix.record("pane", "p1", "control")
	ix.record("pane", "p2", "view")
	ix.record("tab", "t1", "control")
	for id, want := range map[string]teamapprove.Share{"p1": teamapprove.ShareControl, "p2": teamapprove.ShareView, "t1": teamapprove.ShareNone, "p9": teamapprove.ShareNone} {
		if got := ix.share(id); got != want {
			t.Errorf("share(%s) = %v, want %v", id, got, want)
		}
	}
	ix.forget("p1")
	if ix.share("p1") != teamapprove.ShareNone {
		t.Error("an unshared pane still counts as shared")
	}
	var nilIx *paneShareIndex
	if nilIx.share("p1") != teamapprove.ShareNone {
		t.Error("no index is no share")
	}
}

// SHARED-PANES TG-8: the share id of a pane's own control share, for the share
// route; none for a view share, a tab share or an unshared pane.
func TestPaneShareIndexShareID(t *testing.T) {
	ix := newPaneShareIndex()
	ix.record("pane", "p1", "control")
	ix.setShareID("pane", "p1", "share-1")
	ix.record("pane", "p2", "view")
	ix.setShareID("pane", "p2", "share-2")
	ix.record("tab", "t1", "control")
	ix.setShareID("tab", "t1", "share-3")
	for id, want := range map[string]string{"p1": "share-1", "p2": "", "t1": "", "p9": ""} {
		if got := ix.shareID(id); got != want {
			t.Errorf("shareID(%s) = %q, want %q", id, got, want)
		}
	}
	ix.forget("p1")
	if ix.shareID("p1") != "" {
		t.Error("an unshared pane still has a share id")
	}
	var nilIx *paneShareIndex
	if nilIx.shareID("p1") != "" {
		t.Error("no index is no share id")
	}
}
