// SPDX-License-Identifier: Apache-2.0

package tools

import (
	"encoding/json"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/rysh-ai/rysh-cli-shared/knowledge"

	"github.com/rysh-ai/rysh-cli-code/internal/fleet"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// The heymates knowledge tools (hm-order-011/012) for hosted avatars: the
// same 14 read-only lookups over the embedded packs the heymates server
// engine uses, from one copy in rysh-shared knowledge. Like the family tools
// they are OPT-IN (Setup registers them in the pane's opt-in registry): a
// pane is offered one only when its agent profile names it, so a pane
// without a profile keeps exactly its tool set. `rysh family apply` names a
// hosted avatar's kind's tools (familyapply.ToolsFor).
//
// show_image does not hand its photo to the model: the checked part is
// published on KnowledgePartSubject for `rysh family serve`, which attaches
// it to the done line of the turn it belongs to (and re-checks it); the
// server re-checks it again before storing it.

// KnowledgePartSubject is where one pane's show_image publishes its parts.
// Exact per pane: nothing subscribes with a wildcard.
func KnowledgePartSubject(paneID string) string { return msg.T("pane", paneID, "family", "part") }

// knowledgePaneSink publishes one pane's parts. It cannot see whether the
// pane is answering a sibling's family_ask: serve attaches parts only to the
// turn it drives and drops the rest (the server engine refuses them during a
// sibling ask itself). Per-turn dedupe and the per-reply cap are serve's.
type knowledgePaneSink struct {
	nc     *nats.Conn
	paneID string
}

func (s knowledgePaneSink) SiblingAsk() bool { return false }

func (s knowledgePaneSink) AddPart(p knowledge.Part) knowledge.AddResult {
	if s.nc == nil {
		return knowledge.PartFailed
	}
	b, err := json.Marshal(p)
	if err != nil {
		return knowledge.PartFailed
	}
	if err := s.nc.Publish(KnowledgePartSubject(s.paneID), b); err != nil {
		slog.Warn("knowledge: show_image part not published", "pane", s.paneID, "err", err)
		return knowledge.PartFailed
	}
	return knowledge.PartAdded
}

// paneKind is the pane's agent kind: its fleet member's unit (`rysh family
// apply` sets unit = the avatar's kind). "" when the registry does not answer
// or does not know the pane; the books/films tools then ask for the kind.
func paneKind(nc *nats.Conn, paneID string) string {
	if nc == nil {
		return ""
	}
	r, err := fleet.Ask(nc, fleet.Query{}, familyBusTimeout)
	if err != nil {
		return ""
	}
	for _, f := range r.Fleets {
		for _, m := range f.Members {
			if m.PaneID == paneID {
				return m.Unit
			}
		}
	}
	return ""
}

// NewKnowledgeTools returns every knowledge tool, bound to this pane: its
// show_image parts go to KnowledgePartSubject(paneID), and suggest_titles /
// trends default to the pane's kind when it is books or films.
func NewKnowledgeTools(nc *nats.Conn, paneID string) []ToolExecutor {
	kindOf := func() string { return paneKind(nc, paneID) }
	return knowledge.OptInTools(kindOf, knowledgePaneSink{nc: nc, paneID: paneID})
}
