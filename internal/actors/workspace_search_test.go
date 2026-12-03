// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// searchKV is a pane bucket for the search reader. Reading any key the reader
// must never touch (a pane's .private buffer) fails the test on the spot.
type searchKV struct {
	t    *testing.T
	data map[string][]byte
	read []string
}

func (k *searchKV) Keys(...nats.WatchOpt) ([]string, error) {
	var out []string
	for key := range k.data {
		out = append(out, key)
	}
	return out, nil
}

func (k *searchKV) Get(key string) (nats.KeyValueEntry, error) {
	k.read = append(k.read, key)
	if strings.HasSuffix(key, ".private") {
		k.t.Fatalf("the search read the private key %q", key)
	}
	v, ok := k.data[key]
	if !ok {
		return nil, nats.ErrKeyNotFound
	}
	return searchEntry{key: key, value: v}, nil
}

type searchEntry struct {
	key   string
	value []byte
}

func (e searchEntry) Bucket() string             { return "rysh-panes-test" }
func (e searchEntry) Key() string                { return e.key }
func (e searchEntry) Value() []byte              { return e.value }
func (e searchEntry) Revision() uint64           { return 1 }
func (e searchEntry) Created() time.Time         { return time.Unix(1700000000, 0) }
func (e searchEntry) Delta() uint64              { return 0 }
func (e searchEntry) Operation() nats.KeyValueOp { return nats.KeyValuePut }

func TestSearchPaneReaderSkipsPrivateKeys(t *testing.T) {
	snap, _ := json.Marshal(domain.PaneSnapshot{ID: "p1", Output: "visible output", Meta: map[string]string{metaClaudeSessionID: "old"}})
	meta, _ := json.Marshal(paneMetaKV{Meta: map[string]string{metaClaudeSessionID: "11111111-2222-3333-4444-555555555555"}})
	kv := &searchKV{t: t, data: map[string][]byte{
		"p1":         snap,
		"p1.private": []byte("PRIVATE BUFFER needle"),
		"p1.meta":    meta,
		"agents":     []byte(`{"x":1}`),
	}}
	recs, err := readSearchPanes(kv)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].ID != "p1" || recs[0].Output != "visible output" {
		t.Fatalf("records = %+v", recs)
	}
	if got := recs[0].Meta[metaClaudeSessionID]; got != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("the .meta sidecar is not applied: %q", got)
	}
	for _, k := range kv.read {
		if strings.Contains(k, "private") {
			t.Fatalf("read %q", k)
		}
	}
}

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeTranscriptTextKeepsUserAndAssistantTextOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeLines(t, path,
		`{"type":"user","message":{"role":"user","content":"user asks about needle"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"THINKING needle"},{"type":"text","text":"assistant answers needle"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"TOOLINPUT needle"}}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"TOOLOUTPUT needle"}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"META needle"}}`,
		`{"type":"summary","summary":"SUMMARY needle"}`,
		`not json`,
	)
	body, err := claudeTranscriptText(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "user asks about needle") || !strings.Contains(body, "assistant answers needle") {
		t.Fatalf("missing user/assistant text: %q", body)
	}
	for _, bad := range []string{"THINKING", "TOOLINPUT", "TOOLOUTPUT", "META", "SUMMARY"} {
		if strings.Contains(body, bad) {
			t.Fatalf("transcript text carries %s: %q", bad, body)
		}
	}
}

func TestCodexRolloutTextKeepsUserAndAssistantTextOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, path,
		`{"type":"session_meta","payload":{"id":"x","cwd":"/tmp","instructions":"BASE needle"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"user asks needle"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"assistant says needle"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"DEVELOPER needle"}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"CALLARGS needle"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","output":"CALLOUTPUT needle"}}`,
	)
	body, err := codexRolloutText(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "user asks needle") || !strings.Contains(body, "assistant says needle") {
		t.Fatalf("missing user/assistant text: %q", body)
	}
	for _, bad := range []string{"BASE", "DEVELOPER", "CALLARGS", "CALLOUTPUT"} {
		if strings.Contains(body, bad) {
			t.Fatalf("rollout text carries %s: %q", bad, body)
		}
	}
}

// Fake planted values (see internal/chatsearch/search_test.go), assembled from
// pieces so the source carries no detector-shaped string.
const (
	srchFakeAWS   = "AK" + "IA" + "IOSFODNN7" + "EXAMPLE"
	srchFakeGH    = "gh" + "p_" + "Zq7Xw2Mz9Kp4Vl8Nr3Ty6Bh1Cj5Df0Gs9Ae2"
	srchFakeKnown = "Hv3Rq8Lw5Tz2Nc6Y"
	srchFakePEM   = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQC7"
)

