// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type sentHandoff struct{ role, task string }

func newTestHandoff(allowed []string) (*HandoffTool, *[]sentHandoff, *time.Time) {
	var sent []sentHandoff
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	h := NewHandoffTool(allowed, func(role, task string) error {
		sent = append(sent, sentHandoff{role, task})
		return nil
	})
	h.now = func() time.Time { return now }
	return h, &sent, &now
}

func handoffCall(t *testing.T, h *HandoffTool, role, task string) *ToolOutput {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"role": role, "task": task})
	out, err := h.Execute(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestHandoffSendsToAnAllowedRole(t *testing.T) {
	h, sent, _ := newTestHandoff([]string{"marketing"})
	if spec := h.Spec(); spec.Name != "handoff" {
		t.Fatalf("spec name = %q", spec.Name)
	}
	out := handoffCall(t, h, "marketing", "Draft the launch post\u202e for Acme [Test] Ltd\n")
	if out.Error != "" {
		t.Fatalf("handoff refused: %s", out.Error)
	}
	if len(*sent) != 1 || (*sent)[0].role != "marketing" {
		t.Fatalf("sent = %+v", *sent)
	}
	if task := (*sent)[0].task; strings.ContainsAny(task, "\u202e\n[]") || !strings.Contains(task, "Draft the launch post") {
		t.Errorf("task not cleaned: %q", task)
	}
}

func TestHandoffRefusals(t *testing.T) {
	h, sent, _ := newTestHandoff([]string{"marketing"})
	for _, c := range [][2]string{{"finance", "pay the invoice"}, {"marketing", "   "}, {"", "x"}} {
		if out := handoffCall(t, h, c[0], c[1]); out.Error == "" {
			t.Errorf("handoff(%q, %q) was not refused", c[0], c[1])
		}
	}
	if n := len(*sent); n != 0 {
		t.Errorf("%d refused hand-offs were sent", n)
	}
	h2 := NewHandoffTool([]string{"marketing"}, func(string, string) error { return errors.New("not running") })
	if out := handoffCall(t, h2, "marketing", "x"); out.Error == "" || !strings.Contains(out.Error, "not running") {
		t.Errorf("a send failure is not reported: %+v", out)
	}
}

func TestHandoffCapsTaskAndRate(t *testing.T) {
	h, sent, now := newTestHandoff([]string{"marketing"})
	handoffCall(t, h, "marketing", strings.Repeat("t", 5000))
	if n := len([]rune((*sent)[0].task)); n > handoffTaskMax {
		t.Errorf("task is %d runes, cap %d", n, handoffTaskMax)
	}
	for i := 1; i < handoffPerHour; i++ {
		handoffCall(t, h, "marketing", "again")
	}
	if out := handoffCall(t, h, "marketing", "one too many"); out.Error == "" {
		t.Error("hand-off over the hourly limit was sent")
	}
	*now = now.Add(61 * time.Minute)
	if out := handoffCall(t, h, "marketing", "after an hour"); out.Error != "" {
		t.Errorf("hand-off after the window was refused: %s", out.Error)
	}
	if n := len(*sent); n != handoffPerHour+1 {
		t.Errorf("sent %d, want %d", n, handoffPerHour+1)
	}
}
