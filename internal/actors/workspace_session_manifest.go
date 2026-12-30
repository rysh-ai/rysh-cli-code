// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/asynkron/protoactor-go/actor"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/domain"
)

// workspace_session_manifest.go — session-persist RC-4 (rr-order-193).
//
// Everything a session is — layout, given-names, pane meta, the claude each
// pane is in, ##cron — lived only in the session's JetStream KV. When that
// store answered wrong at a restart (11-12: 15 names, 14 claudes and every
// cron job), nothing could rebuild it; the founder's session was put back by
// hand from handoff files and claude transcripts.
//
// The manifest is a second copy, in a plain file under the session's rysh
// directory: written when it changes (on the minute tick), on `##rysh
// snapshot`, and before every restart or upgrade. At start it HEALS what KV
// failed to bring back — it only ever fills a gap (a pane with no name, a pane
// with no meta at all, an empty cron list), so a deliberate change is never
// undone by an older file. `##rysh restore <file>` re-applies one by hand.

const (
	manifestVersion      = 1
	manifestLatest       = "latest.json"
	manifestSnapshotKeep = 20
)

type sessionManifest struct {
	Version      int           `json:"version"`
	Session      string        `json:"session"`
	Workspace    string        `json:"workspace"`
	WrittenAt    time.Time     `json:"written_at"`
	Reason       string        `json:"reason"`
	WriterPID    int           `json:"writer_pid"`
	ActiveTabID  string        `json:"active_tab_id,omitempty"`
	ActivePaneID string        `json:"active_pane_id,omitempty"`
	Tabs         []manifestTab `json:"tabs"`
	Cron         []*cron.Job   `json:"cron"`
	CronLoaded   bool          `json:"cron_loaded"`
}

type manifestTab struct {
	ID    string         `json:"id"`
	Title string         `json:"title"`
	Lanes []manifestLane `json:"lanes"`
}

type manifestLane struct {
	ID     string          `json:"id"`
	Name   string          `json:"name,omitempty"`
	Flex   int             `json:"flex"`
	Stacks []manifestStack `json:"stacks"`
}

type manifestStack struct {
	ID      string         `json:"id"`
	RowFlex int            `json:"row_flex"`
	Panes   []manifestPane `json:"panes"`
}

type manifestPane struct {
	ID        string            `json:"id"`
	Title     string            `json:"title"`
	PaneType  string            `json:"pane_type,omitempty"`
	GivenName string            `json:"given_name,omitempty"`
	Hidden    bool              `json:"hidden,omitempty"`
	Program   string            `json:"program,omitempty"`
	Meta      map[string]string `json:"meta,omitempty"`
}

// panes returns every pane in the manifest by id.
func (m *sessionManifest) panes() map[string]manifestPane {
	out := map[string]manifestPane{}
	if m == nil {
		return out
	}
	for _, t := range m.Tabs {
		for _, l := range t.Lanes {
			for _, s := range l.Stacks {
				for _, p := range s.Panes {
					out[p.ID] = p
				}
			}
		}
	}
	return out
}

// startupManifest is the manifest read at daemon start, consulted by every
// restoring pane (newRestoredPane). One daemon is one session, so one pointer.
var startupManifest atomic.Pointer[map[string]manifestPane]

// healFromManifest fills what restore left empty in a pane from the manifest:
// the given-name when the pane has none, the meta when it has none at all.
// Values restore DID bring back are never touched. Reports whether it filled
// anything.
func (p *PaneActor) healFromManifest() bool {
	idx := startupManifest.Load()
	if idx == nil {
		return false
	}
	mp, ok := (*idx)[p.id]
	if !ok {
		return false
	}
	healed := false
	if p.givenName == "" && mp.GivenName != "" {
		p.givenName = mp.GivenName
		healed = true
	}
	if len(p.meta) == 0 && len(mp.Meta) > 0 {
		meta := withoutAttentionMeta(mp.Meta)
		p.meta = make(map[string]string, len(meta))
		for k, v := range meta {
			if ok, _ := restorableMeta(k, v); ok {
				p.meta[k] = v
			}
		}
		p.noteMetaChanged()
		healed = true
	}
	if healed {
		slog.Warn("pane: restore came back without its name or meta — filled from the session manifest", "pane", p.id)
		p.persistDurableMeta() // refused while the stored record is unread
	}
	return healed
}

