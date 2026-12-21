// SPDX-License-Identifier: Apache-2.0

package config

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/approvals"
	"github.com/rysh-ai/rysh-cli-code/internal/workspacecfg"
)

// WT-3 (security-lead ledger 326 ruling): a cloned repository can ship
// rysh.config.yaml and .rysh/. There is no user-level config, so the
// project's file is the whole config. Until the user trusts the workspace on
// this machine (##workspace trust), every key that runs a command or sends a
// credential without the user typing a command keeps its default. Trust is a
// record in ~/.rysh (internal/approvals) over the exact bytes of the config
// files, so a later pull that edits one untrusts the workspace again.

const (
	workspaceTrustKind = "workspace"
	workspaceTrustName = "workspace"
	// WorkspaceTrustCommand is what the user runs to trust the workspace.
	WorkspaceTrustCommand = "##workspace trust"
)

// WorkspaceTrustFiles lists the project files trust covers — config, not
// state: the config file, .rysh/policy.yaml, .rysh/agents.yaml (ACP-ANY),
// every channel plugin manifest, every humanoid SKILL.md, and
// .rysh/workspace.yaml with the setup and archive scripts it names (SC-E2,
// security-lead ledger 435 E2-1). Missing ones are left out.
func WorkspaceTrustFiles(ryshDir, configFile string) []string {
	return readTrustFiles(ryshDir, configFile).list
}

// trustFiles is every trust file as one read gave it. The hash and the preview
// are both built from these bytes, so the preview shows exactly what trust
// covers: a file swapped between two reads cannot be trusted unseen (cli-core
// TS-2 review). workspace.yaml's own bytes name the scripts.
type trustFiles struct {
	list []string
	data map[string][]byte
	err  map[string]error
	// link is the first link found at .rysh, the config file or a trust file
	// or folder under .rysh (TS-5), workspace-relative; "" when there is none.
	link string
}

// trustReadFile reads a trust file; tests count the reads.
var trustReadFile = os.ReadFile

func readTrustFiles(ryshDir, configFile string) trustFiles {
	tf := trustFiles{data: map[string][]byte{}, err: map[string]error{}}
	read := func(p string) {
		if _, done := tf.data[p]; done || tf.err[p] != nil {
			return
		}
		if b, err := trustReadFile(p); err != nil {
			tf.err[p] = err
		} else {
			tf.data[p] = b
		}
	}
	add := func(p string) {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			tf.list = append(tf.list, p)
			read(p)
		}
	}
	if configFile != "" {
		add(absOrEmpty(configFile))
	}
	add(filepath.Join(ryshDir, "policy.yaml"))
	// ACP-ANY (design 136): agents.yaml names programs ##<name> runs.
	add(filepath.Join(ryshDir, "agents.yaml"))
	ws := filepath.Join(ryshDir, "workspace.yaml")
	read(ws)
	if data, ok := tf.data[ws]; ok {
		add(ws)
		for _, s := range workspacecfg.ScriptPaths(data) {
			add(filepath.Join(filepath.Dir(ryshDir), filepath.FromSlash(s)))
		}
	} else {
		delete(tf.err, ws) // an unreadable workspace.yaml is not a trust file
	}
	for _, pat := range []string{
		filepath.Join(ryshDir, "channels", "*", "rysh.channel.toml"),
		filepath.Join(ryshDir, "humanoids", "*", "SKILL.md"),
	} {
		m, _ := filepath.Glob(pat)
		for _, p := range m {
			add(p)
		}
	}
	sort.Strings(tf.list)
	tf.link = trustLink(ryshDir, configFile, tf.list)
	return tf
}

