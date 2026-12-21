// SPDX-License-Identifier: Apache-2.0

package channels

// EM-CONV a (sprint 0.2.30 merged, old 0.2.28): e-mail conversations that
// survive a restart. Drafts persist in a file-backed DraftStore; approvals do
// not (a restart needs a fresh owner yes). Threads persist by customer
// address, grouped by Message-ID / In-Reply-To / References. Only headers are
// stored, never a body: the mail itself stays on the IMAP server.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	draftsFile  = "drafts.json"
	threadsFile = "threads.json"
)

// EmailStoreMaxBytes caps one e-mail store file; the web view reads no file
// over it.
const EmailStoreMaxBytes = 8 << 20

// emailThreadsMaxBytes is the cap threads.json is kept under; a test lowers it.
var emailThreadsMaxBytes = EmailStoreMaxBytes

// storedDraft is what a draft keeps on disk: everything but ApprovedAt.
type storedDraft struct {
	ID          string       `json:"id"`
	Channel     string       `json:"channel"`
	To          string       `json:"to"`
	Subject     string       `json:"subject"`
	Body        string       `json:"body"`
	InReplyTo   string       `json:"in_reply_to,omitempty"`
	Attachments []Attachment `json:"attachments,omitempty"`
	CreatedAt   time.Time    `json:"created_at"`
}

type storedDrafts struct {
	Seq    int           `json:"seq"`
	Drafts []storedDraft `json:"drafts"`
}

// NewFileDraftStore opens the draft store kept in dir (made 0700, file 0600).
func NewFileDraftStore(dir string) (*DraftStore, error) {
	if err := ownerDir(dir); err != nil {
		return nil, err
	}
	ds := NewDraftStore()
	ds.file = filepath.Join(dir, draftsFile)
	var st storedDrafts
	if err := readJSON(ds.file, &st); err != nil {
		return nil, err
	}
	ds.seq = st.Seq
	for _, sd := range st.Drafts {
		ds.drafts[sd.ID] = &Draft{ID: sd.ID, Channel: sd.Channel, To: sd.To, Subject: sd.Subject, Body: sd.Body,
			InReplyTo: sd.InReplyTo, Attachments: sd.Attachments, CreatedAt: sd.CreatedAt}
	}
	return ds, nil
}

// saveLocked writes the drafts (ds.mu held). A failed write is logged; the
// drafts stay in memory, as before EM-CONV.
func (ds *DraftStore) saveLocked() {
	if ds.file == "" {
		return
	}
	st := storedDrafts{Seq: ds.seq, Drafts: make([]storedDraft, 0, len(ds.drafts))}
	for _, d := range ds.drafts {
		st.Drafts = append(st.Drafts, storedDraft{ID: d.ID, Channel: d.Channel, To: d.To, Subject: d.Subject,
			Body: d.Body, InReplyTo: d.InReplyTo, Attachments: d.Attachments, CreatedAt: d.CreatedAt})
	}
	sort.Slice(st.Drafts, func(i, j int) bool { return st.Drafts[i].ID < st.Drafts[j].ID })
	if err := writeJSON(ds.file, st); err != nil {
		slog.Warn("drafts: not saved", "err", err)
	}
}

// EmailThreadMessage is the header part of one message in a thread.
type EmailThreadMessage struct {
	MessageID  string    `json:"message_id"`
	InReplyTo  string    `json:"in_reply_to,omitempty"`
	References []string  `json:"references,omitempty"`
	From       string    `json:"from"` // the customer address the thread is filed under
	Subject    string    `json:"subject,omitempty"`
	Date       time.Time `json:"date"`
	// Filed is the store's filing order (1, 2, ...): the cap drops by it, never
	// by the sender-set Date (LOW5-B).
	Filed int64 `json:"filed,omitempty"`
}

// EmailThread is one conversation with a customer address.
type EmailThread struct {
	ID       string               `json:"id"`
	Customer string               `json:"customer"`
	Subject  string               `json:"subject"`
	Messages []EmailThreadMessage `json:"messages"`
}

// EmailThreadStore files messages into threads, kept in dir.
type EmailThreadStore struct {
	mu      sync.Mutex
	file    string
	threads map[string]*EmailThread
	byMsg   map[string]string // Message-ID -> thread id
	filed   int64             // the last Filed number handed out
}

// OpenEmailThreadStore opens (or makes) the store in dir.
func OpenEmailThreadStore(dir string) (*EmailThreadStore, error) {
	if err := ownerDir(dir); err != nil {
		return nil, err
	}
	s := &EmailThreadStore{file: filepath.Join(dir, threadsFile), threads: map[string]*EmailThread{}, byMsg: map[string]string{}}
	var list []*EmailThread
	if err := readJSON(s.file, &list); err != nil {
		return nil, err
	}
	for _, th := range list {
		s.threads[th.ID] = th
		for _, m := range th.Messages {
			s.byMsg[m.MessageID] = th.ID
			if m.Filed > s.filed {
				s.filed = m.Filed
			}
		}
	}
	return s, nil
}

