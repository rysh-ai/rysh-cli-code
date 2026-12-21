// SPDX-License-Identifier: Apache-2.0

package channels

// EM-CONV step 2: where the stores live in a workspace and how an inbound
// mail becomes a thread entry.

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/mail"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EmailThreadsDir is the workspace's one thread store directory.
func EmailThreadsDir(ryshDir string) string {
	return filepath.Join(ryshDir, "email", "threads")
}

// EmailDraftsDir is a humanoid's draft store directory; ok is false for a
// name that is not one plain path element.
func EmailDraftsDir(ryshDir, humanoid string) (string, bool) {
	if humanoid == "" || humanoid == "." || humanoid == ".." || strings.ContainsAny(humanoid, `/\`) {
		return "", false
	}
	return filepath.Join(ryshDir, "email", "drafts", humanoid), true
}

var (
	sharedThreadsMu sync.Mutex
	sharedThreads   = map[string]*EmailThreadStore{}
)

// SharedEmailThreads returns the one open thread store for dir in this
// process, so every reader and writer works on the same copy.
func SharedEmailThreads(dir string) (*EmailThreadStore, error) {
	key := filepath.Clean(dir)
	sharedThreadsMu.Lock()
	defer sharedThreadsMu.Unlock()
	if s, ok := sharedThreads[key]; ok {
		return s, nil
	}
	s, err := OpenEmailThreadStore(key)
	if err != nil {
		return nil, err
	}
	sharedThreads[key] = s
	return s, nil
}

// EmailThreadMessageFromInbound reads the thread headers of an inbound mail's
// metadata; ok is false when it has no Message-ID. A Date that does not parse
// is the time the mail was filed.
func EmailThreadMessageFromInbound(sender string, meta map[string]string) (EmailThreadMessage, bool) {
	id := strings.TrimSpace(meta["message_id"])
	if id == "" {
		return EmailThreadMessage{}, false
	}
	from := strings.TrimSpace(meta["from_email"])
	if from == "" {
		from = sender
	}
	date, err := mail.ParseDate(meta["date"])
	if err != nil {
		date = time.Now()
	}
	return EmailThreadMessage{
		MessageID:  id,
		InReplyTo:  strings.TrimSpace(meta["in_reply_to"]),
		References: parseReferences(meta["references"]),
		From:       strings.ToLower(strings.TrimSpace(from)),
		Subject:    meta["subject"],
		Date:       date.UTC(),
	}, true
}

// DraftDigest is the hex sha256 of what a draft would send: to, subject,
// body, in_reply_to, then each attachment's file name, content type and the
// hex sha256 of its bytes, in stored order, every field length-prefixed. The
// web thread view shows it with the draft and a send must carry it back, so
// an edit after the owner looked is refused (security-lead 16220 M-1).
func DraftDigest(to, subject, body, inReplyTo string, atts []Attachment) string {
	h := sha256.New()
	field := func(v string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(v)))
		h.Write(n[:])
		h.Write([]byte(v))
	}
	field(to)
	field(subject)
	field(body)
	field(inReplyTo)
	for _, a := range atts {
		sum := sha256.Sum256(a.Data)
		field(a.Filename)
		field(a.ContentType)
		field(hex.EncodeToString(sum[:]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ErrDraftChanged is ApproveIfDigest's answer when the draft is not the one
// the owner looked at.
var ErrDraftChanged = errors.New("the draft changed since you opened it: reload and look again")

// ApproveIfDigest approves draft id only if its digest is still digest, and
// returns a copy of exactly what was checked, so an edit after this call
// cannot change what is sent.
func (ds *DraftStore) ApproveIfDigest(id, digest string) (Draft, error) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	d, ok := ds.drafts[id]
	if !ok {
		return Draft{}, fmt.Errorf("draft %q not found", id)
	}
	if d.sending {
		return Draft{}, ErrDraftSending
	}
	if digest == "" || DraftDigest(d.To, d.Subject, d.Body, d.InReplyTo, d.Attachments) != digest {
		return Draft{}, ErrDraftChanged
	}
	if d.ApprovedAt.IsZero() {
		d.ApprovedAt = time.Now()
	}
	d.sending = true
	return *copyDraft(d), nil
}

// ErrDraftSending refuses a second send or a discard while a send of the
// same draft is still going (security-lead 16222 LOW-1).
var ErrDraftSending = errors.New("this draft is already being sent")

// SendDone ends a send ApproveIfDigest started: on success the draft is
// removed, on an error it can be sent again.
func (ds *DraftStore) SendDone(id string, err error) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	d, ok := ds.drafts[id]
	if !ok {
		return
	}
	if err != nil {
		d.sending = false
		return
	}
	delete(ds.drafts, id)
	ds.saveLocked()
}

// Discard removes a draft unless it is being sent.
func (ds *DraftStore) Discard(id string) error {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if d, ok := ds.drafts[id]; ok && d.sending {
		return ErrDraftSending
	}
	delete(ds.drafts, id)
	ds.saveLocked()
	return nil
}
