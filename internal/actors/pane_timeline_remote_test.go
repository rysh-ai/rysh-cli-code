// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
)

type fakeQuerier struct {
	asked []string
	res   string
	err   error
}

func (f *fakeQuerier) Query(_ context.Context, kind, pane string, params json.RawMessage) (json.RawMessage, error) {
	f.asked = append(f.asked, kind+" "+pane+" "+string(params))
	return json.RawMessage(f.res), f.err
}

// A Boat (remote host) pane's timeline is read by the sandbox's own daemon over
// the remote link; what comes back is bounded again here.
func TestRemotePaneTimelineGoesToItsHost(t *testing.T) {
	long := strings.Repeat("x", 5000)
	q := &fakeQuerier{res: `{"source":"claude","session":"0f0f0f0f-2222-4333-8444-555555555555","next_since":42,"events":[` +
		`{"id":"e1","at":40,"kind":"prompt","source":"claude","agent":"main","summary":"` + long + `\u001b[31m"},` +
		`{"id":"e2","at":42,"kind":"tool_call","source":"claude","agent":"main","tool":"Bash","summary":"ls"}]}`}
	registerRemoteQuerier("sbx-1.boat", q)
	defer unregisterRemoteQuerier("sbx-1.boat", q)
	other := &fakeQuerier{res: `{}`}
	registerRemoteQuerier("sbx-1", other) // a shorter alias that is a prefix of the other
	defer unregisterRemoteQuerier("sbx-1", other)

	snap := domain.PaneSnapshot{ID: mirrorPaneID(remoteHostShareID("sbx-1.boat", "tab-a"), "remote-p1")}
	res, code, message := remotePaneTimeline(context.Background(), snap, 40, 10)
	if code != "" {
		t.Fatalf("code %s: %s", code, message)
	}
	if len(q.asked) != 1 || q.asked[0] != `timeline remote-p1 {"since":40,"limit":10}` || len(other.asked) != 0 {
		t.Fatalf("asked %v / %v", q.asked, other.asked)
	}
	if res.Via != "sbx-1.boat" || res.Source != "claude" || res.Next != 42 || len(res.Events) != 2 {
		t.Fatalf("result = %+v", res)
	}
	if s := res.Events[0].Summary; len([]rune(s)) > 301 || strings.Contains(s, "\x1b") {
		t.Errorf("a remote summary was not bounded again here: %d runes", len([]rune(s)))
	}
}

func TestRemotePaneTimelineWhenTheHostCannotAnswer(t *testing.T) {
	snap := domain.PaneSnapshot{ID: mirrorPaneID(remoteHostShareID("sbx-gone", "tab-a"), "p")}
	if _, code, _ := remotePaneTimeline(context.Background(), snap, 0, 0); code != "remote_unavailable" {
		t.Errorf("no connected host: code %q", code)
	}

	old := &fakeQuerier{err: remote.ErrUnsupported}
	registerRemoteQuerier("sbx-old", old)
	defer unregisterRemoteQuerier("sbx-old", old)
	res, code, _ := remotePaneTimeline(context.Background(), domain.PaneSnapshot{ID: mirrorPaneID(remoteHostShareID("sbx-old", "t"), "p")}, 0, 0)
	if code != "" || res.Source != "rysh" || !strings.Contains(res.Note, "upgrade") || res.Events == nil {
		t.Errorf("an older remote: %q %+v", code, res)
	}

	bad := &fakeQuerier{err: errors.New("remote timeline query: no transcript")}
	registerRemoteQuerier("sbx-bad", bad)
	defer unregisterRemoteQuerier("sbx-bad", bad)
	if _, code, msg := remotePaneTimeline(context.Background(), domain.PaneSnapshot{ID: mirrorPaneID(remoteHostShareID("sbx-bad", "t"), "p")}, 0, 0); code != "remote_error" || !strings.Contains(msg, "no transcript") {
		t.Errorf("a remote error: %q %q", code, msg)
	}

	// Another user's shared tab is not a remote host: no query is made.
	res, code, _ = remotePaneTimeline(context.Background(), domain.PaneSnapshot{ID: mirrorPaneID("share-123", "p")}, 0, 0)
	if code != "" || res.Source != "rysh" || !strings.Contains(res.Note, "shared pane") {
		t.Errorf("a shared pane: %q %+v", code, res)
	}

	// A host unregistered by another connection's client stays registered.
	a, b := &fakeQuerier{}, &fakeQuerier{}
	registerRemoteQuerier("sbx-re", a)
	registerRemoteQuerier("sbx-re", b)
	unregisterRemoteQuerier("sbx-re", a)
	if _, q := remoteQuerierFor(remoteHostShareID("sbx-re", "t")); q != remoteQuerier(b) {
		t.Error("an old connection's unregister removed the new one")
	}
	unregisterRemoteQuerier("sbx-re", b)
}
