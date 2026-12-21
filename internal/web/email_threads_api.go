// SPDX-License-Identifier: Apache-2.0

package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/rysh-ai/rysh-cli-code/internal/channels"
)

// email_threads_api.go — EM-CONV b (rysh-0.2.30 row; API agreed with channels
// de070e15 2026-12-10): the web thread view of channels' em-conv stores.
//
//	GET /api/control/email/threads[?customer=<addr>]   (read, always)
//	GET /api/control/email/threads/:id                 (read, always)
//
// Threads are one store per workspace, <workspace>/.rysh/email/threads/
// threads.json (headers only); drafts are per humanoid, <workspace>/.rysh/
// email/drafts/<humanoid>/drafts.json. A draft belongs to a thread when its
// in_reply_to is one of the thread's Message-IDs. Approvals are never on disk,
// so every draft shows pending; the yes goes to the live humanoid (the send
// and discard routes). Local and read-only: nothing is created, no link is
// followed, no file over emailStoreMaxBytes is read, and attachments show by
// name only.

// emailStoreMaxBytes caps one store file read.
const emailStoreMaxBytes = channels.EmailStoreMaxBytes

// emailActTimeout bounds the wait for a humanoid's answer to a send or
// discard; the answer comes after the SMTP send (channels de070e15).
var emailActTimeout = 30 * time.Second

var (
	emailThreadIDRe    = regexp.MustCompile(`^t-[0-9a-f]{12}$`)
	emailHumanoidDirRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
)

// emailStoredDraft is the part of a drafts.json entry the view shows.
type emailStoredDraft struct {
	ID          string                `json:"id"`
	To          string                `json:"to"`
	Subject     string                `json:"subject"`
	Body        string                `json:"body"`
	InReplyTo   string                `json:"in_reply_to"`
	CreatedAt   time.Time             `json:"created_at"`
	Attachments []channels.Attachment `json:"attachments"`
}

type emailDraftView struct {
	Humanoid    string    `json:"humanoid"`
	ID          string    `json:"id"`
	To          string    `json:"to"`
	Subject     string    `json:"subject"`
	Body        string    `json:"body"`
	InReplyTo   string    `json:"in_reply_to"`
	CreatedAt   time.Time `json:"created_at"`
	Attachments []string  `json:"attachments"`
	Approved    bool      `json:"approved"`
	// Digest is channels.DraftDigest of the stored draft; a send must carry
	// it back (security-lead 16220 M-1).
	Digest string `json:"digest"`
}

type emailThreadSummary struct {
	ID            string    `json:"id"`
	Customer      string    `json:"customer"`
	Subject       string    `json:"subject"`
	LastDate      time.Time `json:"last_date"`
	Messages      int       `json:"messages"`
	DraftsPending int       `json:"drafts_pending"`
}

func emailFail(c *gin.Context, code int, e string) {
	c.JSON(code, gin.H{"ok": false, "error": e})
}

// emailDir is <workspace>/.rysh/email, or "" when no workspace is known.
func (s *Server) emailDir() string {
	ws, _ := s.workspaceInfo()
	if ws == "" {
		return ""
	}
	return filepath.Join(ws, ".rysh", "email")
}

// readEmailJSON reads path into v. A missing file (or folder) is not an
// error and leaves v alone; a link anywhere below root, or a file over the
// cap, is.
func readEmailJSON(root, path string, v any) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return errors.New("email store path outside the store")
	}
	p := root
	for _, part := range append([]string{""}, strings.Split(rel, string(filepath.Separator))...) {
		if part != "" {
			p = filepath.Join(p, part)
		}
		fi, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("email store is a link")
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, emailStoreMaxBytes+1))
	if err != nil {
		return err
	}
	if len(data) > emailStoreMaxBytes {
		return errors.New("email store too large")
	}
	return json.Unmarshal(data, v)
}

func readEmailThreads(dir string) ([]channels.EmailThread, error) {
	var list []channels.EmailThread
	err := readEmailJSON(dir, filepath.Join(dir, "threads", "threads.json"), &list)
	return list, err
}

