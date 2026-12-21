// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
)

// EM-CONV b (rysh-0.2.30 row; API agreed with channels de070e15 2026-12-10):
// the web thread view reads channels' em-conv stores, read-only.
//
//	GET /api/control/email/threads[?customer=<addr>]
//	GET /api/control/email/threads/:id
//
// Threads are one store per workspace (<RyshDir>/email/threads/threads.json,
// headers only); drafts are per humanoid (<RyshDir>/email/drafts/<name>/
// drafts.json), shown pending (approvals are never on disk). The view shows
// attachment names, never their bytes, and creates nothing on disk.

type emailThreadsBody struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error"`
	Threads []struct {
		ID            string `json:"id"`
		Customer      string `json:"customer"`
		Subject       string `json:"subject"`
		LastDate      string `json:"last_date"`
		Messages      int    `json:"messages"`
		DraftsPending int    `json:"drafts_pending"`
	} `json:"threads"`
}

type emailThreadBody struct {
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
	Thread struct {
		ID       string `json:"id"`
		Customer string `json:"customer"`
		Subject  string `json:"subject"`
		Messages []struct {
			MessageID string `json:"message_id"`
			InReplyTo string `json:"in_reply_to"`
			From      string `json:"from"`
			Subject   string `json:"subject"`
			Date      string `json:"date"`
		} `json:"messages"`
	} `json:"thread"`
	Drafts []struct {
		Humanoid    string   `json:"humanoid"`
		ID          string   `json:"id"`
		To          string   `json:"to"`
		Subject     string   `json:"subject"`
		Body        string   `json:"body"`
		InReplyTo   string   `json:"in_reply_to"`
		Attachments []string `json:"attachments"`
		Approved    bool     `json:"approved"`
	} `json:"drafts"`
}

