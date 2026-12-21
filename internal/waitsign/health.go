// SPDX-License-Identifier: Apache-2.0

package waitsign

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// HealthCalls is how many of a turn's last tool calls Health keeps.
const HealthCalls = 8

// Health is what AGENT-HEALTH needs from a transcript: whether a turn is
// open, when the transcript last moved, and the turn's last tool calls as
// short hashes (name and input), never their text.
type Health struct {
	TurnOpen bool
	LastAt   time.Time
	Calls    []string // hex, oldest first, at most HealthCalls
}

// healthKey keys the call hashes (15808 MED-1): random per daemon process,
// only in memory, so a viewer of the live keys cannot confirm a guessed call.
var healthKey = newHealthKey()

// newHealthKey returns a fresh random key.
func newHealthKey() []byte {
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		panic("waitsign: no random health key: " + err.Error())
	}
	return k
}

// Health returns the parser's health view (a copy).
func (p *Parser) Health() Health {
	h := p.health
	h.Calls = append([]string(nil), p.health.Calls...)
	return h
}

// noteHealthLine moves LastAt to a parsed line's time.
func (p *Parser) noteHealthLine(at time.Time) {
	if at.After(p.health.LastAt) {
		p.health.LastAt = at
	}
}

// openHealthTurn starts a turn: the person wrote, so the calls start over.
func (p *Parser) openHealthTurn() {
	p.health.TurnOpen, p.health.Calls = true, nil
}

// noteHealthCalls adds an assistant line's tool calls as keyed hashes (HMAC
// with healthKey) of name and input; the text itself is never kept.
func (p *Parser) noteHealthCalls(content json.RawMessage) {
	var uses []struct {
		Type  string          `json:"type"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(content, &uses) != nil {
		return
	}
	for _, u := range uses {
		if u.Type != "tool_use" {
			continue
		}
		m := hmac.New(sha256.New, healthKey)
		m.Write([]byte(u.Name + "\x00"))
		m.Write(u.Input)
		p.health.Calls = append(p.health.Calls, hex.EncodeToString(m.Sum(nil)[:8]))
		if n := len(p.health.Calls); n > HealthCalls {
			p.health.Calls = append([]string(nil), p.health.Calls[n-HealthCalls:]...)
		}
	}
}
