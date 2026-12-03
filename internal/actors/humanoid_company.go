// SPDX-License-Identifier: Apache-2.0

package actors

// Company roles (G15b, design note out/channels-g15b-design.md).
//
// On a company workspace (a `company:` block, design 037) a role agent:
//   - reads the company through company_read, answered from the session's
//     CompanyActor (company.query on the local bus): the connect key never
//     reaches the role, and the role gets no write tool;
//   - is prompted once per new company item it lists in role.company_events
//     ("enquiry", "order"), with one cleaned line that carries the reference,
//     never the customer's name, email, phone, message or notes. The ids it
//     has seen are kept in <RyshDir>/memory/roles/<role>/company-seen.json, so
//     a restart neither repeats nor misses an item; the first complete
//     snapshot without that file is the baseline and prompts nothing. A
//     partial snapshot (Link.LastError set) is never the baseline, and the
//     seen set is kept in memory too, so a failed save does not reset it.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/tools"
)

const (
	// roleCompanyPromptsMax caps the prompts one snapshot sends; the rest are
	// summed up in one line.
	roleCompanyPromptsMax = 5
	// roleCompanySeenMax is how many seen ids are kept (newest).
	roleCompanySeenMax = 500
	// roleCompanySubjectMax caps an enquiry subject in the event line.
	roleCompanySubjectMax = 120
	// roleCompanyQueryTimeout bounds one company.query for company_read.
	roleCompanyQueryTimeout = 5 * time.Second
)

// roleCompanySeen is the persisted seen set: ids in the order first seen.
type roleCompanySeen struct {
	IDs []string `json:"ids"`
}

// roleCompanySeenSet is a role's seen set in memory. base is true once a
// baseline exists (read from the file, or taken from a complete snapshot).
type roleCompanySeenSet struct {
	seen  map[string]bool
	order []string
	base  bool
}

// companySeenSet returns the role's seen set, read from its file once.
func (h *HumanoidActor) companySeenSet() *roleCompanySeenSet {
	if h.companySeen == nil {
		seen, order, ok := h.loadCompanySeen()
		h.companySeen = &roleCompanySeenSet{seen: seen, order: order, base: ok}
	}
	return h.companySeen
}

// trimCompanySeen keeps at most roleCompanySeenMax ids, dropping the oldest
// ones the current snapshot no longer lists. An id still listed is never
// dropped (it would be prompted again on the next snapshot), so a snapshot
// larger than the cap keeps all of its ids.
func trimCompanySeen(order []string, current map[string]bool) []string {
	drop := len(order) - roleCompanySeenMax
	if drop <= 0 {
		return order
	}
	kept := make([]string, 0, len(order))
	for _, id := range order {
		if drop > 0 && !current[id] {
			drop--
			continue
		}
		kept = append(kept, id)
	}
	return kept
}

func (h *HumanoidActor) companyWorkspace() bool { return h.role != nil && h.cfg.Company.Enabled() }

func (h *HumanoidActor) wantsCompanyEvent(kind string) bool {
	return h.companyWorkspace() && slices.Contains(h.role.CompanyEvents, kind)
}

func (h *HumanoidActor) companySeenPath() string {
	return filepath.Join(h.cfg.RyshDir, "memory", "roles", h.name, "company-seen.json")
}

// loadCompanySeen reads the seen set; ok is false when there is none yet.
func (h *HumanoidActor) loadCompanySeen() (seen map[string]bool, order []string, ok bool) {
	data, err := os.ReadFile(h.companySeenPath())
	if err != nil {
		return map[string]bool{}, nil, false
	}
	var s roleCompanySeen
	if json.Unmarshal(data, &s) != nil {
		slog.Warn("role: company seen file unreadable; treating the next snapshot as the baseline", "role", h.name)
		return map[string]bool{}, nil, false
	}
	seen = make(map[string]bool, len(s.IDs))
	for _, id := range s.IDs {
		seen[id] = true
	}
	return seen, s.IDs, true
}

func (h *HumanoidActor) saveCompanySeen(order []string) {
	data, err := json.Marshal(roleCompanySeen{IDs: order})
	if err != nil {
		return
	}
	path := h.companySeenPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		slog.Warn("role: company seen file not saved", "role", h.name, "err", err)
		return
	}
	tmp := path + ".tmp"
	err = os.WriteFile(tmp, data, 0o600)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		slog.Warn("role: company seen file not saved; the seen set is kept in memory", "role", h.name, "err", err)
	}
}