// manifestDir is where this session's manifests live.
func (w *WorkspaceActor) manifestDir() string {
	base := strings.TrimSpace(w.cfg.RyshDir)
	if base == "" {
		base = filepath.Join(w.baseDir(), ".rysh")
	}
	name := w.sessionName
	// Never a path outside sessions/.
	switch {
	case name == "" || name == "." || name == "..":
		name = "_session"
	case strings.ContainsAny(name, `/\`):
		name = strings.NewReplacer("/", "_", `\`, "_").Replace(name)
	}
	return filepath.Join(base, "sessions", name, "manifest")
}

// loadStartupManifest reads latest.json before restore and publishes its pane
// index for newRestoredPane. A missing or unreadable file heals nothing.
func (w *WorkspaceActor) loadStartupManifest() {
	m, err := readManifest(filepath.Join(w.manifestDir(), manifestLatest))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("session manifest unreadable — start-up heal disabled", "err", err)
		}
		return
	}
	if m.Session != "" && m.Session != w.sessionName {
		return
	}
	w.bootManifest = m
	idx := m.panes()
	startupManifest.Store(&idx)
}

// healCronFromManifest restores the cron list from the start-up manifest when
// the stored list loaded empty but the manifest held jobs. Called once, right
// after the first successful load.
func (w *WorkspaceActor) healCronFromManifest() {
	m := w.bootManifest
	if m == nil || !m.CronLoaded || len(m.Cron) == 0 || len(w.cron.jobs) > 0 {
		return
	}
	if w.cfg.WorkspaceUntrusted { // WT-3: a shipped manifest restores no jobs
		slog.Warn("cron: not restoring jobs from the session manifest: the workspace is not trusted", "jobs", len(m.Cron))
		return
	}
	w.cron.jobs = m.Cron
	slog.Warn("cron: the stored job list came back empty — restored from the session manifest", "jobs", len(m.Cron), "written_at", m.WrittenAt)
}

func readManifest(path string) (*sessionManifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m sessionManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if m.Version != manifestVersion {
		return nil, fmt.Errorf("%s: manifest version %d, this rysh reads %d", path, m.Version, manifestVersion)
	}
	return &m, nil
}

// buildManifest captures the session as it is now. A pane whose stored state
// is still unread carries its previous manifest entry forward: its live
// identity is the blank one restore produced, and writing that would teach the
// file the same loss the store suffered.
func (w *WorkspaceActor) buildManifest(reason string) *sessionManifest {
	snap := w.collectSnapshot(true, true, "")
	prev := map[string]manifestPane{}
	if w.lastManifest != nil {
		prev = w.lastManifest.panes()
	} else if w.bootManifest != nil {
		prev = w.bootManifest.panes()
	}
	m := &sessionManifest{
		Version:      manifestVersion,
		Session:      w.sessionName,
		Workspace:    w.workspaceName,
		WrittenAt:    time.Now().UTC(),
		Reason:       reason,
		WriterPID:    os.Getpid(),
		ActiveTabID:  snap.ActiveTabID,
		ActivePaneID: snap.ActivePaneID,
	}
	for _, t := range snap.Tabs {
		if t.Partial || strings.HasPrefix(t.ID, "mirror") {
			continue
		}
		mt := manifestTab{ID: t.ID, Title: t.Title}
		for _, l := range t.Lanes {
			ml := manifestLane{ID: l.ID, Name: l.Name, Flex: l.Flex}
			for _, g := range l.PaneGroups {
				ms := manifestStack{ID: g.ID, RowFlex: g.RowFlex}
				for _, p := range g.Panes {
					ms.Panes = append(ms.Panes, manifestPaneFor(p, prev))
				}
				ml.Stacks = append(ml.Stacks, ms)
			}
			mt.Lanes = append(mt.Lanes, ml)
		}
		m.Tabs = append(m.Tabs, mt)
	}
	if w.cron != nil {
		m.CronLoaded = w.cron.loaded
		m.Cron = w.cron.jobs
		if !w.cron.loaded && w.bootManifest != nil {
			m.Cron, m.CronLoaded = w.bootManifest.Cron, w.bootManifest.CronLoaded
		}
	}
	return m
}

func manifestPaneFor(p domain.PaneSnapshot, prev map[string]manifestPane) manifestPane {
	if p.StateUnread {
		if old, ok := prev[p.ID]; ok {
			return old
		}
	}
	mp := manifestPane{ID: p.ID, Title: p.Title, PaneType: p.PaneType, GivenName: p.GivenName, Hidden: p.Hidden, Program: p.Program}
	if len(p.Meta) > 0 {
		mp.Meta = withoutAttentionMeta(p.Meta)
	}
	return mp
}

// manifestBody is the manifest without its timestamp, reason and writer — what
// decides whether anything changed since the last write.
func manifestBody(m *sessionManifest) []byte {
	c := *m
	c.WrittenAt, c.Reason, c.WriterPID = time.Time{}, "", 0
	data, _ := json.Marshal(c)
	return data
}

// writeManifestFile writes m to path atomically, owner-only.
func writeManifestFile(path string, m *sessionManifest) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".manifest-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// maybeWriteManifest rewrites latest.json when the session changed. Runs on
// the minute tick, so a crash or a reboot loses at most a minute of changes.
// Never before the start-up restore has settled: the first tick is at least
// one boundary minute after start, and unread panes carry forward anyway.
func (w *WorkspaceActor) maybeWriteManifest() {
	if !w.active || w.sessionName == "" {
		return
	}
	m := w.buildManifest("tick")
	body := manifestBody(m)
	if w.lastManifest != nil && bytes.Equal(body, w.lastManifestBody) {
		return
	}
	if err := writeManifestFile(filepath.Join(w.manifestDir(), manifestLatest), m); err != nil {
		slog.Warn("session manifest write failed", "err", err)
		return
	}
	w.lastManifest, w.lastManifestBody = m, body
}

// writeSnapshot writes a dated manifest and latest.json, keeping the newest
// manifestSnapshotKeep dated files. Returns the dated file's path.
func (w *WorkspaceActor) writeSnapshot(reason string) (string, *sessionManifest, error) {
	m := w.buildManifest(reason)
	dir := w.manifestDir()
	path := filepath.Join(dir, "snapshot-"+m.WrittenAt.Format("20060102T150405Z")+".json")
	if err := writeManifestFile(path, m); err != nil {
		return "", nil, err
	}
	if err := writeManifestFile(filepath.Join(dir, manifestLatest), m); err != nil {
		return "", nil, err
	}
	w.lastManifest, w.lastManifestBody = m, manifestBody(m)
	pruneSnapshots(dir, manifestSnapshotKeep)
	return path, m, nil
}

func pruneSnapshots(dir string, keep int) {
	files, _ := filepath.Glob(filepath.Join(dir, "snapshot-*.json"))
	sort.Strings(files) // the timestamp sorts lexically
	for len(files) > keep {
		_ = os.Remove(files[0])
		files = files[1:]
	}
}

// manifestCounts summarises a manifest for a receipt.
func manifestCounts(m *sessionManifest) (tabs, panes, named, claudes int) {
	for _, p := range m.panes() {
		panes++
		if p.GivenName != "" {
			named++
		}
		if strings.TrimSpace(p.Meta[metaClaudeSessionID]) != "" {
			claudes++
		}
	}
	return len(m.Tabs), panes, named, claudes
}

// workspaceKVFromManifest turns a manifest back into the layout document the
// workspace restores from: the same tab, lane, stack and pane ids, titles and
// weights. Each pane then restores its own state from KV by id as usual, and
// healFromManifest fills what KV no longer has.
//
// The manifest names only the workspace's active pane, so the tab, lane and
// stack holding it are pointed at it here. Left at their zero indexes, the
// rebuilt tab restores its first lane's first pane, reports that as its active
// pane (tabReadyMsg), and the workspace adopts it over the manifest's (SCALE-50
// b). An active pane the layout does not hold changes no index.
func workspaceKVFromManifest(m *sessionManifest) workspaceKV {
	st := workspaceKV{ActivePaneID: m.ActivePaneID}
	for _, t := range m.Tabs {
		tk := tabKV{ID: t.ID, Title: t.Title}
		for _, l := range t.Lanes {
			lk := laneKV{ID: l.ID, Flex: l.Flex, Name: l.Name}
			for _, s := range l.Stacks {
				if len(s.Panes) == 0 {
					continue
				}
				gk := paneGroupKV{ID: s.ID}
				for i, p := range s.Panes {
					if m.ActivePaneID != "" && p.ID == m.ActivePaneID {
						gk.ActivePane = i
						lk.ActiveGroup = len(lk.PaneGroups)
						tk.ActiveLane = len(tk.Lanes)
					}
					gk.PaneRefs = append(gk.PaneRefs, paneKV{ID: p.ID, Title: p.Title, PaneType: p.PaneType})
				}
				lk.PaneGroups = append(lk.PaneGroups, gk)
				lk.GroupRowFlex = append(lk.GroupRowFlex, s.RowFlex)
			}
			if len(lk.PaneGroups) > 0 {
				tk.Lanes = append(tk.Lanes, lk)
			}
		}
		if len(tk.Lanes) == 0 {
			continue
		}
		if t.ID == m.ActiveTabID {
			st.ActiveTab = len(st.Tabs)
		}
		st.Tabs = append(st.Tabs, tk)
	}
	return st
}

// restoreLayoutFromManifest rebuilds the layout from the start-up manifest
// when KV could not give one (absent, unreadable or empty). A session with no
// manifest — a new one — bootstraps as before.
func (w *WorkspaceActor) restoreLayoutFromManifest(ctx actor.Context, why string) bool {
	m := w.bootManifest
	if m == nil {
		return false
	}
	state := workspaceKVFromManifest(m)
	if len(state.Tabs) == 0 {
		return false
	}
	slog.Warn("workspace layout not restorable from KV — rebuilding it from the session manifest",
		"why", why, "manifest_written_at", m.WrittenAt, "tabs", len(state.Tabs))
	if !w.restoreFromState(ctx, state) {
		return false
	}
	w.persistToKV()
	return true
}