// readEmailDrafts reads every humanoid's drafts. A humanoid folder that is a
// link, badly named or unreadable is skipped.
func readEmailDrafts(dir string) []emailDraftView {
	out := []emailDraftView{}
	root := filepath.Join(dir, "drafts")
	if fi, err := os.Lstat(root); err != nil || !fi.IsDir() {
		return out
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || !emailHumanoidDirRe.MatchString(e.Name()) {
			continue
		}
		var st struct {
			Drafts []emailStoredDraft `json:"drafts"`
		}
		if readEmailJSON(dir, filepath.Join(root, e.Name(), "drafts.json"), &st) != nil {
			continue
		}
		for _, d := range st.Drafts {
			v := emailDraftView{Humanoid: e.Name(), ID: d.ID, To: d.To, Subject: d.Subject, Body: d.Body,
				InReplyTo: strings.TrimSpace(d.InReplyTo), CreatedAt: d.CreatedAt, Attachments: []string{},
				Digest: channels.DraftDigest(d.To, d.Subject, d.Body, d.InReplyTo, d.Attachments)}
			for _, a := range d.Attachments {
				v.Attachments = append(v.Attachments, a.Filename)
			}
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// threadDrafts are the drafts replying to one of th's messages.
func threadDrafts(th channels.EmailThread, drafts []emailDraftView) []emailDraftView {
	ids := map[string]bool{}
	for _, m := range th.Messages {
		ids[strings.TrimSpace(m.MessageID)] = true
	}
	out := []emailDraftView{}
	for _, d := range drafts {
		if d.InReplyTo != "" && ids[d.InReplyTo] {
			out = append(out, d)
		}
	}
	return out
}

func emailLastDate(th channels.EmailThread) time.Time {
	var t time.Time
	for _, m := range th.Messages {
		if m.Date.After(t) {
			t = m.Date
		}
	}
	return t
}

func (s *Server) handleEmailThreads(c *gin.Context) {
	out := []emailThreadSummary{}
	dir := s.emailDir()
	if dir == "" {
		c.JSON(http.StatusOK, gin.H{"ok": true, "threads": out})
		return
	}
	list, err := readEmailThreads(dir)
	if err != nil {
		emailFail(c, http.StatusInternalServerError, "the e-mail threads could not be read")
		return
	}
	drafts := readEmailDrafts(dir)
	customer := strings.ToLower(strings.TrimSpace(c.Query("customer")))
	for _, th := range list {
		if customer != "" && strings.ToLower(th.Customer) != customer {
			continue
		}
		out = append(out, emailThreadSummary{ID: th.ID, Customer: th.Customer, Subject: th.Subject,
			LastDate: emailLastDate(th), Messages: len(th.Messages), DraftsPending: len(threadDrafts(th, drafts))})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].LastDate.After(out[j].LastDate) })
	c.JSON(http.StatusOK, gin.H{"ok": true, "threads": out})
}

func (s *Server) handleEmailThread(c *gin.Context) {
	id := c.Param("id")
	if !emailThreadIDRe.MatchString(id) {
		emailFail(c, http.StatusBadRequest, "bad thread id")
		return
	}
	dir := s.emailDir()
	if dir == "" {
		emailFail(c, http.StatusNotFound, "no such thread")
		return
	}
	list, err := readEmailThreads(dir)
	if err != nil {
		emailFail(c, http.StatusInternalServerError, "the e-mail threads could not be read")
		return
	}
	for _, th := range list {
		if th.ID != id {
			continue
		}
		msgs := append([]channels.EmailThreadMessage(nil), th.Messages...)
		sort.SliceStable(msgs, func(i, j int) bool { return msgs[i].Date.Before(msgs[j].Date) })
		th.Messages = msgs
		c.JSON(http.StatusOK, gin.H{"ok": true, "thread": th, "drafts": threadDrafts(th, readEmailDrafts(dir))})
		return
	}
	emailFail(c, http.StatusNotFound, "no such thread")
}
