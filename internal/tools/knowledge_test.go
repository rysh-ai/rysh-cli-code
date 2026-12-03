// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-shared/knowledge"

	"github.com/rysh-ai/rysh-cli-code/internal/fleet"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// The heymates knowledge tools for hosted avatars (rysh-shared knowledge):
// one pane's set holds every tool by name, read-only and without approvals;
// show_image's part leaves the pane on KnowledgePartSubject for `rysh family
// serve`, and the books/films default is the pane's own kind from the fleet
// registry. Which of them a pane may call is its profile's allow-list.

const knPane = "aaaaaaaa-1111-4111-8111-111111111111"

func knTool(t *testing.T, set []ToolExecutor, name string) ToolExecutor {
	t.Helper()
	for _, e := range set {
		if e.Spec().Name == name {
			return e
		}
	}
	t.Fatalf("no tool %s", name)
	return nil
}

func knCall(t *testing.T, e ToolExecutor, params any) *ToolOutput {
	t.Helper()
	raw, _ := json.Marshal(params)
	out, err := e.Execute(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestKnowledgeTools_AllByNameReadOnly(t *testing.T) {
	nc := newTestNATS(t)
	set := NewKnowledgeTools(nc, knPane)
	var names []string
	for _, e := range set {
		names = append(names, e.Spec().Name)
		if e.RequiresApproval(nil) {
			t.Errorf("%s asks for approval", e.Spec().Name)
		}
	}
	want := knowledge.AllToolNames()
	sort.Strings(names)
	sort.Strings(want)
	if strings.Join(names, ",") != strings.Join(want, ",") || len(names) != 22 {
		t.Fatalf("tools %v, want %v", names, want)
	}
	for _, n := range FamilyToolNames {
		for _, k := range want {
			if k == n {
				t.Errorf("knowledge set overlaps the family tools: %s", n)
			}
		}
	}
	if KnowledgePartSubject(knPane) != msg.T("pane", knPane, "family", "part") {
		t.Errorf("part subject %s", KnowledgePartSubject(knPane))
	}
}

func TestKnowledgeTools_TitleDefaultIsThePanesKind(t *testing.T) {
	nc := newTestNATS(t)
	reg := fleet.New()
	if _, err := reg.Register(fleet.Fleet{Name: "family-0123456789ab", BoardID: "family-0123456789ab", State: fleet.StateUp}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertMember("family-0123456789ab", fleet.Member{PaneID: knPane, Label: "Reel", Unit: "films"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fleet.ServeQueries(nc, reg, nil); err != nil {
		t.Fatal(err)
	}
	_ = nc.Flush()
	set := NewKnowledgeTools(nc, knPane)
	if out := knCall(t, knTool(t, set, "trends"), map[string]any{}); out.Error != "" || !strings.Contains(out.Content, "Trends in films") {
		t.Errorf("films pane: %+v", out)
	}
	// a pane the registry does not know must name the kind
	set2 := NewKnowledgeTools(nc, "bbbbbbbb-2222-4222-8222-222222222222")
	if out := knCall(t, knTool(t, set2, "trends"), map[string]any{}); out.Error == "" {
		t.Errorf("unknown pane defaulted: %.80s", out.Content)
	}
	if out := knCall(t, knTool(t, set2, "trends"), map[string]any{"kind": "books"}); out.Error != "" || !strings.Contains(out.Content, "Trends in books") {
		t.Errorf("explicit kind: %+v", out)
	}
}