// trustLink is TS-5 (security-lead ledger 1081): the first of .rysh, the config
// file, and each trust file under .rysh and the folders between, that is a
// link, even one that points inside the workspace. Only those entries are
// Lstat'ed, never the path above the workspace, so a workspace under a linked
// parent (macOS /tmp, /var) stays trustable. Scripts that workspace.yaml names
// are not here: rysh refuses to run a linked one (workspacecfg.CheckScript).
func trustLink(ryshDir, configFile string, list []string) string {
	root := filepath.Dir(ryshDir)
	isLink := func(p string) bool {
		fi, err := os.Lstat(p)
		return err == nil && fi.Mode()&os.ModeSymlink != 0
	}
	rel := func(p string) string {
		if r, err := filepath.Rel(root, p); err == nil && r != ".." && !strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(r)
		}
		return p
	}
	if isLink(ryshDir) {
		return rel(ryshDir)
	}
	if configFile != "" && isLink(absOrEmpty(configFile)) {
		return rel(absOrEmpty(configFile))
	}
	for _, f := range list {
		r, err := filepath.Rel(ryshDir, f)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			continue
		}
		p := ryshDir
		for _, part := range strings.Split(r, string(filepath.Separator)) {
			p = filepath.Join(p, part)
			if isLink(p) {
				return rel(p)
			}
		}
	}
	return ""
}

// linkErr is why a workspace with a link at tf.link is never trusted.
func (tf trustFiles) linkErr() error {
	return fmt.Errorf("%s is a link; rysh never trusts a workspace whose .rysh, config file or trust files are links, even to a file inside it; replace it with the real folder or file", tf.link)
}

// hash is the sha256 over each trust file's path and bytes.
func (tf trustFiles) hash() string {
	parts := make([][]byte, 0, len(tf.list))
	for _, f := range tf.list {
		data := tf.data[f]
		if tf.err[f] != nil {
			data = []byte("\x00unreadable")
		}
		parts = append(parts, append([]byte(f+"\x00"), data...))
	}
	return approvals.Hash(tf.list, parts...)
}

// loadConfig parses the config file from the bytes that were hashed.
func (tf trustFiles) loadConfig(path string) (Config, error) {
	data, ok := tf.data[path]
	if !ok {
		if err := tf.err[path]; err != nil {
			return Config{}, err
		}
		return Config{}, fmt.Errorf("%s is not a regular file", path)
	}
	return loadFromBytes(path, data, applyDefaults())
}

// workspaceTrustHash is the sha256 over each trust file's path and bytes.
func workspaceTrustHash(ryshDir, configFile string) string {
	return readTrustFiles(ryshDir, configFile).hash()
}

// WorkspaceTrust reports whether the workspace's config files are trusted as
// they are now, and why not. A brand-new workspace — no config file and no
// .rysh yet — is rysh's own: it is recorded as trusted.
func WorkspaceTrust(ryshDir, configFile string) (bool, string) {
	tf := readTrustFiles(ryshDir, configFile)
	if tf.link != "" {
		return false, tf.linkErr().Error()
	}
	hash := tf.hash()
	ok, why := approvals.Check(workspaceTrustKind, ryshDir, workspaceTrustName, hash, WorkspaceTrustCommand)
	if ok {
		return true, ""
	}
	// WT-8: a config of only comments and blank lines (the desktop app writes
	// one when it creates its default workspace) asks for nothing; with no
	// .rysh yet the workspace is still brand-new. The record covers the file
	// as it is, so a later edit untrusts it like any other.
	if configFile == "" || configSetsNothing(configFile) {
		if _, err := os.Stat(ryshDir); os.IsNotExist(err) {
			if approvals.Record(workspaceTrustKind, ryshDir, workspaceTrustName, hash) == nil {
				return true, ""
			}
		}
	}
	return false, why
}

// TrustWorkspace records the user's trust in the workspace's config files as
// they are now.
func TrustWorkspace(ryshDir, configFile string) error {
	tf := readTrustFiles(ryshDir, configFile)
	if tf.link != "" {
		return tf.linkErr()
	}
	return approvals.Record(workspaceTrustKind, ryshDir, workspaceTrustName, tf.hash())
}

// The whole-file display stops at trustShowLines lines or trustShowBytes bytes
// (LS-1, security-lead ledger 1074); past it the workspace cannot be trusted
// as it is, since nothing is trusted unseen (cli-core TS-2 review).
const (
	trustShowLines = 500
	trustShowBytes = 64 << 10
)

// errTrustTooLong is TrustWorkspaceAs's answer for a preview that was cut.
var errTrustTooLong = fmt.Errorf("a workspace file is too long to show in full (%d lines or %d KiB), so the workspace was not trusted; make it shorter and run %s again", trustShowLines, trustShowBytes>>10, WorkspaceTrustCommand)