// Add files m and returns the id of its thread: the thread of its
// In-Reply-To, else of its nearest known Reference, else a new one. A
// Message-ID already filed is not filed twice.
func (s *EmailThreadStore) Add(m EmailThreadMessage) (string, error) {
	m.MessageID = strings.TrimSpace(m.MessageID)
	if m.MessageID == "" {
		return "", errors.New("email thread: message has no Message-ID")
	}
	m.From = strings.ToLower(strings.TrimSpace(m.From))
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byMsg[m.MessageID]; ok {
		return id, nil
	}
	id := s.byMsg[strings.TrimSpace(m.InReplyTo)]
	for i := len(m.References) - 1; id == "" && i >= 0; i-- {
		id = s.byMsg[strings.TrimSpace(m.References[i])]
	}
	// The store changes on a copy, kept only once it fits and is written
	// (LOW5-A): a refused or failed save leaves memory and disk as they were.
	next := make(map[string]*EmailThread, len(s.threads)+1)
	for k, th := range s.threads {
		c := copyThread(th)
		next[k] = &c
	}
	th := next[id]
	if th == nil {
		sum := sha256.Sum256([]byte(m.MessageID))
		id = "t-" + hex.EncodeToString(sum[:6])
		th = &EmailThread{ID: id, Customer: m.From, Subject: m.Subject}
		next[id] = th
	}
	m.Filed = s.filed + 1
	th.Messages = append(th.Messages, m)
	b, dropped, err := fitThreads(next, id)
	if err != nil {
		return "", err
	}
	if err := writeFile(s.file, b); err != nil {
		return id, err
	}
	if dropped > 0 {
		slog.Info("email threads: oldest headers dropped to stay under the cap", "dropped", dropped, "cap", emailThreadsMaxBytes)
	}
	s.threads = next
	s.filed = m.Filed
	s.byMsg = make(map[string]string, len(s.byMsg)+1)
	for tid, t := range next {
		for _, x := range t.Messages {
			s.byMsg[x.MessageID] = tid
		}
	}
	return id, nil
}

var errEmailThreadsTooLarge = errors.New("email thread: thread larger than the store cap")

// fitThreads marshals threads, first dropping what was filed earliest until
// the JSON fits under emailThreadsMaxBytes (LOW-5): whole threads by their
// last filing, never keep, the thread just added to; then keep's own earliest
// messages. Only headers go: the mail stays on the IMAP server. It changes
// threads in place, so it is given a copy.
func fitThreads(threads map[string]*EmailThread, keep string) ([]byte, int, error) {
	dropped := 0
	for {
		list := make([]*EmailThread, 0, len(threads))
		for _, th := range threads {
			list = append(list, th)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
		b, err := json.Marshal(list)
		if err != nil {
			return nil, dropped, err
		}
		if len(b) <= emailThreadsMaxBytes {
			return b, dropped, nil
		}
		if !dropEarliest(threads, keep) {
			return nil, dropped, errEmailThreadsTooLarge
		}
		dropped++
	}
}

// dropEarliest drops the thread other than keep whose last message was filed
// earliest or, with keep the only one left, keep's earliest message. It
// reports false when nothing is left to drop.
func dropEarliest(threads map[string]*EmailThread, keep string) bool {
	var old *EmailThread
	for _, th := range threads {
		if th.ID == keep {
			continue
		}
		if old == nil || lastFiled(th) < lastFiled(old) || (lastFiled(th) == lastFiled(old) && th.ID < old.ID) {
			old = th
		}
	}
	if old != nil {
		delete(threads, old.ID)
		return true
	}
	th := threads[keep]
	if th == nil || len(th.Messages) < 2 {
		return false
	}
	th.Messages = th.Messages[1:]
	return true
}

func lastFiled(th *EmailThread) int64 {
	var n int64
	for _, m := range th.Messages {
		if m.Filed > n {
			n = m.Filed
		}
	}
	return n
}

// Threads lists a customer's threads, newest message first.
func (s *EmailThreadStore) Threads(customer string) []EmailThread {
	customer = strings.ToLower(strings.TrimSpace(customer))
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []EmailThread
	for _, th := range s.threads {
		if customer == "" || th.Customer == customer {
			out = append(out, copyThread(th))
		}
	}
	sort.Slice(out, func(i, j int) bool { return lastDate(out[i]).After(lastDate(out[j])) })
	return out
}

// Thread returns one thread by id.
func (s *EmailThreadStore) Thread(id string) (EmailThread, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	th, ok := s.threads[id]
	if !ok {
		return EmailThread{}, false
	}
	return copyThread(th), true
}

func copyThread(th *EmailThread) EmailThread {
	c := *th
	c.Messages = append([]EmailThreadMessage(nil), th.Messages...)
	return c
}

func lastDate(th EmailThread) time.Time {
	var t time.Time
	for _, m := range th.Messages {
		if m.Date.After(t) {
			t = m.Date
		}
	}
	return t
}

// ownerDir makes dir 0700 (and puts an existing one back to 0700).
func ownerDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("email store: %w", err)
	}
	return os.Chmod(dir, 0o700)
}

// readJSON fills v from path; a missing file leaves v as it is.
func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("email store: %w", err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("email store %s: %w", filepath.Base(path), err)
	}
	return nil
}

// writeJSON writes v to path as 0600 through a temp file and a rename.
// writeTemp writes the new store bytes into the temp file; a test swaps it
// to make the write fail.
var writeTemp = func(f *os.File, b []byte) (int, error) { return f.Write(b) }

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFile(path, b)
}

// writeFile writes b to path as 0600 through a temp file and a rename.
func writeFile(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if err = f.Chmod(0o600); err == nil {
		if _, err = writeTemp(f, b); err == nil {
			err = f.Close()
		}
	}
	if err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