func srchPlanted() string {
	return "deploy checkpoint alpha " + srchFakeAWS + "\n" +
		"deploy checkpoint alpha " + srchFakeGH + "\n" +
		"deploy checkpoint alpha " + srchFakeKnown + "\n" +
		"-----BEGIN " + "PRIVATE KEY-----\n" + srchFakePEM + "\n-----END " + "PRIVATE KEY-----\n" +
		"deploy checkpoint alpha done\n"
}

// assertNoPlanted fails when out carries any piece longer than 3 chars of a
// planted secret.
func assertNoPlanted(t *testing.T, where, out string) {
	t.Helper()
	low := strings.ToLower(out)
	for _, sec := range []string{srchFakeAWS, srchFakeGH, srchFakeKnown, srchFakePEM} {
		for n := 4; n <= len(sec); n++ {
			for i := 0; i+n <= len(sec); i++ {
				if strings.Contains(low, strings.ToLower(sec[i:i+n])) {
					t.Fatalf("%s carries %q, a piece of a planted secret", where, sec[i:i+n])
				}
			}
		}
	}
}

// srchEnv is a two-session fake Env that records which scope it was asked for.
func srchEnv(asked *[]string) chatsearch.Env {
	texts := map[string][]chatsearch.Text{
		"cur":   {{PaneID: "p1", Body: srchPlanted()}, {PaneID: "p2", Body: "needle in p2"}},
		"other": {{PaneID: "q1", Body: "needle in other"}},
	}
	return chatsearch.Env{
		CurrentSession: "cur",
		Sessions:       func(context.Context) ([]string, error) { return []string{"cur", "other"}, nil },
		Panes: func(_ context.Context, s string) ([]chatsearch.Text, error) {
			*asked = append(*asked, s)
			return texts[s], nil
		},
		Transcripts: func(_ context.Context, s string) ([]chatsearch.Text, error) {
			if s == "cur" {
				return []chatsearch.Text{{PaneID: "p1", Body: srchPlanted()}}, nil
			}
			return nil, nil
		},
		History: func(_ context.Context, s string) (chatsearch.Text, error) {
			return chatsearch.Text{Body: srchPlanted()}, nil
		},
		KnownSecrets: func(string) []string { return []string{srchFakeKnown} },
	}
}

func srchRun(t *testing.T, args ...string) (string, []string, error) {
	t.Helper()
	var asked []string
	var out strings.Builder
	err := runSearchCommand(context.Background(), &out, srchEnv(&asked), args)
	return out.String(), asked, err
}

func TestSearchCommandIsRegistered(t *testing.T) {
	if _, ok := lookupRyshCommand("search"); !ok {
		t.Fatalf("##search is not registered")
	}
}

func TestSearchCommandPlainOutputIsRedacted(t *testing.T) {
	out, asked, err := srchRun(t, "checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ",") != "cur" {
		t.Fatalf("default scope asked for %v, want the current session only", asked)
	}
	if !strings.Contains(out, "checkpoint") || !strings.Contains(out, "pane") || !strings.Contains(out, "history") || !strings.Contains(out, "transcript") {
		t.Fatalf("plain output lacks hits from every source:\n%s", out)
	}
	assertNoPlanted(t, "##search output", out)
}

func TestSearchCommandFlags(t *testing.T) {
	out, asked, err := srchRun(t, "needle", "--all-sessions")
	if err != nil || !strings.Contains(out, "needle in other") || len(asked) != 2 {
		t.Fatalf("--all-sessions: err=%v asked=%v out=%q", err, asked, out)
	}
	out, _, err = srchRun(t, "--pane", "p2", "needle")
	if err != nil || !strings.Contains(out, "needle in p2") || strings.Contains(out, "other") {
		t.Fatalf("--pane: err=%v out=%q", err, out)
	}
	out, _, err = srchRun(t, "--regex", `needle in (p2|other)`)
	if err != nil || !strings.Contains(out, "needle in p2") {
		t.Fatalf("--regex: err=%v out=%q", err, out)
	}
	if _, _, err := srchRun(t, "--all-sessions"); err == nil {
		t.Fatalf("no query: want a usage error")
	}
}

func TestSearchCommandJSONIsRedacted(t *testing.T) {
	out, _, err := srchRun(t, "--json", "checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	var res chatsearch.Result
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("--json output is not a Result: %v\n%s", err, out)
	}
	if len(res.Hits) == 0 {
		t.Fatalf("--json: no hits")
	}
	assertNoPlanted(t, "##search --json", out)
}

func TestSearchCommandRefusesASecretQuery(t *testing.T) {
	for _, q := range []string{srchFakeAWS, srchFakeKnown} {
		out, _, err := srchRun(t, q)
		if !errors.Is(err, chatsearch.ErrSecretQuery) {
			t.Fatalf("query %q: err=%v", q, err)
		}
		assertNoPlanted(t, "refusal", out)
	}
}
