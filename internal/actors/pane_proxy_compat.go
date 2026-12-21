// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"log/slog"
	"path/filepath"

	"github.com/rysh-ai/rysh-cli-code/internal/proxy"
)

// Ungoverned-CLI detection wiring (design 022 §4.4).
//
// The proxy owns the observation (which panes have produced governed traffic);
// the pane owns the only thing that can see what is actually RUNNING. This file
// is the join: it resolves the foreground program's name and reports it, and it
// applies the per-CLI spawn adapters.

// proxyAdapterEnv returns the extra environment for CLIs the operator has opted
// into adapting. Nothing is returned for a CLI that base-URL injection already
// governs, or for one the operator has not opted in.
//
// The adapter environment is applied to the SHELL, so it is inherited by
// whichever agent CLI the user later runs in that pane. rysh cannot know in
// advance which one that will be, and an adapter that only took effect when the
// CLI was launched by rysh itself would miss the normal case entirely.
func (p *PaneActor) proxyAdapterEnv(base string) []string {
	if !adapterPaneName(p.id) {
		slog.Warn("proxy: pane id is not a plain name, CLIs run unadapted", "pane", p.id)
		return nil
	}
	var out []string
	for _, name := range proxy.KnownCLIs() {
		if !p.cfg.Proxy.AdapterEnabled(name) {
			continue
		}
		prof, ok := proxy.ProfileFor(name)
		if !ok || !prof.Governable() {
			continue
		}
		dir := proxyAdapterHome(p.cfg.RyshDir, name, p.id)
		env, err := prof.AdaptSpawn(base+"/"+prof.Dialect+"/"+p.id, dir)
		if err != nil {
			// A broken adapter must not stop the pane from starting. The CLI
			// then runs unadapted — and the detector below is what says so.
			slog.Warn("proxy: adapter failed, CLI will run unadapted",
				"cli", name, "pane", p.id, "err", err)
			continue
		}
		out = append(out, env...)
	}
	return out
}

// noteForegroundProgram tells the proxy which program the pane is running, so a
// known agent CLI that never produces governed traffic can be reported.
//
// pgid is the PTY's foreground process group, which doubles as the group
// leader's pid. A pgid at or below the shell's own means the shell is in front
// and there is nothing to watch.
func (p *PaneActor) noteForegroundProgram(pgid int) {
	srv := p.proxyServer()
	if srv == nil {
		return
	}
	if pgid <= 0 || (p.shellPgid > 0 && pgid == p.shellPgid) {
		srv.NoteForeground(p.id, "")
		return
	}
	srv.NoteForeground(p.id, foregroundCLI(pgid))
}

// foregroundCLI names the program a process group leader is, in the terms the
// CLI profile table uses: the allowed agent CLI it is, or (when it is none)
// the kernel's name for it, which the proxy then declines to watch (F-13).
//
// The identity comes from the process's real executable (processRealExe), the
// one attribute its launcher cannot choose. The kernel name is only the
// display fallback: for the native-installer `claude` it is the version,
// "2.1.288" (F-15).
func foregroundCLI(pid int) string {
	return identifyCLI(pid, processName(pid))
}

// unverifiedPrefix marks a kernel name that is an allowed CLI's name on a
// program not identified as that CLI (see identifyCLI).
const unverifiedPrefix = "unverified:"

// identifyCLI is foregroundCLI for a pid whose kernel name is already known.
// argv is read only for an interpreter, whose script is checked against the
// CLI's install locations; it never establishes an identity on its own.
//
// The kernel name is the launcher's choice too: a file named claude, or on
// Linux any binary exec'd through a symlink named claude, is "claude". So an
// unidentified program with an allowed CLI's name comes back
// "unverified:claude": the proxy does not watch it, `##pane list` and the
// process events do not call it claude, and the hooks bridge does not take it
// for a bridged claude (security-lead, 11-06).
func identifyCLI(pid int, comm string) string {
	_, argv := processExecArgs(pid)
	if name, ok := proxy.IdentifyCLI(processRealExe(pid), argv); ok {
		return name
	}
	if _, known := proxy.ProfileFor(comm); known {
		return unverifiedPrefix + comm
	}
	return comm
}

// emitUnproxiedWarning writes the one-shot warning for a pane whose known CLI
// has run past the grace window without a governed request.
//
// Warn-only by DEFAULT, by design. This is negative evidence: an idle CLI is
// indistinguishable from one that escaped the proxy, so blocking on it would
// punish the innocent case. `##proxy check` is the deterministic answer.
//
// Under `[proxy] strict` (or policy `proxy.strict`) the operator has said they
// would rather stop an innocent CLI than let an ungoverned one keep talking to
// a provider — design 022 §8.2's "honest v2 shape" — so the warning is followed
// by stopping the program.
//
// Both act only on an allowed CLI at its known install location, identified by
// its real executable (foregroundCLI). Strict mode is not an anti-evasion
// boundary against the user's own machine: a copy run from an unlisted
// location is unknown, so it is not watched (F-13).
func (p *PaneActor) emitUnproxiedWarning() {
	srv := p.proxyServer()
	if srv == nil {
		return
	}
	bin, ok := srv.DueWarning(p.id)
	if !ok {
		return
	}
	_ = p.pub.SendPaneRyshOutput(p.id, proxy.UnproxiedWarning(bin))
	if !srv.Strict() {
		return
	}
	_ = p.pub.SendPaneRyshOutput(p.id, proxy.StrictBlockNotice(bin))
	p.stopUngovernedProgram(bin)
}