// WorkspaceTrustPreview is what ##workspace trust shows before it records:
// the trust files, every gated key the config sets, every line of
// .rysh/workspace.yaml and of the scripts it names (TS-2), and every line in
// the other files that runs something or loosens the policy. It returns the
// hash of exactly the bytes it showed, for TrustWorkspaceAs, or "" when a file
// was too long to show in full.
func WorkspaceTrustPreview(ryshDir, configFile string) (lines []string, hash string) {
	tf := readTrustFiles(ryshDir, configFile)
	if tf.link != "" {
		// Nothing behind a link is printed, and nothing is offered for trust.
		return []string{"not trusted: " + tf.linkErr().Error()}, ""
	}
	hash = tf.hash()
	files := tf.list
	if len(files) == 0 {
		lines = append(lines, "no config files: nothing in this workspace runs a command or sends a credential")
	}
	for _, f := range files {
		lines = append(lines, "file "+f)
	}
	if configFile != "" {
		if raw, err := tf.loadConfig(absOrEmpty(configFile)); err == nil {
			def := applyDefaults()
			add := func(key string, v any, isDefault bool) {
				if !isDefault {
					lines = append(lines, fmt.Sprintf("  %s: %v", key, v))
				}
			}
			add("ui.shell", raw.DefaultShell, raw.DefaultShell == def.DefaultShell)
			add("provider.command", raw.ClaudeCommand, raw.ClaudeCommand == def.ClaudeCommand)
			add("notify.needs_you.command", raw.NotifyNeedsYou.Command, len(raw.NotifyNeedsYou.Command) == 0)
			add("notify.needs_you.webhook", raw.NotifyNeedsYou.Webhook, raw.NotifyNeedsYou.Webhook == "")
			add("notify.needs_you.push", raw.NotifyNeedsYou.Push, raw.NotifyNeedsYou.Push == "")
			add("notify.rules", raw.NotifyNeedsYou.Rules, len(raw.NotifyNeedsYou.Rules) == 0)
			add("voice.recorder_cmd", raw.Voice.RecorderCmd, raw.Voice.RecorderCmd == def.Voice.RecorderCmd)
			add("voice_control.tts_provider_name", raw.VoiceControl.TTSProviderName, raw.VoiceControl.TTSProviderName == def.VoiceControl.TTSProviderName)
			add("voice_control.cloud_audio", raw.VoiceControl.CloudAudio, !raw.VoiceControl.CloudAudio)
			add("voice_control.local_bin", raw.VoiceControl.LocalBin, raw.VoiceControl.LocalBin == "")
			add("voice_control.local_model", raw.VoiceControl.LocalModel, raw.VoiceControl.LocalModel == "")
			add("voice_control.api_key_env", raw.VoiceControl.APIKeyEnv, raw.VoiceControl.APIKeyEnv == "")
			for _, h := range raw.RemoteHosts {
				lines = append(lines, fmt.Sprintf("  remote.hosts: %+v", h))
			}
			add("web.auto_start", raw.WebAutoStart, !raw.WebAutoStart)
			add("web.ngrok", raw.WebNgrok, !raw.WebNgrok)
			add("web.ngrok_binary", raw.WebNgrokBinary, raw.WebNgrokBinary == def.WebNgrokBinary)
			add("web.ngrok_config", raw.WebNgrokConfig, raw.WebNgrokConfig == def.WebNgrokConfig)
			for d, u := range raw.Proxy.Upstreams {
				lines = append(lines, fmt.Sprintf("  proxy.upstreams.%s: %s", d, u))
			}
			for d, list := range raw.Proxy.Failover.Upstreams {
				for _, u := range list {
					lines = append(lines, fmt.Sprintf("  proxy.failover.upstreams.%s: %s", d, u.URL))
				}
			}
		} else {
			lines = append(lines, "  (the config file does not parse: "+err.Error()+")")
		}
	}
	// workspace.yaml and the setup/archive scripts it names run in every new
	// task workspace: each is shown whole, Go-quoted so control and bidi
	// characters show as escapes (TS-2, security-lead ledger 1067), but only
	// in the shape rysh runs it in, so a link out of the repository is never
	// printed (TS-4, ledger 1074).
	root := filepath.Dir(ryshDir)
	whole := map[string]bool{}
	cut := false
	show := func(rel, path string) {
		if whole[path] {
			return
		}
		whole[path] = true
		data, ok := tf.data[path]
		if !ok {
			lines = append(lines, fmt.Sprintf("  %s: not shown (it cannot be read)", rel))
			return
		}
		var more bool
		lines, more = showWholeFile(lines, rel, data)
		cut = cut || more
	}
	ws := filepath.Join(ryshDir, "workspace.yaml")
	if fi, err := os.Lstat(ws); err == nil {
		whole[ws] = true
		if !fi.Mode().IsRegular() {
			lines = append(lines, "  .rysh/workspace.yaml: not shown (it is a link or not a regular file), nor the scripts it names")
		} else if data, ok := tf.data[ws]; ok {
			whole[ws] = false
			show(".rysh/workspace.yaml", ws)
			for _, s := range workspacecfg.ScriptPaths(data) {
				p := filepath.Join(root, filepath.FromSlash(s))
				if err := workspacecfg.CheckScriptShape(root, s); err != nil {
					if !whole[p] {
						whole[p] = true
						lines = append(lines, fmt.Sprintf("  %s: not shown (%v); rysh does not run it", s, err))
					}
					continue
				}
				show(s, p)
			}
		}
	}
	// ACP-ANY: agents.yaml names the programs ##<name> runs: shown whole too.
	if ag := filepath.Join(ryshDir, "agents.yaml"); !whole[ag] {
		if _, ok := tf.data[ag]; ok {
			show(".rysh/agents.yaml", ag)
		}
	}
	// The other files: show their lines that run something or loosen policy.
	for _, f := range files {
		if f == absOrEmpty(configFile) || whole[f] {
			continue
		}
		data, ok := tf.data[f]
		if !ok {
			continue
		}
		if fi, err := os.Lstat(f); err != nil || !fi.Mode().IsRegular() {
			lines = append(lines, fmt.Sprintf("  %s: lines not shown (it is a link)", filepath.Base(filepath.Dir(f))+"/"+filepath.Base(f)))
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			l := strings.TrimSpace(sc.Text())
			for _, key := range []string{"exec", "sidecar_cmd", "auto_approve", "allow"} {
				if strings.HasPrefix(l, key+":") || strings.HasPrefix(l, key+" =") || strings.HasPrefix(l, key+"=") {
					lines = append(lines, fmt.Sprintf("  %s: %s", filepath.Base(filepath.Dir(f))+"/"+filepath.Base(f), l))
				}
			}
		}
	}
	if cut {
		return lines, ""
	}
	return lines, hash
}

