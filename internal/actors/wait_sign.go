// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"io"
	"maps"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/domain"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/waitsign"
)

// wait_sign.go — pane-title wait signs and message arrows (WAIT-SH, design
// 123). The attention watcher polls the pane's claude transcript (the session
// in claude.session_id) and posts what it waits on onto the mailbox; live
// snapshots carry it as the wait.* keys. READ-ONLY and local: the transcript
// is only read, and nothing of its text leaves waitsign (a sign, times and
// pane ids or names).

const (
	// waitPoll is how often the watcher looks at the transcript; it is read
	// again only when its size or time changed.
	waitPoll = time.Second
	// waitTailBytes is how much of the transcript's end is read: enough for
	// the open tool call and the history the ETA median uses.
	waitTailBytes = 2 << 20
	// waitRefind is how often the transcript path is looked up again (a
	// session not written yet, or resumed under another project folder).
	waitRefind = 30 * time.Second
)

// paneWaitMsg carries the watcher's wait state onto the pane's mailbox.
type paneWaitMsg struct{ st waitsign.State }

// applyWait records the watcher's state and repaints on a change.
func (p *PaneActor) applyWait(st waitsign.State) {
	if st.Equal(p.wait) {
		return
	}
	p.wait = st
	p.notifyLayoutDirty()
}

// waitShown is the wait state the title shows: a permission or question
// prompt the attention watcher saw on screen outranks a running command.
// What was there at the user's last visit is not shown again.
func (p *PaneActor) waitShown() waitsign.State {
	if !p.attn.prompt {
		return p.wait.After(p.waitSeen)
	}
	s := p.wait.WithPrompt(true)
	if s.Sign == waitsign.Allow {
		s.Since = time.UnixMilli(p.attn.promptSince)
	}
	return s.After(p.waitSeen)
}

// noteVisit records a visit at now (design 123 Reset on visit) and repaints
// when the title loses something.
func (p *PaneActor) noteVisit(now time.Time) {
	shown := p.waitShown()
	p.waitSeen = now
	if !p.waitShown().Equal(shown) {
		p.notifyLayoutDirty()
	}
}

// notePaneVisit tells the focused pane it was visited when focus moved to it
// while handling m, or m focused it again by id. Every focus path (keys, tab
// switch, click, web UI) ends in w.activePaneID.
func (w *WorkspaceActor) notePaneVisit(before string, m interface{}) {
	id := w.activePaneID
	if id == "" || w.pub == nil {
		return
	}
	if f, ok := m.(*msg.MsgFocusPaneByID); id == before && (!ok || f.ID != id) {
		return
	}
	_ = w.pub.Send(msg.T("pane", id, "inbox"), &msg.MsgPaneVisited{})
}

