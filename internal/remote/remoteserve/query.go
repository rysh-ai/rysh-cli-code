// SPDX-License-Identifier: Apache-2.0

package remoteserve

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
)

// Timeline bounds, the same as the daemon's web door.
const (
	timelineDefaultLimit = 500
	timelineMaxLimit     = 2000
	queryRequestTimeout  = 10 * time.Second
)

// queryPaneID is the shape of a pane id the query will name in a command:
// never a flag, a space or a separator.
var queryPaneID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Query implements remote.Querier: the one query is the pane's timeline (row
// TL), read by this session's own daemon as `##pane timeline --json`. It runs
// quietly (nothing echoed into the pane or its history) and is read-only.
func (b *Backend) Query(kind, pane string, params json.RawMessage) (json.RawMessage, error) {
	if kind != remote.CapTimeline {
		return nil, fmt.Errorf("unknown query %q", kind)
	}
	if !queryPaneID.MatchString(pane) {
		return nil, errors.New("bad pane id")
	}
	var p struct {
		Since int64 `json:"since"`
		Limit int   `json:"limit"`
	}
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, errors.New("bad timeline params")
		}
	}
	if p.Since < 0 || p.Limit < 0 {
		return nil, errors.New("since and limit are non-negative")
	}
	if p.Limit == 0 {
		p.Limit = timelineDefaultLimit
	}
	if p.Limit > timelineMaxLimit {
		p.Limit = timelineMaxLimit
	}
	cmd := fmt.Sprintf("pane timeline --pane %s --json --since %d --limit %d", pane, p.Since, p.Limit)
	reply, err := b.c.RequestFromSubject(msg.T("ws", "inbox"), &msg.MsgCLIRyshCommand{PaneID: pane, Command: cmd, Quiet: true}, queryRequestTimeout)
	if err != nil {
		return nil, fmt.Errorf("timeline: %w", err)
	}
	resp, ok := reply.(*msg.MsgCLIResponse)
	if !ok {
		return nil, errors.New("timeline: unexpected reply from the session")
	}
	if !resp.OK {
		return nil, fmt.Errorf("timeline: %s", strings.TrimSpace(resp.Error))
	}
	out := json.RawMessage(strings.TrimSpace(resp.Output))
	if !json.Valid(out) || len(out) == 0 || out[0] != '{' {
		return nil, errors.New("timeline: the session did not answer with a timeline")
	}
	return out, nil
}
