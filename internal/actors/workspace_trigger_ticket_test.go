// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/trigger"
)

const syntheticLinearSecret = "synthetic-linear-signing-value"

// newTicketTriggerWorkspace adds a secret store holding one synthetic Linear
// signing secret in the workspace scope.
func newTicketTriggerWorkspace(t *testing.T) *WorkspaceActor {
	t.Helper()
	w := newTriggerWorkspace(t)
	scope, _ := w.secretWorkspaceScope()
	w.secrets = newSecretStore(nil, map[string]map[string]string{scope: {"LINEAR_WEBHOOK_SECRET": syntheticLinearSecret}})
	return w
}

func TestTriggerAddLinearImportsSecretByNameAndNeverPrintsIt(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	out := triggerCmd(w, `trigger add lin-eng --source linear --label agent --team ENG --secret-from LINEAR_WEBHOOK_SECRET @fixer fix the ticket`)
	if !strings.Contains(out, `added "lin-eng"`) {
		t.Fatalf("add failed: %q", out)
	}
	got, ok := trigger.ReadSecret(w.triggerDir(), "lin-eng")
	if !ok || string(got) != syntheticLinearSecret {
		t.Fatal("the trigger secret is not the named secret's value")
	}
	spec, ok := trigger.ReadSpec(w.triggerDir(), "lin-eng")
	if !ok || spec.Source != trigger.SourceLinear || spec.Label != "agent" || spec.Team != "ENG" {
		t.Fatalf("spec = %+v, %v", spec, ok)
	}
	show := triggerCmd(w, `trigger show lin-eng`)
	list := triggerCmd(w, `trigger list`)
	for name, text := range map[string]string{"add": out, "show": show, "list": list} {
		if strings.Contains(text, syntheticLinearSecret) {
			t.Errorf("%s output contains the secret value", name)
		}
	}
	if !strings.Contains(show, "linear") || !strings.Contains(show, "LINEAR_WEBHOOK_SECRET") || !strings.Contains(list, "linear") {
		t.Errorf("show/list do not name the source and secret name:\n%s\n%s", show, list)
	}
}

func TestTriggerAddTicketRefusals(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	for _, cmd := range []string{
		`trigger add a1 --source linear --label agent @fixer go`,                          // Linear makes its own secret
		`trigger add a2 --source linear --label agent --secret-from MISSING @fixer go`,    // unknown name
		`trigger add a3 --source linear --label agent --secret-from 'bad name' @fixer go`, // invalid name
		`trigger add a4 --source github-issues @fixer go`,                                 // no label
		`trigger add a5 --source jira --label agent @fixer go`,                            // unknown source
		`trigger add a6 --source github-issues --label agent --on closed @fixer go`,       // bad action
		`trigger add a7 --secret-from LINEAR_WEBHOOK_SECRET @fixer go`,                    // no source
		`trigger add a8 --source github-issues --label agent --mode shell rm -rf build`,   // shell still refused
	} {
		out := triggerCmd(w, cmd)
		if !strings.Contains(out, "[trigger]") || strings.Contains(out, "added") {
			t.Errorf("%q was not refused: %q", cmd, out)
		}
		if strings.Contains(out, syntheticLinearSecret) {
			t.Errorf("%q printed the secret", cmd)
		}
	}
	if n := len(w.triggers.state.Triggers); n != 0 {
		t.Fatalf("refused adds left %d trigger(s)", n)
	}
	entries, _ := os.ReadDir(w.triggerDir())
	for _, e := range entries {
		if e.Name() != ".gitignore" {
			t.Errorf("a refused add left %s", e.Name())
		}
	}
}

func TestTriggerAddGitHubIssuesGeneratesSecretAndSpec(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	out := triggerCmd(w, `trigger add gh-issues --source github-issues --label agent --on opened,labeled --repo acme/web @fixer fix it`)
	if !strings.Contains(out, `added "gh-issues"`) {
		t.Fatalf("add failed: %q", out)
	}
	if _, ok := trigger.ReadSecret(w.triggerDir(), "gh-issues"); !ok {
		t.Fatal("no generated secret")
	}
	spec, ok := trigger.ReadSpec(w.triggerDir(), "gh-issues")
	if !ok || spec.Repo != "acme/web" || strings.Join(spec.Actions(), ",") != "opened,labeled" {
		t.Fatalf("spec = %+v", spec)
	}
	if !strings.Contains(out, "Issues") {
		t.Errorf("add does not say which GitHub events to send: %q", out)
	}
}