// stopUngovernedProgram terminates the pane's foreground process group under
// strict mode.
//
// SIGTERM, not SIGKILL: an agent CLI holds a session, a scratch directory and
// often a half-written file, and rysh stopping it must not be worse for the
// user than the CLI stopping itself. A CLI that ignores SIGTERM keeps running
// and the user has been told twice why that is a problem — which is still
// better than rysh corrupting their working tree to prove a point.
//
// The signal goes to the process GROUP (-pgid), because an agent CLI is
// typically a node process with children of its own, and terminating only the
// leader would leave those children talking to the provider.
func (p *PaneActor) stopUngovernedProgram(binary string) {
	pgid := foregroundPgrp(p.ptyFile)
	if pgid <= 0 || (p.shellPgid > 0 && pgid == p.shellPgid) {
		// The program already went away, or the shell is back in front. Nothing
		// to stop, and signalling the shell's own group would kill the pane.
		slog.Info("proxy strict: nothing in the foreground to stop",
			"pane", p.id, "cli", binary, "pgid", pgid)
		return
	}
	if err := terminateProcessGroup(pgid); err != nil {
		slog.Warn("proxy strict: could not stop the ungoverned CLI",
			"pane", p.id, "cli", binary, "pgid", pgid, "err", err)
		_ = p.pub.SendPaneRyshOutput(p.id,
			"[proxy] strict: could not stop '"+binary+"': "+err.Error()+"\n")
		return
	}
	slog.Warn("proxy strict: stopped an ungoverned CLI",
		"pane", p.id, "cli", binary, "pgid", pgid)
}

// proxyServer reaches the running governance proxy. It is a process global for
// exactly the reason endpoint.go documents: one proxy per session daemon, read
// from deep in the actor hierarchy, and threading it through every constructor
// would be far more invasive than the atomic it replaces.
func (p *PaneActor) proxyServer() *proxy.Server { return proxy.Current() }

// processName resolves a pid to its executable name. The implementation is
// per-OS (pane_procname_*.go): Linux reads /proc/<pid>/comm, darwin asks the
// kernel for the process's kinfo_proc, and anything else returns "" so that
// detection degrades to silence rather than to a wrong answer.
//
// It used to be the /proc read alone, unguarded by a build tag, which meant it
// returned "" for every pid on macOS — and since an empty name clears the
// govWatch observation (noteForeground) and blanks the pane's foreground
// program, both `[proxy] strict` and `##pane list`'s "running" column were dead
// on the whole platform. See F-12.

// proxyAdapterHome is one pane's adapter home for cli, or "" (GH-1). One per
// pane: a login made in one pane's home stays out of every other pane, and
// codex's config.toml pins this pane's own proxy route (shared, it held the
// route of the pane spawned last).
func proxyAdapterHome(ryshDir, cli, paneID string) string {
	if ryshDir == "" || !adapterPaneName(paneID) {
		return ""
	}
	return filepath.Join(ryshDir, "proxy-adapters", cli, paneID)
}

// adapterPaneName reports whether a pane id is a plain file name, so it can
// name a directory without leaving proxy-adapters/<cli>.
func adapterPaneName(id string) bool {
	if id == "" || id[0] == '.' || id[0] == '-' {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// proxyAdapterLogin is why paneID's adapter cannot govern cli, or "": its home
// holds a login (GH-1), or the pane has no adapter home at all. Only called
// where [proxy] adapters names cli.
func (w *WorkspaceActor) proxyAdapterLogin(paneID, cli string) string {
	prof, ok := proxy.ProfileFor(cli)
	if !ok || !w.cfg.Proxy.AdapterEnabled(cli) {
		return ""
	}
	home := proxyAdapterHome(w.cfg.RyshDir, cli, paneID)
	if home == "" {
		return "this pane has no " + cli + " adapter home, so the rysh proxy cannot govern " + cli + " in it"
	}
	if login := prof.AdapterLogin(home); login != "" {
		return login + " is a " + cli + " login in this pane's adapter home, and it takes " + cli + " around the rysh proxy: remove it, then start ##" + cli + " again"
	}
	return ""
}

// openCodeProjectBlock is why strict refuses ##opencode in dir, or "": a
// project config file there sets a provider endpoint (OPENCODE-ADAPTER). The
// adapter's pin already ranks above it; strict also refuses to start opencode
// beside a file that tries to point it elsewhere.
func openCodeProjectBlock(dir string) string {
	file := proxy.OpenCodeProjectEndpoint(dir)
	if file == "" {
		return ""
	}
	return "proxy strict mode is on, and " + file + " sets an opencode provider endpoint (baseURL): remove it, or start ##opencode in another directory"
}
