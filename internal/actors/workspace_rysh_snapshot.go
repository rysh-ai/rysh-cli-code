// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/cron"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

// `##rysh snapshot` and `##rysh restore` — session-persist deliverable 3.
//
// A snapshot is the session manifest (workspace_session_manifest.go) written
// on demand to a dated file. A restore puts a manifest back onto the LIVE
// session: names, pane meta (with each pane's claude session), and ##cron —
// then brings back the claude of every stamped pane that sits at its shell.
// It fills gaps; --force also replaces values that differ. Panes the file
// names but the session no longer has are reported, not recreated.

// handleRyshSnapshot implements `##rysh snapshot [--reason <word>]`.
func (w *WorkspaceActor) handleRyshSnapshot(out *strings.Builder, args []string) {
	if !w.spawnRegistries {
		fmt.Fprintf(out, "\n[rysh] ##rysh snapshot runs on the session's primary workspace\n")
		w.failRysh("##rysh snapshot: not the primary workspace")
		return
	}
	reason := "snapshot"
	for i := 0; i < len(args); i++ {
		if args[i] == "--reason" && i+1 < len(args) {
			reason = args[i+1]
			i++
		}
	}
	path, m, err := w.writeSnapshot(reason)
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] snapshot failed: %v\n", err)
		w.failRysh("snapshot failed: %v", err)
		return
	}
	tabs, panes, named, claudes := manifestCounts(m)
	fmt.Fprintf(out, "\n[rysh] session snapshot written: %s\n", path)
	fmt.Fprintf(out, "  tabs %d, panes %d (named %d, with a claude session %d), cron jobs %d\n", tabs, panes, named, claudes, len(m.Cron))
	fmt.Fprintf(out, "  restore with: ##rysh restore %s\n", filepath.Base(path))
}

// restoreOptions are `##rysh restore`'s flags.
type restoreOptions struct {
	file   string
	dryRun bool
	force  bool
}

func parseRestoreArgs(args []string) (restoreOptions, error) {
	var o restoreOptions
	for _, a := range args {
		switch a {
		case "--dry-run":
			o.dryRun = true
		case "--force":
			o.force = true
		default:
			if strings.HasPrefix(a, "--") {
				return o, fmt.Errorf("unknown flag %s", a)
			}
			if o.file != "" {
				return o, fmt.Errorf("one file at a time (got %q and %q)", o.file, a)
			}
			o.file = a
		}
	}
	return o, nil
}

// restoreManifestPath resolves `latest`, a bare snapshot file name, or a path.
func (w *WorkspaceActor) restoreManifestPath(name string) string {
	switch {
	case name == "" || name == "latest":
		return filepath.Join(w.manifestDir(), manifestLatest)
	case !strings.ContainsRune(name, filepath.Separator):
		return filepath.Join(w.manifestDir(), name)
	default:
		return name
	}
}

// restorePlan is what a restore would change.
type restorePlan struct {
	names   map[string]string            // pane id → given-name
	meta    map[string]map[string]string // pane id → keys to set
	skipped []string                     // human-readable notes
	missing []manifestPane
	cron    []*cron.Job
}

// planRestore compares a manifest with the live session. live maps each live
// pane id to its given-name and meta; nameTaken reports a lane-uniqueness
// clash; haveJob reports a cron job name already present.
func planRestore(m *sessionManifest, live map[string]restoreLivePane, nameTaken func(id, name string) bool, haveJob func(string) bool, force bool) restorePlan {
	plan := restorePlan{names: map[string]string{}, meta: map[string]map[string]string{}}
	panes := m.panes()
	ids := make([]string, 0, len(panes))
	for id := range panes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		mp := panes[id]
		lp, ok := live[id]
		if !ok {
			plan.missing = append(plan.missing, mp)
			continue
		}
		if mp.GivenName != "" && (lp.givenName == "" || (force && lp.givenName != mp.GivenName)) && lp.givenName != mp.GivenName {
			if nameTaken(id, mp.GivenName) {
				plan.skipped = append(plan.skipped, fmt.Sprintf("pane %s: given-name %q is taken in its lane", shortID(id), mp.GivenName))
			} else {
				plan.names[id] = mp.GivenName
			}
		}
		for k, v := range withoutAttentionMeta(mp.Meta) {
			if ok, why := restorableMeta(k, v); !ok {
				plan.skipped = append(plan.skipped, fmt.Sprintf("pane %s: %s %s; not restored", shortID(id), k, why))
				continue
			}
			cur := lp.meta[k]
			if cur == v || (cur != "" && !force) {
				continue
			}
			if plan.meta[id] == nil {
				plan.meta[id] = map[string]string{}
			}
			plan.meta[id][k] = v
		}
	}
	for _, j := range m.Cron {
		if j != nil && !haveJob(j.Name) {
			plan.cron = append(plan.cron, j)
		}
	}
	return plan
}

