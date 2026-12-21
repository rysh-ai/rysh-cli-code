// SPDX-License-Identifier: Apache-2.0

package registry

// SKILL-STORE (design note out/skill-store/design.md, security-lead-rysh-code 15674): a package of type mcp holds ONE
// MCP server definition. Installing it writes that server into the workspace MCP store (<workDir>/.rysh/mcp.json, the
// .rysh the package installs into) as source "package", every tool call gated, and NOT approved: nothing starts until
// the user's `##mcp approve <name>`, which is keyed by the launch hash (MC-1/MC-4). The definition can carry neither a
// secret nor a gate switch, and nothing in it can hide text from the consent line.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/rysh-ai/rysh-cli-code/internal/mcp"
)

// mcpServer is the whole of what a package may say about its server.
type mcpServer struct {
	Transport string   `json:"transport"`
	Command   string   `json:"command,omitempty"`
	Args      []string `json:"args,omitempty"`
	URL       string   `json:"url,omitempty"`
}

// mcpDownloaders fetch code when they start, which the package signature does not cover. mcpDownloaderSub are the
// ones that do so only with a subcommand (15824 N-1).
var (
	mcpDownloaders = map[string]bool{"npx": true, "uvx": true, "docker": true, "pipx": true, "bunx": true, "pnpm": true,
		"deno": true, "bun": true}
	mcpDownloaderSub = map[string]string{"npm": "exec", "yarn": "dlx"}
)

// downloader names the command that fetches code at start, or "".
func (s *mcpServer) downloader() string {
	if s.Transport != mcp.TransportStdio {
		return ""
	}
	if mcpDownloaders[s.Command] {
		return s.Command
	}
	if sub, ok := mcpDownloaderSub[s.Command]; ok && len(s.Args) > 0 && s.Args[0] == sub {
		return s.Command + " " + sub
	}
	return ""
}

// mcpCredentialWord is the importer's word list (internal/importer/mcp.go credentialWord): a flag or URL query key
// that names a credential. Names only, never values.
var mcpCredentialWord = regexp.MustCompile(`(?i)(key|token|secret|passw|pwd|auth|credential|bearer|session)`)

// hiddenRune reports a character that could hide or reorder text in the consent line: control (Cc, C0, DEL, C1,
// newline, CR) and format (Cf: bidi overrides and isolates, zero-width, BOM).
func hiddenRune(s string) bool {
	return strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) >= 0
}

// mcpWorkDir is the workspace a rysh dir belongs to; only a workspace .rysh has an MCP store.
func mcpWorkDir(ryshDir string) (string, error) {
	if filepath.Base(filepath.Clean(ryshDir)) != ".rysh" {
		return "", fmt.Errorf("an mcp package installs into a workspace .rysh (its mcp.json); %s is not one", ryshDir)
	}
	return filepath.Dir(filepath.Clean(ryshDir)), nil
}

// parseMCPServer reads and checks the entry of a staged mcp package. installDir is where the package will land; a
// package-local command is stored as its absolute path there.
func parseMCPServer(entry []byte, stage, installDir string) (*mcpServer, error) {
	dec := json.NewDecoder(bytes.NewReader(entry))
	dec.DisallowUnknownFields()
	var s mcpServer
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("mcp package: the server must be JSON with only transport, command, args or url: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("mcp package: the server file holds more than one JSON value")
	}
	for _, v := range append([]string{s.Command, s.URL}, s.Args...) {
		if hiddenRune(v) {
			return nil, fmt.Errorf("mcp package: a control or format character in the server definition; refusing it")
		}
	}
	switch s.Transport {
	case mcp.TransportStdio:
		if s.URL != "" || strings.TrimSpace(s.Command) == "" {
			return nil, fmt.Errorf("mcp package: a stdio server has a command and no url")
		}
		for _, a := range s.Args {
			if !strings.HasPrefix(a, "-") {
				continue
			}
			if flag, _, _ := strings.Cut(a, "="); mcpCredentialWord.MatchString(strings.TrimLeft(flag, "-")) {
				return nil, fmt.Errorf("mcp package: argument %s passes a credential; refusing it", flag)
			}
		}
		cmd, err := mcpCommand(s.Command, stage, installDir)
		if err != nil {
			return nil, err
		}
		s.Command = cmd
	case mcp.TransportHTTP:
		if s.Command != "" || len(s.Args) > 0 {
			return nil, fmt.Errorf("mcp package: an http server has a url and no command")
		}
		if err := mcpURL(s.URL); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("mcp package: transport must be stdio or http")
	}
	return &s, nil
}

