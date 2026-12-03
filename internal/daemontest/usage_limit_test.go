// SPDX-License-Identifier: Apache-2.0

package daemontest_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/daemontest"
)

// 0.2.19 W3: ##limit over the real path — list, opt in to resume, refuse.
func TestLimitCommand(t *testing.T) {
	s := daemontest.Fresh(t)
	if out := s.MustSucceed(t, "##limit"); !strings.Contains(out, "no pane is at a usage limit") {
		t.Errorf("##limit on a fresh session:\n%s", out)
	}
	var list struct {
		Panes []struct {
			ID string `json:"id"`
		} `json:"panes"`
	}
	raw := s.MustSucceed(t, "##pane list --json")
	if err := json.Unmarshal([]byte(raw[strings.Index(raw, "{"):]), &list); err != nil || len(list.Panes) == 0 {
		t.Fatalf("pane list: %v\n%s", err, raw)
	}
	id := list.Panes[0].ID
	s.MustSucceed(t, "##limit resume on "+id)
	if out := s.MustSucceed(t, "##pane meta --pane "+id+" get usage_limit.resume"); !strings.Contains(out, "on") {
		t.Errorf("resume not recorded:\n%s", out)
	}
	s.MustSucceed(t, "##limit resume off "+id)
	// off deletes the key: rysh never resumes a pane without it.
	if out, _ := s.Exec(t, "##pane meta --pane "+id+" get usage_limit.resume"); !strings.Contains(out, "no meta key") {
		t.Errorf("resume still set:\n%s", out)
	}
	s.MustFail(t, "##limit resume maybe "+id)
	s.MustFail(t, "##limit resume on no-such-pane")
	s.MustFail(t, "##limit frobnicate")
}
