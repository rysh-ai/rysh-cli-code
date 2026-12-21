// SPDX-License-Identifier: Apache-2.0

package checkpoint

// conversation.go — CHECKPOINT (sprint 0.2.30, design 079 §conversation): a
// turn-start checkpoint also marks where the pane's agent conversation stood,
// so a rewind can put the files AND the conversation back to that turn.
//
// The mark is a git trailer in its own last paragraph of the checkpoint commit,
//
//	rysh-conversation: claude <session uuid> <message id>
//
// read back with %(trailers:...) in List. Every part is checked against a
// strict shape before it is written, so a mark can never add a line, and a
// session id that reaches a file name or `claude --resume` is always a uuid.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Conversation marks where an agent's conversation stood when a checkpoint was
// taken: the agent, its session id and the id of the last transcript entry
// before the turn. The zero value means the checkpoint carries no mark.
type Conversation struct {
	Program   string
	SessionID string
	Message   string
}

// IsZero reports whether c carries no mark.
func (c Conversation) IsZero() bool { return c == Conversation{} }

const convTrailer = "rysh-conversation"

var (
	convSessionRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	convMessageRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)
	// convPrograms are the agents whose conversation rysh can rewind.
	convPrograms = map[string]bool{"claude": true}
)

func (c Conversation) check() error {
	switch {
	case !convPrograms[c.Program]:
		return fmt.Errorf("checkpoint: no conversation rewind for agent %q", c.Program)
	case !convSessionRe.MatchString(c.SessionID):
		return errors.New("checkpoint: conversation session id is not a uuid")
	case !convMessageRe.MatchString(c.Message):
		return errors.New("checkpoint: conversation message id has an unexpected shape")
	}
	return nil
}

// Valid reports whether c is a mark SaveTurn would record.
func (c Conversation) Valid() bool { return c.check() == nil }

func (c Conversation) trailer() string {
	return convTrailer + ": " + c.Program + " " + c.SessionID + " " + c.Message
}

// parseConversation reads a trailer value back; anything off-shape is no mark.
func parseConversation(v string) Conversation {
	f := strings.Fields(v)
	if len(f) != 3 {
		return Conversation{}
	}
	c := Conversation{Program: f[0], SessionID: f[1], Message: f[2]}
	if c.check() != nil {
		return Conversation{}
	}
	return c
}

// SaveTurn is Save for a turn start that also records conv. A checkpoint is
// created when the tree OR the mark differs from the newest one.
func (s *Store) SaveTurn(ctx context.Context, label string, conv Conversation) (Checkpoint, bool, error) {
	if err := conv.check(); err != nil {
		return Checkpoint{}, false, err
	}
	return s.save(ctx, label, conv)
}

// transcriptLineMax bounds one transcript entry (a pasted image can be large).
const transcriptLineMax = 64 << 20

// eachTranscriptLine calls fn with every line of a JSONL file, newline cut.
func eachTranscriptLine(r io.Reader, fn func([]byte) bool) error {
	br := bufio.NewReaderSize(r, 1<<16)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > transcriptLineMax {
			return errors.New("checkpoint: a transcript entry is too large")
		}
		if l := bytes.TrimRight(line, "\r\n"); len(l) > 0 && !fn(l) {
			return nil
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

func entryUUID(line []byte) string {
	var e struct {
		UUID string `json:"uuid"`
	}
	if json.Unmarshal(line, &e) != nil || !convMessageRe.MatchString(e.UUID) {
		return ""
	}
	return e.UUID
}

// LastTranscriptMessage returns the uuid of the last entry in a claude
// transcript (JSONL) that has one.
func LastTranscriptMessage(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	last := ""
	if err := eachTranscriptLine(f, func(l []byte) bool {
		if u := entryUUID(l); u != "" {
			last = u
		}
		return true
	}); err != nil {
		return "", err
	}
	if last == "" {
		return "", errors.New("checkpoint: the transcript has no entry to mark")
	}
	return last, nil
}

// ForkClaudeTranscript writes a copy of the claude transcript src, cut after
// the entry whose uuid is message, as the session newID next to src, and
// returns its path. src is never modified, and an existing file is never
// overwritten.
func ForkClaudeTranscript(src, message, newID string) (string, error) {
	if !convSessionRe.MatchString(newID) {
		return "", errors.New("checkpoint: the new session id is not a uuid")
	}
	if !convMessageRe.MatchString(message) {
		return "", errors.New("checkpoint: the message id has an unexpected shape")
	}
	if strings.EqualFold(strings.TrimSuffix(filepath.Base(src), ".jsonl"), newID) {
		return "", errors.New("checkpoint: the fork must be a new session")
	}
	f, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer f.Close()
	idJSON, _ := json.Marshal(newID)
	var out bytes.Buffer
	found := false
	var lineErr error
	if err := eachTranscriptLine(f, func(l []byte) bool {
		var e map[string]json.RawMessage
		if err := json.Unmarshal(l, &e); err != nil {
			lineErr = fmt.Errorf("checkpoint: the transcript has an unreadable entry: %w", err)
			return false
		}
		if _, ok := e["sessionId"]; ok {
			e["sessionId"] = idJSON
		}
		b, err := json.Marshal(e)
		if err != nil {
			lineErr = err
			return false
		}
		out.Write(b)
		out.WriteByte('\n')
		found = entryUUID(l) == message
		return !found
	}); err != nil {
		return "", err
	}
	if lineErr != nil {
		return "", lineErr
	}
	if !found {
		return "", errors.New("checkpoint: the marked turn is not in this transcript (was it compacted or cleared?)")
	}
	dst := filepath.Join(filepath.Dir(src), newID+".jsonl")
	w, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("checkpoint: %w", err)
	}
	_, werr := w.Write(out.Bytes())
	if cerr := w.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(dst)
		return "", fmt.Errorf("checkpoint: %w", werr)
	}
	return dst, nil
}
