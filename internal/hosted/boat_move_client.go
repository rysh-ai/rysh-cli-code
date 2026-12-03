// SPDX-License-Identifier: Apache-2.0

package hosted

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/localonly"
)

// BP "Run this pane in Boat": the client half of the contract agreed with
// boat-api (root out/cli-core-bp-contract.md v2).

// MaxSeedPart is the server's cap on one compressed seed part (contract A).
const MaxSeedPart = 100 << 20

// MaxSeedParts is the server's highest part number; parts are 1..MaxSeedParts.
const MaxSeedParts = 64

// SeedResult is the server's running total after a seed part.
type SeedResult struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// AgentResume names the session an agent resumes and its transcript, a path
// relative to the seed root ending in .jsonl that the server moves into the
// agent's own store.
type AgentResume struct {
	SessionID  string `json:"session_id"`
	Transcript string `json:"transcript"`
}

// AgentStart starts an agent pane in the sandbox. There are no free args
// (contract B: a flag surface).
type AgentStart struct {
	Kind   string       `json:"kind"`
	Cwd    string       `json:"cwd"`
	Resume *AgentResume `json:"resume,omitempty"`
}

// AgentStarted is the new pane; the call answers without waiting for it.
type AgentStarted struct {
	Pane  string `json:"pane"`
	State string `json:"state"`
}

var sessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// Validate refuses what the server would refuse, before any request.
func (a AgentStart) Validate() error {
	switch a.Kind {
	case "claude", "codex":
	default:
		return fmt.Errorf("agent kind %q: want claude or codex", a.Kind)
	}
	if !strings.HasPrefix(a.Cwd, "/") || path.Clean(a.Cwd) != a.Cwd {
		return fmt.Errorf("agent cwd %q: want a clean absolute path", a.Cwd)
	}
	if r := a.Resume; r != nil {
		if !sessionIDRe.MatchString(r.SessionID) {
			return fmt.Errorf("the session id is not a valid id")
		}
		t := r.Transcript
		if t == "" || strings.HasPrefix(t, "/") || path.Clean(t) != t || t == ".." || strings.HasPrefix(t, "../") || !strings.HasSuffix(t, ".jsonl") {
			return fmt.Errorf("transcript %q: want a path inside the seed ending in .jsonl", t)
		}
	}
	return nil
}

// SandboxStartAgent starts an agent pane (contract B). idemPrefix is the
// move's idempotency key prefix.
func (c *Client) SandboxStartAgent(ctx context.Context, id string, a AgentStart, idemPrefix string) (AgentStarted, error) {
	if err := a.Validate(); err != nil {
		return AgentStarted{}, err
	}
	p, err := c.sandboxPath(id, "agents")
	if err != nil {
		return AgentStarted{}, err
	}
	var out AgentStarted
	err = c.do(ctx, http.MethodPost, p, a, http.Header{"Idempotency-Key": {idemPrefix + "-agent"}}, &out)
	return out, err
}

// SandboxSeed uploads one part of the seed: a gzip'd tar that extends the
// tree at /home/rysh/work (contract A). The body is streamed, at most
// MaxSeedPart bytes; the caller splits a bigger repo into parts.
func (c *Client) SandboxSeed(ctx context.Context, id string, part int, idemPrefix string, body io.Reader) (SeedResult, error) {
	// SC-E9: this PUT skips c.do, so it carries its own local-only gate,
	// before anything is validated or read from body.
	if err := localonly.Check("sandboxes"); err != nil {
		return SeedResult{}, err
	}
	if err := c.Conn.Validate(); err != nil {
		return SeedResult{}, err
	}
	if part < 1 || part > MaxSeedParts {
		return SeedResult{}, fmt.Errorf("seed part %d is outside 1..%d", part, MaxSeedParts)
	}
	p, err := c.sandboxPath(id, "seed")
	if err != nil {
		return SeedResult{}, err
	}
	n := strconv.Itoa(part)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, strings.TrimRight(c.URL, "/")+p+"?part="+n,
		io.LimitReader(body, MaxSeedPart+1))
	if err != nil {
		return SeedResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/gzip")
	// One key for every part of a seed (boat-api 3b29520d): the server keys the
	// seed, not the part; a new key on a seeded sandbox is 409 seed_conflict.
	req.Header.Set("Idempotency-Key", idemPrefix+"-seed")
	resp, err := c.http().Do(req)
	if err != nil {
		return SeedResult{}, fmt.Errorf("could not reach the server: %s", scrub(err.Error(), []string{c.APIKey}))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return SeedResult{}, friendly(resp.StatusCode, scrub(e.Error, []string{c.APIKey}))
	}
	var out SeedResult
	if err := json.Unmarshal(raw, &out); err != nil {
		return SeedResult{}, fmt.Errorf("the server answered with something that is not a seed result")
	}
	return out, nil
}