func TestTriggerRmAndRotateTicketTrigger(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	addTrigger(t, w, `trigger add lin --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET @fixer go`)
	if out := triggerCmd(w, `trigger rotate lin`); strings.Contains(out, "rotated") {
		t.Fatalf("rotate made a fresh secret Linear would not know: %q", out)
	}
	if got, _ := trigger.ReadSecret(w.triggerDir(), "lin"); string(got) != syntheticLinearSecret {
		t.Fatal("a refused rotate changed the secret")
	}
	scope, _ := w.secretWorkspaceScope()
	w.secrets = newSecretStore(nil, map[string]map[string]string{scope: {
		"LINEAR_WEBHOOK_SECRET": syntheticLinearSecret, "LINEAR_WEBHOOK_SECRET_2": "synthetic-linear-second"}})
	if out := triggerCmd(w, `trigger rotate lin --secret-from LINEAR_WEBHOOK_SECRET_2`); !strings.Contains(out, "rotated") || strings.Contains(out, "synthetic-linear-second") {
		t.Fatalf("rotate --secret-from: %q", out)
	}
	if got, _ := trigger.ReadSecret(w.triggerDir(), "lin"); string(got) != "synthetic-linear-second" {
		t.Fatal("rotate --secret-from did not import the new value")
	}
	triggerCmd(w, `trigger rm lin`)
	if _, err := os.Stat(trigger.SpecPath(w.triggerDir(), "lin")); !os.IsNotExist(err) {
		t.Fatalf("rm left the spec file (err %v)", err)
	}
}

func TestTriggerFireAppendsTheTicketLine(t *testing.T) {
	w, sub := newTriggerWorkspaceSub(t)
	addTrigger(t, w, `trigger add gh-issues --source github-issues --label agent fix the issue`)
	tk := &trigger.Ticket{Source: trigger.SourceGitHubIssues, Where: "acme/web", Ref: "#12",
		URL: "https://github.com/acme/web/issues/12", Title: "Login 500s", Labels: []string{"agent"}}

	res := w.handleTriggerFire(nil, trigger.FireRequest{Name: "gh-issues", DeliveryID: "d-9", BodyBytes: 900, Ticket: tk})
	if res.Status != cron.StatusOK {
		t.Fatalf("status = %q (%s)", res.Status, res.Note)
	}
	m, err := sub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(m.Data, []byte("fix the issue")) || !bytes.Contains(m.Data, []byte("acme/web#12")) ||
		!bytes.Contains(m.Data, []byte("untrusted")) {
		t.Fatalf("delivered input lacks the ticket line: %s", m.Data)
	}
	tr := w.findTrigger("gh-issues")
	if tr.RunCount != 1 || !strings.Contains(tr.Runs[0].Note, "github acme/web#12") {
		t.Fatalf("run record = %+v", tr.Runs)
	}
	if tr.Input != "fix the issue" {
		t.Fatalf("the fire changed the stored input: %q", tr.Input)
	}
}

func TestTriggerLinearListenEndToEnd(t *testing.T) {
	w := newTicketTriggerWorkspace(t)
	var mu sync.Mutex
	var fired []trigger.FireRequest
	w.triggerDispatch = func(req trigger.FireRequest) trigger.FireResult {
		mu.Lock()
		defer mu.Unlock()
		fired = append(fired, req)
		return trigger.FireResult{Status: cron.StatusOK, Note: "dispatched"}
	}
	addTrigger(t, w, `trigger add lin --source linear --label agent --secret-from LINEAR_WEBHOOK_SECRET @fixer go`)
	if out := triggerCmd(w, `trigger listen 127.0.0.1:0`); !strings.Contains(out, "listening on") {
		t.Fatalf("listen failed: %q", out)
	}
	url := "http://" + w.triggers.server.Addr() + "/t/lin"
	body, _ := json.Marshal(map[string]any{
		"action": "create", "type": "Issue", "webhookTimestamp": time.Now().UnixMilli(),
		"data": map[string]any{"identifier": "ENG-7", "title": "Do it", "url": "https://linear.app/acme/issue/ENG-7/do-it",
			"team": map[string]string{"key": "ENG"}, "labels": []map[string]string{{"id": "l1", "name": "agent"}}, "labelIds": []string{"l1"}},
	})
	mac := hmac.New(sha256.New, []byte(syntheticLinearSecret))
	mac.Write(body)
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	req.Header.Set(trigger.LinearSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	req.Header.Set(trigger.LinearDeliveryHeader, "lin-d-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("code = %d, want 202", resp.StatusCode)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fired) != 1 || fired[0].Ticket == nil || fired[0].Ticket.Ref != "ENG-7" || fired[0].DeliveryID != "lin-d-1" {
		t.Fatalf("fired = %+v", fired)
	}
}
