// SPDX-License-Identifier: Apache-2.0

package timeline

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultMaxBytes is how much of a transcript's tail is read when Options does
// not say: a long session is tens of megabytes, and a timeline wants its end.
const DefaultMaxBytes = 8 << 20

// maxSubagents bounds the subagent files read per session (the newest ones).
const maxSubagents = 64

// Options tunes a read.
type Options struct {
	// MaxBytes is how much of each file's tail is read; 0 means DefaultMaxBytes.
	MaxBytes int64
}

func (o Options) maxBytes() int64 {
	if o.MaxBytes > 0 {
		return o.MaxBytes
	}
	return DefaultMaxBytes
}

// claudeRecord is the part of a transcript line the timeline reads.
type claudeRecord struct {
	Type               string `json:"type"`
	UUID               string `json:"uuid"`
	Timestamp          string `json:"timestamp"`
	IsMeta             bool   `json:"isMeta"`
	IsSidechain        bool   `json:"isSidechain"`
	AgentID            string `json:"agentId"`
	PermissionDecision *struct {
		Decision string `json:"decision"`
		Source   string `json:"source"`
	} `json:"permissionDecision"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
}

// ReadClaudeSession reads one claude session transcript and its subagents'
// transcripts into a timeline, oldest first.
func ReadClaudeSession(path string, o Options) ([]Event, error) {
	data, err := readTail(path, o.maxBytes())
	if err != nil {
		return nil, err
	}
	p := &claudeParser{tools: map[string]string{}}
	p.parse(data, AgentMain)
	evs := p.out
	evs = append(evs, readSubagents(strings.TrimSuffix(path, ".jsonl"), o, p.tools)...)
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].At < evs[j].At })
	return evs, nil
}

// readTail reads the last max bytes of a file, dropping a first line the cut
// tore.
func readTail(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	off := int64(0)
	if st.Size() > max {
		off = st.Size() - max
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, max))
	if err != nil {
		return nil, err
	}
	if off > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return nil, nil
		}
		data = data[i+1:]
	}
	return data, nil
}

type claudeParser struct {
	tools map[string]string // call id -> tool name, across the session and its subagents
	out   []Event
	first int64 // time of the first record parsed
	last  int64
}

func (p *claudeParser) parse(data []byte, agent string) {
	for n, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var r claudeRecord
		if json.Unmarshal(line, &r) != nil {
			continue // a line claude is still writing, or not a record
		}
		if at := parseTime(r.Timestamp); at > 0 {
			p.last = at
			if p.first == 0 {
				p.first = at
			}
		}
		if (r.Type != "user" && r.Type != "assistant") || r.IsMeta || p.last == 0 {
			continue
		}
		who := agent
		if agent == AgentMain && r.IsSidechain {
			who = "sidechain" // older claude kept subagent lines in the main file
			if r.AgentID != "" {
				who = r.AgentID
			}
		}
		id := r.UUID
		if id == "" {
			id = "line" + strconv.Itoa(n)
		}
		p.record(r, who, id)
	}
}

func (p *claudeParser) add(e Event) {
	e.At, e.Source = p.last, SourceClaude
	p.out = append(p.out, e)
}

func (p *claudeParser) record(r claudeRecord, agent, id string) {
	var s string
	if json.Unmarshal(r.Message.Content, &s) == nil {
		if r.Type == "user" {
			p.add(Event{ID: id, Kind: KindPrompt, Agent: agent, Summary: Summary(s)})
		} else {
			p.add(Event{ID: id, Kind: KindReply, Agent: agent, Summary: Summary(s)})
		}
		return
	}
	var blocks []claudeBlock
	if json.Unmarshal(r.Message.Content, &blocks) != nil {
		return
	}
	for i, b := range blocks {
		bid := id + ":" + strconv.Itoa(i)
		switch b.Type {
		case "text":
			kind := KindReply
			if r.Type == "user" {
				kind = KindPrompt
			}
			p.add(Event{ID: bid, Kind: kind, Agent: agent, Summary: Summary(b.Text)})
		case "tool_use":
			p.tools[b.ID] = b.Name
			p.add(Event{ID: bid, Kind: KindToolCall, Agent: agent, Tool: b.Name, CallID: b.ID, Summary: toolSummary(b.Name, b.Input)})
		case "tool_result":
			tool := p.tools[b.ToolUseID]
			if d := r.PermissionDecision; d != nil && (d.Decision == "reject" || !strings.EqualFold(d.Source, "config")) {
				by := d.Source
				if strings.HasPrefix(by, "user") {
					by = "user"
				}
				p.add(Event{ID: bid + ":approval", Kind: KindApproval, Agent: agent, Tool: tool, CallID: b.ToolUseID,
					Decision: Summary(d.Decision), By: Summary(by)})
			}
			p.add(Event{ID: bid, Kind: KindToolResult, Agent: agent, Tool: tool, CallID: b.ToolUseID, Error: b.IsError})
		}
		// thinking, images and anything newer are not carried
	}
}

// toolSummary names what a call acted on, from one known field of its input.
// An unknown tool (an MCP server's, say) gets none: its input is not ours to
// show.
func toolSummary(name string, raw json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(raw, &in) != nil {
		return ""
	}
	str := func(k string) string { v, _ := in[k].(string); return v }
	switch name {
	case "Bash":
		line, _, _ := strings.Cut(strings.TrimSpace(str("command")), "\n")
		return Summary(line)
	case "Read", "Edit", "MultiEdit", "Write":
		return Summary(str("file_path"))
	case "NotebookEdit", "NotebookRead":
		return Summary(str("notebook_path"))
	case "Grep", "Glob":
		return Summary(str("pattern"))
	case "WebFetch":
		return Summary(str("url"))
	case "WebSearch":
		return Summary(str("query"))
	case "Agent", "Task":
		return Summary(strings.TrimPrefix(str("subagent_type")+": "+str("description"), ": "))
	}
	return ""
}

// readSubagents reads <session>/subagents/agent-<id>.jsonl, newest files
// first up to maxSubagents, each opened by a subagent_start linked to the
// parent call named in its .meta.json.
func readSubagents(sessionDir string, o Options, tools map[string]string) []Event {
	paths, _ := filepath.Glob(filepath.Join(sessionDir, "subagents", "agent-*.jsonl"))
	if len(paths) > maxSubagents {
		sort.Slice(paths, func(i, j int) bool { return modTime(paths[i]).After(modTime(paths[j])) })
		paths = paths[:maxSubagents]
	}
	sort.Strings(paths)
	var out []Event
	for _, path := range paths {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "agent-"), ".jsonl")
		data, err := readTail(path, o.maxBytes())
		if err != nil || id == "" {
			continue
		}
		var meta struct {
			AgentType   string `json:"agentType"`
			Description string `json:"description"`
			ToolUseID   string `json:"toolUseId"`
		}
		if b, err := os.ReadFile(strings.TrimSuffix(path, ".jsonl") + ".meta.json"); err == nil {
			_ = json.Unmarshal(b, &meta)
		}
		p := &claudeParser{tools: tools}
		p.parse(data, id)
		if p.first == 0 {
			continue
		}
		start := Event{ID: "subagent:" + id, At: p.first, Kind: KindSubagentStart, Source: SourceClaude, Agent: id,
			Tool: tools[meta.ToolUseID], CallID: meta.ToolUseID,
			Summary: Summary(strings.TrimPrefix(meta.AgentType+": "+meta.Description, ": "))}
		out = append(out, start)
		out = append(out, p.out...)
	}
	return out
}

func modTime(path string) time.Time {
	st, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

func parseTime(s string) int64 {
	if s == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return 0
	}
	return t.UnixMilli()
}
