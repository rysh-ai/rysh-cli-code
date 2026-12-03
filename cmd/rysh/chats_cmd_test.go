// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
)

func TestChatsSearchArgsBuildTheSearchLine(t *testing.T) {
	cases := []struct {
		args    []string
		session string
		line    string
		json    bool
	}{
		{[]string{"search", "deploy", "notes"}, "", "search deploy notes", false},
		{[]string{"search", "--all-sessions", "--json", "deploy"}, "", "search --all-sessions --json deploy", true},
		{[]string{"search", "--session", "s2", "--pane", "p1", "--regex", "dep.oy"}, "s2", "search --session s2 --pane p1 --regex dep.oy", false},
	}
	for _, c := range cases {
		o, err := parseChatsSearchArgs(c.args)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if o.Session != c.session || o.Line != c.line || o.JSON != c.json {
			t.Fatalf("%v: got %+v, want session=%q line=%q json=%v", c.args, o, c.session, c.line, c.json)
		}
	}
	for _, bad := range [][]string{nil, {"search"}, {"search", "--json"}, {"list"}, {"search", "--session", "a", "--all-sessions", "x"}} {
		if _, err := parseChatsSearchArgs(bad); err == nil {
			t.Fatalf("%v: want a usage error", bad)
		}
	}
}

// The CLI's --json output is the daemon's Result, re-checked and printed on
// one line; a planted secret never reaches it.
func TestChatsSearchJSONOutputIsRedacted(t *testing.T) {
	aws := "AK" + "IA" + "IOSFODNN7" + "EXAMPLE"
	known := "Hv3Rq8Lw5Tz2Nc6Y"
	env := chatsearch.Env{
		CurrentSession: "s",
		Panes: func(context.Context, string) ([]chatsearch.Text, error) {
			return []chatsearch.Text{{PaneID: "p", Body: "deploy checkpoint " + aws + "\ndeploy checkpoint " + known + "\n"}}, nil
		},
		KnownSecrets: func(string) []string { return []string{known} },
	}
	res, err := chatsearch.Search(context.Background(), env, chatsearch.Query{Text: "checkpoint"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.MarshalIndent(res, "", "  ")
	var out strings.Builder
	if err := printChatsSearchOutput(&out, string(raw), true); err != nil {
		t.Fatal(err)
	}
	printed := strings.TrimSpace(out.String())
	if strings.Contains(printed, "\n") {
		t.Fatalf("--json is not one line: %q", printed)
	}
	var back chatsearch.Result
	if err := json.Unmarshal([]byte(printed), &back); err != nil || len(back.Hits) == 0 {
		t.Fatalf("--json output: err=%v hits=%d", err, len(back.Hits))
	}
	for _, sec := range []string{aws, known} {
		for i := 0; i+4 <= len(sec); i++ {
			if strings.Contains(strings.ToLower(printed), strings.ToLower(sec[i:i+4])) {
				t.Fatalf("--json output carries a piece of a planted secret")
			}
		}
	}
	if err := printChatsSearchOutput(&out, "not json", true); err == nil {
		t.Fatalf("a non-JSON daemon answer under --json: want an error")
	}
}
