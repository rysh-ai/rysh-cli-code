// SPDX-License-Identifier: Apache-2.0

// Package waitsign reads what a pane's claude is waiting on from the tail of
// its session transcript, for the pane-title wait signs and message arrows
// (WAIT-SH, design 123). Read-only and local: it reads a transcript the
// daemon already finds (pane meta claude.session_id), and what it returns
// carries a sign, times and pane ids or names only, never transcript text.
package waitsign

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Sign is what the pane's claude waits on.
type Sign string

const (
	None  Sign = ""
	Shell Sign = "shell" // a foreground shell command (Bash, not run_in_background)
	Ask   Sign = "ask"   // a question or plan approval (AskUserQuestion, ExitPlanMode)
	Allow Sign = "allow" // a permission prompt (seen on the pane screen, not in the transcript)
	Reply Sign = "reply" // the turn ended with a plain-text question
)

// ArrowTTL is how long a message arrow is shown ("a few minutes").
const ArrowTTL = 3 * time.Minute

// Arrow is one pane-to-pane message: the other side's pane ("@name" or a pane
// id or id prefix) and when.
type Arrow struct {
	Pane string
	At   time.Time
}

// State is what Read found.
type State struct {
	Sign  Sign
	Since time.Time     // when the wait began
	ETA   time.Duration // Shell only: median of past runs of the same command; 0 = no history
	To    []Arrow       // messages this pane sent, newest first, one per target
	From  []Arrow       // messages this pane received, newest first, one per sender
}