// waitSignMeta returns the live wait keys for s (design 123); nil when there
// is nothing to show.
func waitSignMeta(s waitsign.State) map[string]string {
	out := map[string]string{}
	if s.Sign != waitsign.None {
		out[domain.PaneMetaWaitSign] = string(s.Sign)
		out[domain.PaneMetaWaitSince] = strconv.FormatInt(s.Since.UnixMilli(), 10)
		if s.Sign == waitsign.Shell && s.ETA > 0 {
			out[domain.PaneMetaWaitETA] = strconv.FormatInt(s.ETA.Milliseconds(), 10)
		}
	}
	join := func(a []waitsign.Arrow) string {
		var ids []string
		for _, x := range a { // newest first
			if len(ids) == waitMaxRefs {
				break
			}
			if len(x.Pane) <= waitMaxRefLen {
				ids = append(ids, x.Pane)
			}
		}
		return strings.Join(ids, ",")
	}
	if v := join(s.To); v != "" {
		out[domain.PaneMetaWaitTo] = v
	}
	if v := join(s.From); v != "" {
		out[domain.PaneMetaWaitFrom] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// Arrow refs come from transcript text: the meta keeps at most waitMaxRefs
// of them, and none longer than waitMaxRefLen.
const (
	waitMaxRefs   = 8
	waitMaxRefLen = 64
)

// waitReader is the watcher's transcript cache.
type waitReader struct {
	last    time.Time // last poll
	sid     string
	path    string
	foundAt time.Time
	size    int64
	mod     time.Time
	parsed  waitsign.State
	sent    waitsign.State
	// health is the parser's AGENT-HEALTH view at size; sentHealth the keys
	// last posted (health_meta.go).
	health     waitsign.Health
	sentHealth map[string]string
	// parser holds the transcript parsed up to size; only what the file grew
	// by is read and parsed next (E-115).
	parser *waitsign.Parser
	// readBytes counts the transcript bytes read, for the cost test (E-115).
	readBytes int64
}

// sendWait posts st onto the mailbox.
func (p *PaneActor) sendWait(st waitsign.State) {
	if f, ok := p.waitSend.Load().(func(waitsign.State)); ok && f != nil {
		f(st)
	}
}

// pollWait reads the transcript when due and posts a changed state. A pane
// with no foreground program or no claude session shows nothing.
func (p *PaneActor) pollWait(r *waitReader, program string, now time.Time) {
	if now.Sub(r.last) < waitPoll {
		return
	}
	r.last = now
	sid, _ := p.waitSID.Load().(string)
	st := waitsign.State{}
	var hm map[string]string
	if program != "" && canonicalUUID(sid) {
		st = r.read(sid, now).Live(now)
		hm = healthMeta(r.health)
	}
	if !st.Equal(r.sent) {
		r.sent = st
		p.sendWait(st)
	}
	if !maps.Equal(hm, r.sentHealth) {
		r.sentHealth = hm
		p.sendHealth(hm)
	}
}

// read returns the parsed transcript of sid, reading it only when it changed.
func (r *waitReader) read(sid string, now time.Time) waitsign.State {
	if sid != r.sid {
		*r = waitReader{last: r.last, sent: r.sent, sentHealth: r.sentHealth, sid: sid}
	}
	if r.foundAt.IsZero() || now.Sub(r.foundAt) >= waitRefind {
		r.path, r.foundAt = claudeTranscriptPath(sid), now
	}
	if r.path == "" {
		r.health = waitsign.Health{}
		return waitsign.State{}
	}
	st, err := os.Stat(r.path)
	if err != nil {
		r.path, r.health = "", waitsign.Health{}
		return waitsign.State{}
	}
	if st.Size() == r.size && st.ModTime().Equal(r.mod) {
		return r.parsed
	}
	// Grown: parse only the new bytes. Shrunk, replaced, or grown by more
	// than the tail: start again from the tail.
	grow := st.Size() - r.size
	if r.parser == nil || grow < 0 || grow > waitTailBytes {
		data, err := readTranscriptTail(r.path, waitTailBytes)
		if err != nil {
			return r.parsed
		}
		r.readBytes += int64(len(data))
		r.parser = waitsign.NewParser()
		r.parser.Feed(data)
		r.size = st.Size() - waitTailBytes
		if r.size < 0 {
			r.size = 0
		}
		r.size += int64(len(data))
	} else if grow > 0 {
		data, err := readTranscriptRange(r.path, r.size, grow)
		if err != nil {
			return r.parsed
		}
		r.readBytes += int64(len(data))
		r.parser.Feed(data)
		r.size += int64(len(data))
	}
	r.mod, r.parsed, r.health = st.ModTime(), r.parser.State(), r.parser.Health()
	return r.parsed
}

// readTranscriptRange reads at most n bytes of path from off.
func readTranscriptRange(path string, off, n int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.NewSectionReader(f, off, n))
}

// readTranscriptTail reads the last max bytes of path (waitsign skips a torn first
// line).
func readTranscriptTail(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if off := st.Size() - max; off > 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, max))
}
