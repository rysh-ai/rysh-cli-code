// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// token-compare finding 1: ryshfan moves off its anonymous bus connection to
// `rysh screen --json` and `rysh keys`, which use the session's credential.

func TestScreenJSONCarriesInteractive(t *testing.T) {
	var got struct {
		PaneID      string   `json:"pane_id"`
		Interactive *bool    `json:"interactive"`
		Rows        []string `json:"rows"`
	}
	if err := json.Unmarshal([]byte(screenJSON("p1", []string{"\x1b[2mx\x1b[0m"}, true)), &got); err != nil {
		t.Fatal(err)
	}
	if got.PaneID != "p1" || got.Interactive == nil || !*got.Interactive || len(got.Rows) != 1 || got.Rows[0] != "\x1b[2mx\x1b[0m" {
		t.Fatalf("screen json = %+v; want pane_id, interactive true and the raw row", got)
	}
	if s := screenJSON("p1", nil, false); !strings.Contains(s, `"rows":[]`) || !strings.Contains(s, `"interactive":false`) {
		t.Fatalf("empty screen json = %s; want rows [] and interactive false", s)
	}
}

func TestParseKeysArgs(t *testing.T) {
	sess, pane, data, err := parseKeysArgs([]string{"keys", "--session", "s1", "--pane-id", "p1", "--b64", "DQ=="})
	if err != nil || sess != "s1" || pane != "p1" || string(data) != "\r" {
		t.Fatalf("got sess=%q pane=%q data=%q err=%v", sess, pane, data, err)
	}
	for _, bad := range [][]string{
		{"keys", "--b64", "DQ=="},                         // no pane
		{"keys", "--pane-id", "p1"},                       // no data
		{"keys", "--pane-id", "p1", "--b64", "%%%"},       // not base64
		{"keys", "--pane-id", "p1", "--b64", ""},          // empty
		{"keys", "--pane-id", "p1", "--b64", "DQ==", "x"}, // stray arg
	} {
		if _, _, _, err := parseKeysArgs(bad); err == nil {
			t.Errorf("parseKeysArgs(%q) = nil error, want refusal", bad)
		}
	}
}