// showWholeFile appends a file's lines, Go-quoted, up to the display cap, and
// reports whether it had to stop early.
func showWholeFile(lines []string, rel string, data []byte) ([]string, bool) {
	all := strings.Split(string(data), "\n")
	if len(all) > 0 && all[len(all)-1] == "" {
		all = all[:len(all)-1]
	}
	n, size := 0, 0
	for n < len(all) && n < trustShowLines && size+len(all[n]) <= trustShowBytes {
		size += len(all[n])
		n++
	}
	if n == len(all) {
		lines = append(lines, fmt.Sprintf("  %s (%s), every line:", rel, plural(len(all), "line")))
	} else {
		lines = append(lines, fmt.Sprintf("  %s (%s), the first %d:", rel, plural(len(all), "line"), n))
	}
	for i := 0; i < n; i++ {
		lines = append(lines, fmt.Sprintf("    %d %q", i+1, all[i]))
	}
	if n < len(all) {
		lines = append(lines, fmt.Sprintf("    %s not shown: the file is too long to show in full, so the workspace cannot be trusted as it is; read %s yourself and make it shorter", plural(len(all)-n, "more line"), rel))
		return lines, true
	}
	return lines, false
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// TrustWorkspaceAs records trust only if the config files still hash to
// shown — the state WorkspaceTrustPreview showed the user. A preview that was
// cut (shown == "") is never trusted, nor a workspace with a link (TS-5).
func TrustWorkspaceAs(ryshDir, configFile, shown string) error {
	tf := readTrustFiles(ryshDir, configFile)
	if tf.link != "" {
		return tf.linkErr()
	}
	if shown == "" {
		return errTrustTooLong
	}
	if tf.hash() != shown {
		return fmt.Errorf("the config files changed since they were shown; review them again (%s)", WorkspaceTrustCommand)
	}
	return approvals.Record(workspaceTrustKind, ryshDir, workspaceTrustName, shown)
}

// configBesideRyshDir is the workspace config that goes with ryshDir:
// <workspace>/rysh.config.yaml, else <ryshDir>/rysh.config.yaml, else "".
func configBesideRyshDir(ryshDir string) string {
	if ryshDir == "" {
		return ""
	}
	for _, p := range []string{
		filepath.Join(filepath.Dir(ryshDir), "rysh.config.yaml"),
		filepath.Join(ryshDir, "rysh.config.yaml"),
	} {
		if isRegularFile(p) {
			return p
		}
	}
	return ""
}

// KeepTrustAcrossOwnWrite is called before rysh writes one of the trust files
// itself; the func it returns, called after the write, records the new state
// as trusted — only if the workspace was trusted just before. A write never
// turns an untrusted workspace into a trusted one.
func KeepTrustAcrossOwnWrite(ryshDir, configFile string) func() {
	// WorkspaceTrust also records a brand-new workspace, so rysh's first
	// write into one (onboard, ##config load) starts it trusted.
	ok, _ := WorkspaceTrust(ryshDir, configFile)
	return func() {
		if ok {
			_ = TrustWorkspace(ryshDir, configFile)
		}
	}
}

// applyUntrusted puts back the defaults of every key that runs a command or
// sends a credential without the user typing a command.
func applyUntrusted(cfg *Config, def Config) {
	cfg.DefaultShell = def.DefaultShell
	cfg.ClaudeCommand = def.ClaudeCommand
	cfg.NotifyNeedsYou.Command = def.NotifyNeedsYou.Command
	cfg.NotifyNeedsYou.Webhook = def.NotifyNeedsYou.Webhook
	cfg.NotifyNeedsYou.Push = def.NotifyNeedsYou.Push
	cfg.Voice.RecorderCmd = def.Voice.RecorderCmd
	// VO-1 (ledger 443): an untrusted file cannot point the voice hotkey at its
	// own binary or model, turn on cloud upload, or choose the provider/key.
	cfg.VoiceControl.TTSProviderName = def.VoiceControl.TTSProviderName
	cfg.VoiceControl.CloudAudio = def.VoiceControl.CloudAudio
	cfg.VoiceControl.LocalBin = def.VoiceControl.LocalBin
	cfg.VoiceControl.LocalModel = def.VoiceControl.LocalModel
	cfg.VoiceControl.APIKeyEnv = def.VoiceControl.APIKeyEnv
	cfg.RemoteHosts = def.RemoteHosts
	cfg.WebAutoStart = def.WebAutoStart
	cfg.WebNgrok = def.WebNgrok
	cfg.WebNgrokBinary = def.WebNgrokBinary
	cfg.WebNgrokConfig = def.WebNgrokConfig
	cfg.WebNgrokDomain = def.WebNgrokDomain
	cfg.Proxy.Upstreams = def.Proxy.Upstreams
	cfg.Proxy.Failover.Upstreams = def.Proxy.Failover.Upstreams
	// The whole upstream block (ledger 368): it connects to a server and
	// sends the key at start, with no command typed. Reset BEFORE the key
	// reference is resolved, so the user's key is never read for a URL an
	// untrusted config named.
	cfg.Upstream = def.Upstream
}

// UntrustedNotice is the one line the interactive client prints at start for
// an untrusted workspace, or "".
func UntrustedNotice(cfg Config) string {
	if !cfg.WorkspaceUntrusted {
		return ""
	}
	return "rysh: this workspace's config is not trusted: " + cfg.WorkspaceTrustWhy +
		". Until then its shell, commands, hosts, proxy upstreams, notify targets, web auto-start, cron, triggers, channel plugins and policy auto-approve are off."
}

// configSetsNothing reports whether every line of the file is empty, only
// whitespace, or a '#' comment after spaces (WT8-1). Anything else — "---",
// "{}", "~", a BOM, a tab before a key — is something.
func configSetsNothing(path string) bool {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return true // no file asks for nothing (a workspace rysh is creating)
	}
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		t := strings.TrimLeft(line, " ")
		if strings.HasPrefix(t, "#") {
			continue
		}
		if strings.TrimSpace(line) != "" || strings.ContainsRune(line, '\ufeff') {
			return false
		}
	}
	return true
}