// record is the part of a transcript line Read looks at.
type record struct {
	Type        string `json:"type"`
	Timestamp   string `json:"timestamp"`
	IsSidechain bool   `json:"isSidechain"`
	Operation   string `json:"operation"` // queue-operation
	Content     string `json:"content"`   // queue-operation
	Message     struct {
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type      string `json:"type"`
	Text      string `json:"text"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	ToolUseID string `json:"tool_use_id"`
	Input     struct {
		Description     string `json:"description"`
		Command         string `json:"command"`
		RunInBackground bool   `json:"run_in_background"`
	} `json:"input"`
}

// tabMsgHeader is how a tab-msg arrives: "[tab-msg from <name> (<pane id
// prefix>)]". Only the id prefix is kept.
var tabMsgHeader = regexp.MustCompile(`\[tab-msg from [^\s()\]]+ \(([0-9a-f]{8})\)\]`)

type pending struct {
	sign  Sign
	since time.Time
	key   string // Bash: description, else command
}

// Parser is Read fed a transcript as it grows (E-115): each line is parsed
// once, when its newline arrives, instead of the whole tail on every poll.
type Parser struct {
	open      map[string]pending // tool_use id -> wait
	order     []string           // open ids, oldest first (closed ones pruned lazily)
	durations map[string][]time.Duration
	reply     State
	to, from  map[string]time.Time
	partial   []byte // the last line, until its newline arrives
	dropping  bool   // the current line passed maxLine: skip it to its newline
	health    Health // AGENT-HEALTH view (health.go)
}

// maxLine caps an unfinished line held between Feeds; a longer line is
// dropped, as a torn line is (15394 LOW).
const maxLine = 2 << 20

// maxDurations is how many past runs of one command the ETA median keeps.
const maxDurations = 64

// NewParser returns an empty Parser.
func NewParser() *Parser {
	return &Parser{open: map[string]pending{}, durations: map[string][]time.Duration{},
		to: map[string]time.Time{}, from: map[string]time.Time{}}
}

// Feed parses data, the transcript's next bytes. Complete lines are parsed
// now; an unfinished last line waits for the rest.
func (p *Parser) Feed(data []byte) {
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			p.partial = append(p.partial, data...)
			if len(p.partial) > maxLine {
				p.partial, p.dropping = nil, true
			}
			return
		}
		if p.dropping {
			p.partial, p.dropping = p.partial[:0], false // the rest of an over-long line
		} else if len(p.partial) > 0 {
			p.line(append(p.partial, data[:i]...))
			p.partial = p.partial[:0]
		} else {
			p.line(data[:i])
		}
		data = data[i+1:]
	}
}

// State is what the lines fed so far say.
func (p *Parser) State() State {
	s := p.reply
	for i := len(p.order) - 1; i >= 0; i-- {
		if w, ok := p.open[p.order[i]]; ok && w.sign != None {
			s = State{Sign: w.sign, Since: w.since}
			if w.sign == Shell {
				s.ETA = median(p.durations[w.key])
			}
			break
		}
	}
	s.To, s.From = arrows(p.to), arrows(p.from)
	return s
}

// line parses one transcript line (a torn or foreign line is skipped).
func (p *Parser) line(ln []byte) {
	var r record
	if len(bytes.TrimSpace(ln)) == 0 || json.Unmarshal(ln, &r) != nil || r.IsSidechain {
		return
	}
	at, _ := time.Parse(time.RFC3339Nano, r.Timestamp)
	p.noteHealthLine(at)
	switch r.Type {
	case "queue-operation":
		if r.Operation == "enqueue" {
			noteFrom(p.from, r.Content, at)
		}
	case "user":
		var text string
		if json.Unmarshal(r.Message.Content, &text) == nil {
			p.openHealthTurn()
			p.reply = State{}
			noteFrom(p.from, text, at)
			return
		}
		var blocks []block
		_ = json.Unmarshal(r.Message.Content, &blocks)
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				if w, ok := p.open[b.ToolUseID]; ok {
					if w.sign == Shell && w.key != "" && !at.IsZero() {
						d := append(p.durations[w.key], at.Sub(w.since))
						if len(d) > maxDurations {
							d = d[len(d)-maxDurations:]
						}
						p.durations[w.key] = d
					}
					delete(p.open, b.ToolUseID)
				}
			case "text":
				p.openHealthTurn()
				p.reply = State{}
				noteFrom(p.from, b.Text, at)
			}
		}
	case "assistant":
		var blocks []block
		_ = json.Unmarshal(r.Message.Content, &blocks)
		p.noteHealthCalls(r.Message.Content)
		var text string
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				p.reply = State{}
				w := pending{since: at}
				switch b.Name {
				case "Bash":
					for _, t := range tabMsgTargets(b.Input.Command) {
						p.to[t] = at
					}
					if !b.Input.RunInBackground {
						w.sign, w.key = Shell, b.Input.Description
						if w.key == "" {
							w.key = b.Input.Command
						}
					}
				case "AskUserQuestion", "ExitPlanMode":
					w.sign = Ask
				}
				p.open[b.ID] = w
				p.order = append(p.order, b.ID)
			case "text":
				text += b.Text
			}
		}
		if r.Message.StopReason == "end_turn" {
			// The turn ended: nothing it started is still waited on, and
			// every message received before it has been answered.
			p.open, p.order = map[string]pending{}, nil
			p.health.TurnOpen, p.health.Calls = false, nil
			for k, t := range p.from {
				if !t.After(at) {
					delete(p.from, k)
				}
			}
			p.reply = State{}
			if strings.HasSuffix(strings.TrimSpace(text), "?") {
				p.reply = State{Sign: Reply, Since: at}
			}
		}
	}
	p.prune()
}

// prune drops closed ids from order once they outnumber the open ones, so
// a long turn's order stays bounded.
func (p *Parser) prune() {
	if len(p.order) < 2*len(p.open)+64 {
		return
	}
	kept := p.order[:0]
	for _, id := range p.order {
		if _, ok := p.open[id]; ok {
			kept = append(kept, id)
		}
	}
	p.order = kept
}

// Read reads a transcript tail (JSONL; a torn first line is skipped).
func Read(data []byte) State {
	p := NewParser()
	p.Feed(data)
	if len(p.partial) > 0 {
		p.line(p.partial) // a tail need not end in a newline
	}
	return p.State()
}

// noteFrom records the sender of a tab-msg in text.
func noteFrom(from map[string]time.Time, text string, at time.Time) {
	if m := tabMsgHeader.FindStringSubmatch(text); m != nil && at.After(from[m[1]]) {
		from[m[1]] = at
	}
}

// tabMsgTargets returns the panes a shell command sends tab-msg to: the
// target before "--" ("@name" or a pane id) and every name of a --to list.
func tabMsgTargets(cmd string) []string {
	var out []string
	f := strings.Fields(cmd)
	for i := 0; i < len(f); i++ {
		if !strings.HasSuffix(f[i], "tab-msg") {
			continue
		}
		var targets []string
		resolve := false
		j := i + 1
		for ; j < len(f) && f[j] != "--"; j++ {
			a := f[j]
			switch {
			case a == "--resolve": // prints the socket, sends nothing
				resolve = true
			case a == "--to" && j+1 < len(f):
				j++
				for _, t := range strings.Split(f[j], ",") {
					if paneRef(t) {
						targets = append(targets, t)
					}
				}
			case strings.HasPrefix(a, "-"):
			case paneRef(a):
				targets = append(targets, a)
			}
		}
		if !resolve {
			out = append(out, targets...)
		}
		i = j
	}
	return out
}

var paneRefRE = regexp.MustCompile(`^(@[A-Za-z0-9._-]+|[0-9a-f]{8}[0-9a-f-]*)$`)

// paneRef accepts "@name" or a pane id (prefix) and nothing else, so no other
// part of a command is ever kept.
func paneRef(s string) bool { return paneRefRE.MatchString(s) }

// arrows lists m newest first (ties by pane, for a stable order).
func arrows(m map[string]time.Time) []Arrow {
	var out []Arrow
	for p, t := range m {
		out = append(out, Arrow{Pane: p, At: t})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].At.Equal(out[j].At) {
			return out[i].At.After(out[j].At)
		}
		return out[i].Pane < out[j].Pane
	})
	return out
}

func median(d []time.Duration) time.Duration {
	if len(d) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// Live is s at now: arrows older than ArrowTTL dropped.
func (s State) Live(now time.Time) State {
	keep := func(a []Arrow) []Arrow {
		var out []Arrow
		for _, x := range a {
			if now.Sub(x.At) < ArrowTTL {
				out = append(out, x)
			}
		}
		return out
	}
	s.To, s.From = keep(s.To), keep(s.From)
	return s
}

// WithPrompt folds in the pane screen's prompt verdict (the attention
// watcher's "prompt"): a question menu stays Ask, anything else is Allow.
func (s State) WithPrompt(prompt bool) State {
	if prompt && s.Sign != Ask {
		s.Sign, s.ETA = Allow, 0
	}
	return s
}

// After returns what s shows to a user who visited the pane at seen (design
// 123, Reset on visit): the arrows and the Reply, Ask or Allow sign that were
// there by then are dropped; a Shell sign is progress and stays. A zero seen
// drops nothing.
func (s State) After(seen time.Time) State {
	if seen.IsZero() {
		return s
	}
	keep := func(a []Arrow) []Arrow {
		var out []Arrow
		for _, x := range a {
			if x.At.After(seen) {
				out = append(out, x)
			}
		}
		return out
	}
	s.To, s.From = keep(s.To), keep(s.From)
	if s.Sign != Shell && !s.Since.After(seen) {
		s = State{To: s.To, From: s.From}
	}
	return s
}

// Equal reports whether two states show the same.
func (s State) Equal(o State) bool {
	eq := func(a, b []Arrow) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i].Pane != b[i].Pane || !a[i].At.Equal(b[i].At) {
				return false
			}
		}
		return true
	}
	return s.Sign == o.Sign && s.Since.Equal(o.Since) && s.ETA == o.ETA && eq(s.To, o.To) && eq(s.From, o.From)
}