// companyEventLines turns the items of snap not in seen into event lines, and
// returns every id of the snapshot it looked at (so the caller can mark them
// seen). Only the kinds the role listed are looked at.
func (h *HumanoidActor) companyEventLines(snap msg.CompanySnapshot, seen map[string]bool) (lines, ids []string) {
	if h.wantsCompanyEvent("enquiry") {
		for _, e := range snap.Enquiries {
			id := "enquiry:" + e.ID
			ids = append(ids, id)
			if e.ID == "" || seen[id] {
				continue
			}
			lines = append(lines, fmt.Sprintf("[company] new enquiry %s (%s): %s",
				tools.CleanLine(e.Reference, 40), tools.CleanLine(e.Kind, 40), tools.CleanLine(e.Subject, roleCompanySubjectMax)))
		}
	}
	if h.wantsCompanyEvent("order") {
		for _, o := range snap.Orders {
			id := "order:" + o.ID
			ids = append(ids, id)
			if o.ID == "" || seen[id] {
				continue
			}
			lines = append(lines, fmt.Sprintf("[company] new order %s: %d item(s), %d.%02d %s",
				tools.CleanLine(o.Reference, 40), len(o.Items), o.AmountPence/100, o.AmountPence%100, tools.CleanLine(o.Currency, 8)))
		}
	}
	return lines, ids
}

// handleRoleCompanySnapshot prompts the role about each new company item it
// listed. It runs on the mailbox.
func (h *HumanoidActor) handleRoleCompanySnapshot(snap msg.CompanySnapshot) {
	if !h.wantsCompanyEvent("enquiry") && !h.wantsCompanyEvent("order") {
		return
	}
	set := h.companySeenSet()
	partial := snap.Link.LastError != ""
	if !set.base && partial {
		// A list that failed to load is empty here; a baseline from it would
		// prompt every existing item as new on the next complete snapshot.
		slog.Info("role: company baseline waits for a complete snapshot", "role", h.name)
		return
	}
	lines, ids := h.companyEventLines(snap, set.seen)
	current := make(map[string]bool, len(ids))
	for _, id := range ids {
		current[id] = true
		if !set.seen[id] {
			set.seen[id] = true
			set.order = append(set.order, id)
		}
	}
	if !partial {
		// Only a complete snapshot says which ids are no longer listed.
		before := len(set.order)
		set.order = trimCompanySeen(set.order, current)
		if len(set.order) < before {
			set.seen = make(map[string]bool, len(set.order))
			for _, id := range set.order {
				set.seen[id] = true
			}
		}
	}
	h.saveCompanySeen(set.order)
	if !set.base {
		set.base = true
		slog.Info("role: company baseline taken", "role", h.name, "items", len(ids))
		return
	}
	more := 0
	if len(lines) > roleCompanyPromptsMax {
		more = len(lines) - roleCompanyPromptsMax
		lines = lines[:roleCompanyPromptsMax]
	}
	if more > 0 {
		lines = append(lines, fmt.Sprintf("[company] and %d more new items", more))
	}
	for _, l := range lines {
		h.rolePromptSelf(l)
	}
}

// rolePromptSelf prompts this role through the registry, as a hand-off does,
// so the registry's policy and running checks apply.
func (h *HumanoidActor) rolePromptSelf(text string) {
	if h.handoffSend == nil {
		slog.Warn("role: company event not delivered: no registry", "role", h.name)
		return
	}
	if err := h.handoffSend(&msg.MsgHumanoidPrompt{HumanoidName: h.name, Prompt: text}); err != nil {
		slog.Warn("role: company event not delivered", "role", h.name, "err", err)
	}
}

// fetchCompany reads the session's company snapshot from the CompanyActor.
func (h *HumanoidActor) fetchCompany(ctx context.Context) (msg.CompanySnapshot, error) {
	if h.companyFetch != nil {
		return h.companyFetch(ctx)
	}
	if h.pub == nil {
		return msg.CompanySnapshot{}, fmt.Errorf("no session bus")
	}
	timeout := roleCompanyQueryTimeout
	if dl, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(dl))
	}
	res, err := h.pub.Request(msg.CompanyQuerySubject(), &msg.MsgCompanyQuery{}, timeout)
	if err != nil {
		return msg.CompanySnapshot{}, fmt.Errorf("the session's company did not answer: %w", err)
	}
	r, ok := res.(*msg.MsgCompanySnapshot)
	if !ok {
		return msg.CompanySnapshot{}, fmt.Errorf("unexpected company answer %T", res)
	}
	return r.Snapshot, nil
}

// watchCompany subscribes the role to company snapshots (one exact subject)
// when it listed company events. The bridge delivers them to the mailbox.
func (h *HumanoidActor) watchCompany() {
	if !h.wantsCompanyEvent("enquiry") && !h.wantsCompanyEvent("order") {
		return
	}
	if h.br == nil {
		return
	}
	if err := h.br.AddSubject(msg.CompanySnapshotSubject()); err != nil {
		slog.Warn("role: company events not watched", "role", h.name, "err", err)
	}
}