// emailWorkspace files two threads for ann@example.com and one for
// bob@example.com, and one pending draft (humanoid "mail-bot") replying to
// ann's first thread, with an attachment.
func emailWorkspace(t *testing.T) (ws, annThread, bobThread string) {
	t.Helper()
	ws = t.TempDir()
	rysh := filepath.Join(ws, ".rysh")
	threads, err := channels.OpenEmailThreadStore(filepath.Join(rysh, "email", "threads"))
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	add := func(m channels.EmailThreadMessage) string {
		id, err := threads.Add(m)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	annThread = add(channels.EmailThreadMessage{MessageID: "<a1@x>", From: "Ann@Example.com", Subject: "Order 12", Date: day})
	add(channels.EmailThreadMessage{MessageID: "<a2@x>", InReplyTo: "<a1@x>", From: "ann@example.com", Subject: "Re: Order 12", Date: day.Add(time.Hour)})
	add(channels.EmailThreadMessage{MessageID: "<a3@x>", From: "ann@example.com", Subject: "Invoice", Date: day.Add(-24 * time.Hour)})
	bobThread = add(channels.EmailThreadMessage{MessageID: "<b1@x>", From: "bob@example.com", Subject: "Hello", Date: day.Add(2 * time.Hour)})

	drafts, err := channels.NewFileDraftStore(filepath.Join(rysh, "email", "drafts", "mail-bot"))
	if err != nil {
		t.Fatal(err)
	}
	id := drafts.Create("email", "ann@example.com", "Re: Order 12", "It ships Monday.", "<a2@x>")
	if err := drafts.AddAttachment(id, channels.Attachment{Filename: "label.pdf", ContentType: "application/pdf", Data: []byte("ATTACHMENT-BYTES-NOT-SHOWN")}); err != nil {
		t.Fatal(err)
	}
	return ws, annThread, bobThread
}

func getEmail(t *testing.T, ws, path string) *httptest.ResponseRecorder {
	t.Helper()
	s, _, r := newControlTestServer(t)
	s.SetWorkspaceInfo(ws, "")
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestEmailThreadsListsThreadsNewestFirst(t *testing.T) {
	ws, ann, bob := emailWorkspace(t)
	w := getEmail(t, ws, "/api/control/email/threads")
	var body emailThreadsBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || !body.OK {
		t.Fatalf("threads: %d %.300s", w.Code, w.Body.String())
	}
	if len(body.Threads) != 3 || body.Threads[0].ID != bob || body.Threads[1].ID != ann {
		t.Fatalf("threads = %+v, want 3, bob's (newest) then ann's order thread", body.Threads)
	}
	o := body.Threads[1]
	if o.Customer != "ann@example.com" || o.Subject != "Order 12" || o.Messages != 2 || o.DraftsPending != 1 || o.LastDate == "" {
		t.Errorf("ann's order thread = %+v, want customer ann@example.com, subject Order 12, 2 messages, 1 pending draft, a last_date", o)
	}
	if body.Threads[0].DraftsPending != 0 {
		t.Errorf("bob's thread has no draft: %+v", body.Threads[0])
	}

	w = getEmail(t, ws, "/api/control/email/threads?customer=ANN@example.com")
	body = emailThreadsBody{}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code != http.StatusOK || len(body.Threads) != 2 {
		t.Errorf("customer filter (case-insensitive): %d %+v, want ann's 2 threads", w.Code, body.Threads)
	}
	for _, th := range body.Threads {
		if th.Customer != "ann@example.com" {
			t.Errorf("customer filter let %+v through", th)
		}
	}
}

func TestEmailThreadShowsHeadersAndPendingDrafts(t *testing.T) {
	ws, ann, _ := emailWorkspace(t)
	w := getEmail(t, ws, "/api/control/email/threads/"+ann)
	var body emailThreadBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || !body.OK {
		t.Fatalf("thread: %d %.300s", w.Code, w.Body.String())
	}
	if body.Thread.ID != ann || len(body.Thread.Messages) != 2 || body.Thread.Messages[1].InReplyTo != "<a1@x>" {
		t.Errorf("thread = %+v, want ann's 2 messages with the reply's in_reply_to", body.Thread)
	}
	if len(body.Drafts) != 1 {
		t.Fatalf("drafts = %+v, want the one draft replying in this thread", body.Drafts)
	}
	d := body.Drafts[0]
	if d.Humanoid != "mail-bot" || d.ID != "draft-1" || d.Body != "It ships Monday." || d.Approved ||
		len(d.Attachments) != 1 || d.Attachments[0] != "label.pdf" {
		t.Errorf("draft = %+v, want mail-bot draft-1, its body, pending, attachment name only", d)
	}
	if strings.Contains(w.Body.String(), "ATTACHMENT-BYTES-NOT-SHOWN") || strings.Contains(w.Body.String(), "QVRUQUNI") {
		t.Errorf("the thread view carries attachment bytes: %.300s", w.Body.String())
	}
}

func TestEmailThreadUnknownOrBadID(t *testing.T) {
	ws, _, _ := emailWorkspace(t)
	if w := getEmail(t, ws, "/api/control/email/threads/t-000000000000"); w.Code != http.StatusNotFound {
		t.Errorf("unknown thread: %d, want 404", w.Code)
	}
	for _, bad := range []string{"..%2Fdrafts", "t-zz", "x"} {
		if w := getEmail(t, ws, "/api/control/email/threads/"+bad); w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound {
			t.Errorf("thread id %q: %d, want 400 or 404", bad, w.Code)
		}
	}
}

func TestEmailThreadsNoStoreIsEmptyAndCreatesNothing(t *testing.T) {
	ws := t.TempDir()
	w := getEmail(t, ws, "/api/control/email/threads")
	var body emailThreadsBody
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK || !body.OK || len(body.Threads) != 0 {
		t.Fatalf("no store: %d %.300s, want 200 ok with no threads", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(ws, ".rysh")); !os.IsNotExist(err) {
		t.Errorf("a read created %s (err %v)", filepath.Join(ws, ".rysh"), err)
	}
}

func TestEmailThreadsFollowsNoLink(t *testing.T) {
	ws, _, _ := emailWorkspace(t)
	other := t.TempDir()
	email := filepath.Join(ws, ".rysh", "email")
	if err := os.Rename(filepath.Join(email, "threads"), filepath.Join(other, "threads")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "threads"), filepath.Join(email, "threads")); err != nil {
		t.Fatal(err)
	}
	w := getEmail(t, ws, "/api/control/email/threads")
	var body emailThreadsBody
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if w.Code == http.StatusOK && len(body.Threads) != 0 {
		t.Errorf("a linked threads folder was read: %+v", body.Threads)
	}
}