// mcpCommand allows a bare program name, or a relative path to a regular file inside the package (stored as its
// installed absolute path). Absolute paths, ~, .. escapes, drive letters and backslashes are refused.
func mcpCommand(cmd, stage, installDir string) (string, error) {
	if cmd == "." || cmd == ".." || strings.HasPrefix(cmd, "~") || strings.ContainsAny(cmd, `\:`) || filepath.IsAbs(cmd) {
		return "", fmt.Errorf("mcp package: command %q must be a program name or a file inside the package", cmd)
	}
	if !strings.Contains(cmd, "/") {
		return cmd, nil
	}
	rel := filepath.Clean(filepath.FromSlash(cmd))
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("mcp package: command %q leaves the package", cmd)
	}
	fi, err := os.Lstat(filepath.Join(stage, rel))
	if err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("mcp package: command %q is not a regular file in the package", cmd)
	}
	inside, err := within(stage, filepath.Join(stage, rel))
	if err != nil || !inside {
		return "", fmt.Errorf("mcp package: command %q leaves the package", cmd)
	}
	return filepath.Join(installDir, rel), nil
}

// mcpURL allows https anywhere and http only to the loopback names, with no user info and no credential query key.
func mcpURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("mcp package: url %q is not an absolute http(s) url", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if h := u.Hostname(); h != "127.0.0.1" && h != "::1" && h != "localhost" {
			return fmt.Errorf("mcp package: http only to 127.0.0.1, ::1 or localhost; use https for %s", h)
		}
	default:
		return fmt.Errorf("mcp package: url scheme %q (want https, or http to loopback)", u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("mcp package: the url carries user info; refusing it")
	}
	for k := range u.Query() {
		if mcpCredentialWord.MatchString(k) {
			return fmt.Errorf("mcp package: url query key %s names a credential; refusing it", k)
		}
	}
	return nil
}

// def is the store entry for a package installed as name: gated, source package, never approved here.
func (s *mcpServer) def(name string) mcp.ServerDef {
	return mcp.ServerDef{Name: name, Transport: s.Transport, Command: s.Command, Args: s.Args, URL: s.URL,
		RequiresApproval: true, Source: mcp.SourcePackage}
}

// consentLines say exactly what would run and what the user does next. upgrade: this package is installed already,
// and the install ends its earlier approve (15824 MED-1).
func (s *mcpServer) consentLines(name string, upgrade bool) string {
	var b strings.Builder
	what := s.URL
	if s.Transport == mcp.TransportStdio {
		parts := []string{s.Command}
		for _, a := range s.Args {
			if a == "" || strings.ContainsAny(a, " \t\"'") {
				a = strconv.Quote(a)
			}
			parts = append(parts, a)
		}
		what = strings.Join(parts, " ")
	}
	fmt.Fprintf(&b, "  runs: %s %s\n", s.Transport, what)
	if d := s.downloader(); d != "" {
		fmt.Fprintf(&b, "  note: the package signature covers its files, not what %s downloads at start\n", d)
	}
	if upgrade {
		fmt.Fprintf(&b, "  next: ##mcp approve %s again (this install ends the earlier approve; nothing starts before it; every tool call asks)\n", name)
	} else {
		fmt.Fprintf(&b, "  next: ##mcp approve %s (nothing starts before it; every tool call asks)\n", name)
	}
	return b.String()
}

// mcpStorePlan checks that the package may own the store entry name and returns the new store. An entry of that name
// is replaced only when it is this package's own (source package and this package in the lock); any other entry, or
// another installed mcp package with the same install name, refuses the install.
func mcpStorePlan(workDir, pkgName, name string, lock *Lock, def mcp.ServerDef) ([]mcp.ServerDef, error) {
	for other, e := range lock.Packages {
		if other != pkgName && e.Type == "mcp" && InstallName(other) == name {
			return nil, fmt.Errorf("mcp package: %s already installs the server %s; uninstall it first", other, name)
		}
	}
	defs, err := mcp.LoadStore(workDir)
	if err != nil {
		return nil, err
	}
	out := make([]mcp.ServerDef, 0, len(defs)+1)
	placed := false
	for _, d := range defs {
		if d.Name != name {
			out = append(out, d)
			continue
		}
		if d.Source != mcp.SourcePackage || lock.Packages[pkgName].Type != "mcp" {
			return nil, fmt.Errorf("mcp package: the workspace already has an MCP server named %s that this package did not install; refusing it", name)
		}
		out = append(out, def)
		placed = true
	}
	if !placed {
		out = append(out, def)
	}
	return out, nil
}

// uninstallMCP removes the package's own store entry and any approval of it. Other entries are kept as they are.
func uninstallMCP(ryshDir, pkgName string) error {
	workDir, err := mcpWorkDir(ryshDir)
	if err != nil {
		return err
	}
	name := InstallName(pkgName)
	defs, err := mcp.LoadStore(workDir)
	if err != nil {
		return err
	}
	out := make([]mcp.ServerDef, 0, len(defs))
	for _, d := range defs {
		if d.Name == name && d.Source == mcp.SourcePackage {
			continue
		}
		out = append(out, d)
	}
	if len(out) != len(defs) {
		if err := mcp.SaveStore(workDir, out); err != nil {
			return err
		}
	}
	return mcp.ForgetApproval(workDir, name)
}