// restoreLivePane is the part of a live pane a restore compares against.
type restoreLivePane struct {
	givenName string
	meta      map[string]string
}

// handleRyshRestore implements `##rysh restore [latest|<file>] [--dry-run] [--force]`.
func (w *WorkspaceActor) handleRyshRestore(out *strings.Builder, args []string) {
	if !w.spawnRegistries {
		fmt.Fprintf(out, "\n[rysh] ##rysh restore runs on the session's primary workspace\n")
		w.failRysh("##rysh restore: not the primary workspace")
		return
	}
	o, err := parseRestoreArgs(args)
	if err != nil {
		ryshWriter(out).UsageLine("##rysh restore [latest|<file>] [--dry-run] [--force]")
		w.failRyshUsage("##rysh restore: %v", err)
		return
	}
	path := w.restoreManifestPath(o.file)
	m, err := readManifest(path)
	if err != nil {
		fmt.Fprintf(out, "\n[rysh] cannot read %s: %v\n", path, err)
		w.failRysh("##rysh restore: %v", err)
		return
	}
	if m.Session != w.sessionName && !o.force {
		fmt.Fprintf(out, "\n[rysh] %s is a snapshot of session %q, not %q — add --force to apply it anyway\n", path, m.Session, w.sessionName)
		w.failRysh("##rysh restore: snapshot is for session %q", m.Session)
		return
	}

	live := map[string]restoreLivePane{}
	snap := w.collectSnapshot(true, true, "")
	for _, t := range snap.Tabs {
		for _, l := range t.Lanes {
			for _, g := range l.PaneGroups {
				for _, p := range g.Panes {
					live[p.ID] = restoreLivePane{givenName: p.GivenName, meta: p.Meta}
				}
			}
		}
	}
	nameTaken := func(id, name string) bool {
		tab := w.findPaneTab(id)
		return tab != nil && tab.actor.IsGivenNameTakenInLane(id, name)
	}
	haveJob := func(name string) bool { return w.findCronJob(name) != nil }
	plan := planRestore(m, live, nameTaken, haveJob, o.force)

	verb := "restored"
	if o.dryRun {
		verb = "would restore"
	}
	metaKeys := 0
	for _, kv := range plan.meta {
		metaKeys += len(kv)
	}
	fmt.Fprintf(out, "\n[rysh] %s from %s (written %s, reason %q)\n", verb, path, m.WrittenAt.Format("2006-01-02 15:04:05Z"), m.Reason)
	fmt.Fprintf(out, "  given-names : %d\n  pane meta   : %d keys on %d panes\n  cron jobs   : %d\n", len(plan.names), metaKeys, len(plan.meta), len(plan.cron))
	for _, s := range plan.skipped {
		fmt.Fprintf(out, "  skipped     : %s\n", s)
	}
	if len(plan.missing) > 0 {
		fmt.Fprintf(out, "  not in this session (not recreated): %d pane(s)\n", len(plan.missing))
		for i, mp := range plan.missing {
			if i == 10 {
				fmt.Fprintf(out, "    …\n")
				break
			}
			fmt.Fprintf(out, "    %s %s\n", shortID(mp.ID), firstNonEmpty(mp.GivenName, mp.Title))
		}
	}
	if o.dryRun {
		return
	}

	for id, name := range plan.names {
		_ = w.pub.Send(msg.T("pane", id, "inbox"), &msg.MsgPaneSetGivenName{Name: name})
	}
	for id, kv := range plan.meta {
		keys := make([]string, 0, len(kv))
		for k := range kv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			// restorableMeta let only valid session ids through among the
			// reserved keys; they go through the granted path (PM-3d).
			_ = sendPaneMetaAsDaemon(w.pub, id, k, kv[k])
		}
		// A pane whose claude stamp came back gets another resume pass.
		delete(w.nativeResumed, id)
	}
	if len(plan.cron) > 0 {
		if w.cron == nil || !w.cronReady(out) {
			fmt.Fprintf(out, "  cron        : not restored — the scheduler is not ready\n")
		} else {
			now := w.cronClock()
			for _, j := range plan.cron {
				if j.Enabled {
					_ = j.ComputeNext(now)
				}
				w.cron.jobs = append(w.cron.jobs, j)
			}
			w.cronPersist()
		}
	}
	if len(plan.meta) > 0 {
		w.scheduleNativeAgentResume(nativeResumeDelay, nativeResumeRetries)
		fmt.Fprintf(out, "  claudes     : panes stamped with an agent come back in a moment (resume sweep)\n")
	}
	w.persistToKV()
}
