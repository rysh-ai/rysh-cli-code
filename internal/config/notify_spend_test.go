// SPDX-License-Identifier: Apache-2.0

package config

import (
	"reflect"
	"strings"
	"testing"
)

// SPEND-ALERT: notify.spend names the alert levels; 75/90/100 when unset, an
// empty list is off, and a bad entry is a Problem that drops only itself.
func TestNotifySpendLevels(t *testing.T) {
	for _, c := range []struct {
		name, body string
		want       []int
		problem    string
	}{
		{"unset", "ui:\n  shell: bash\n", []int{75, 90, 100}, ""},
		{"set", "notify:\n  spend: [90, 50]\n", []int{50, 90}, ""},
		{"off", "notify:\n  spend: []\n", []int{}, ""},
		{"bad entries", "notify:\n  spend: [0, 80, 101, x, 80]\n", []int{80}, "notify.spend"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := loadNotify(t, c.body)
			if !reflect.DeepEqual(cfg.NotifySpend, c.want) {
				t.Fatalf("NotifySpend = %#v, want %#v", cfg.NotifySpend, c.want)
			}
			joined := strings.Join(cfg.NotifyNeedsYou.Problems, "\n")
			if c.problem == "" && joined != "" {
				t.Fatalf("problems: %s", joined)
			}
			if c.problem != "" && !strings.Contains(joined, c.problem) {
				t.Fatalf("problems %q lack %q", joined, c.problem)
			}
		})
	}
}
