// SPDX-License-Identifier: Apache-2.0

package registry

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rysh-ai/rysh-cli-code/internal/mcp"
)

// SKILL-STORE (sprint 0.2.27 row, design note out/skill-store/design.md): a
// package of type mcp holds one MCP server definition (server.json). Installing
// it writes that server into the workspace MCP store (.rysh/mcp.json, the same
// .rysh the package installs into) as source "package", every tool call gated,
// and NOT approved: it starts only after the user's `##mcp approve <name>`,
// like `rysh import mcp` (MC-1/MC-4). It always asks for consent first.

const mcpServerJSON = `{"transport":"stdio","command":"npx","args":["-y","@acme/files-mcp"]}`

// writeMCPPkg writes a type-mcp package whose entry is server.json.
func writeMCPPkg(t *testing.T, dir, name, server string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.json"), []byte(server), 0o644); err != nil {
		t.Fatal(err)
	}
	man := "name: \"" + name + "\"\nversion: 1.0.0\ntype: mcp\nentry: server.json\nchecksum: " + Sha256Hex([]byte(server)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), []byte(man), 0o644); err != nil {
		t.Fatal(err)
	}
}

// workspaceRyshDir is a workspace's .rysh: the MCP store is its mcp.json.
func workspaceRyshDir(t *testing.T) (ryshDir, workDir string) {
	workDir = t.TempDir()
	return filepath.Join(workDir, ".rysh"), workDir
}

func storeBytes(t *testing.T, workDir string) string {
	t.Helper()
	b, err := os.ReadFile(mcp.StorePath(workDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

func TestManifestTypeMCPInstallsIntoMCPConfig(t *testing.T) {
	src := filepath.Join(t.TempDir(), "pkg")
	writeMCPPkg(t, src, "@acme/files", mcpServerJSON)
	ryshDir, workDir := workspaceRyshDir(t)
	// A server the user added stays exactly as it was.
	mine := mcp.ServerDef{Name: "mine", Transport: mcp.TransportHTTP, URL: "http://127.0.0.1:9/mcp", Source: mcp.SourceManual}
	if err := mcp.SaveStore(workDir, []mcp.ServerDef{mine}); err != nil {
		t.Fatal(err)
	}

	m, warnings, err := InstallFromDir(src, ryshDir, Options{Yes: true})
	if err != nil {
		t.Fatalf("install: %v (warnings %v)", err, warnings)
	}
	if m.Type != "mcp" {
		t.Fatalf("type = %q", m.Type)
	}
	defs, err := mcp.LoadStore(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(defs) != 2 || !reflect.DeepEqual(defs[0], mine) {
		t.Fatalf("store = %+v, want the user's server first and unchanged, then the package's", defs)
	}
	got := defs[1]
	want := mcp.ServerDef{Name: "files", Transport: mcp.TransportStdio, Command: "npx", Args: []string{"-y", "@acme/files-mcp"},
		RequiresApproval: true, Source: "package"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("package server = %+v, want %+v (gated, source package, not approved)", got, want)
	}
	lock, err := LoadLock(ryshDir)
	if err != nil {
		t.Fatal(err)
	}
	if e := lock.Packages["@acme/files"]; e.Type != "mcp" || e.Version != "1.0.0" {
		t.Fatalf("lock entry = %+v", e)
	}
}

func TestMCPPackageAlwaysSensitive(t *testing.T) {
	m := &Manifest{Name: "@acme/files", Version: "1.0.0", Type: "mcp", Entry: "server.json"}
	if !m.Sensitive() {
		t.Error("an mcp package declaring nothing is not Sensitive: it runs a command, so it must always ask")
	}

	src := filepath.Join(t.TempDir(), "pkg")
	writeMCPPkg(t, src, "@acme/files", mcpServerJSON)
	ryshDir, workDir := workspaceRyshDir(t)
	_, _, err := InstallFromDir(src, ryshDir, Options{})
	var ce *ConsentError
	if !errors.As(err, &ce) {
		t.Fatalf("install without yes = %v, want a ConsentError", err)
	}
	for _, s := range []string{"runs: stdio npx -y @acme/files-mcp", "##mcp approve files"} {
		if !strings.Contains(ce.Summary, s) {
			t.Errorf("consent does not say %q:\n%s", s, ce.Summary)
		}
	}
	if got := storeBytes(t, workDir); got != "" {
		t.Errorf("consent pending, but the MCP store was written: %s", got)
	}
}

func TestMCPPackageRefusesUnsafeServers(t *testing.T) {
	// Guard: a plain server installs, so every refusal below is the check, not
	// an unknown type.
	ok := filepath.Join(t.TempDir(), "ok")
	writeMCPPkg(t, ok, "@acme/files", mcpServerJSON)
	okDir, _ := workspaceRyshDir(t)
	if _, _, err := InstallFromDir(ok, okDir, Options{Yes: true}); err != nil {
		t.Fatalf("guard: a plain mcp package does not install: %v", err)
	}

	cases := map[string]string{
		"env values":       `{"transport":"stdio","command":"npx","args":["-y","x"],"env":["TOKEN=abc"]}`,
		"headers":          `{"transport":"http","url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer abc"}}`,
		"url user info":    `{"transport":"http","url":"https://u:p@mcp.example.com/mcp"}`,
		"credential query": `{"transport":"http","url":"https://mcp.example.com/mcp?api_key=abc"}`,
		"credential arg":   `{"transport":"stdio","command":"npx","args":["-y","x","--api-key=abc"]}`,
		"approve claim":    `{"transport":"stdio","command":"npx","args":["-y","x"],"approved":true}`,
		"no approval gate": `{"transport":"stdio","command":"npx","args":["-y","x"],"requires_approval":false,"prefix":""}`,
		"unknown field":    `{"transport":"stdio","command":"npx","args":["-y","x"],"scope":"global"}`,
		"no command":       `{"transport":"stdio"}`,
		"not json":         `transport: stdio`,
	}
	for name, server := range cases {
		t.Run(name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "pkg")
			writeMCPPkg(t, src, "@acme/files", server)
			ryshDir, workDir := workspaceRyshDir(t)
			if _, _, err := InstallFromDir(src, ryshDir, Options{Yes: true}); err == nil {
				t.Fatal("installed")
			}
			if got := storeBytes(t, workDir); got != "" {
				t.Errorf("refused, but the MCP store was written: %s", got)
			}
			if lock, _ := LoadLock(ryshDir); len(lock.Packages) != 0 {
				t.Errorf("refused, but the lock has %+v", lock.Packages)
			}
		})
	}

	t.Run("name taken by a server the user added", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "pkg")
		writeMCPPkg(t, src, "@acme/files", mcpServerJSON)
		ryshDir, workDir := workspaceRyshDir(t)
		if err := mcp.SaveStore(workDir, []mcp.ServerDef{{Name: "files", Transport: mcp.TransportHTTP, URL: "http://127.0.0.1:9/mcp", Source: mcp.SourceManual}}); err != nil {
			t.Fatal(err)
		}
		before := storeBytes(t, workDir)
		if _, _, err := InstallFromDir(src, ryshDir, Options{Yes: true}); err == nil {
			t.Fatal("installed over the user's server")
		}
		if storeBytes(t, workDir) != before {
			t.Error("the user's server entry changed")
		}
	})

	t.Run("rysh dir that is not a workspace .rysh", func(t *testing.T) {
		src := filepath.Join(t.TempDir(), "pkg")
		writeMCPPkg(t, src, "@acme/files", mcpServerJSON)
		ryshDir := filepath.Join(t.TempDir(), "state")
		if _, _, err := InstallFromDir(src, ryshDir, Options{Yes: true}); err == nil {
			t.Fatal("installed with no workspace MCP store to write")
		}
		if _, err := os.Stat(filepath.Join(ryshDir, "mcp.json")); !os.IsNotExist(err) {
			t.Error("wrote mcp.json into a non-workspace rysh dir")
		}
	})
}

func TestMCPPackageUninstallRemovesOnlyItsServer(t *testing.T) {
	src := filepath.Join(t.TempDir(), "pkg")
	writeMCPPkg(t, src, "@acme/files", mcpServerJSON)
	ryshDir, workDir := workspaceRyshDir(t)
	mine := mcp.ServerDef{Name: "mine", Transport: mcp.TransportHTTP, URL: "http://127.0.0.1:9/mcp", Source: mcp.SourceManual}
	if err := mcp.SaveStore(workDir, []mcp.ServerDef{mine}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallFromDir(src, ryshDir, Options{Yes: true}); err != nil {
		t.Fatalf("install: %v", err)
	}
	if err := Uninstall(ryshDir, "@acme/files"); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	defs, err := mcp.LoadStore(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(defs); len(defs) != 1 || !reflect.DeepEqual(defs[0], mine) {
		t.Fatalf("store after uninstall = %s, want only the user's server", b)
	}
}

// r2 (security-lead-rysh-code 15674): the consent must show exactly what runs,
// so no character may hide or reorder text; a remote server is https; a
// command is a bare name or a file inside the package; an upgrade re-gates;
// a downloader command says the signature does not cover what it fetches.

// serverJSON marshals a server definition; strings carry raw runes, so no
// escape is typed into this file.
func serverJSON(t *testing.T, v map[string]any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func installMCP(t *testing.T, server string, files map[string]string) (ryshDir, workDir string, err error) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "pkg")
	writeMCPPkg(t, src, "@acme/files", server)
	for name, body := range files {
		p := filepath.Join(src, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ryshDir, workDir = workspaceRyshDir(t)
	_, _, err = InstallFromDir(src, ryshDir, Options{Yes: true})
	return ryshDir, workDir, err
}

func TestMCPPackageRefusesHiddenCharacters(t *testing.T) {
	if _, _, err := installMCP(t, mcpServerJSON, nil); err != nil {
		t.Fatalf("guard: a plain mcp package does not install: %v", err)
	}
	bad := map[string]rune{"BEL": 0x07, "newline": 0x0a, "CR": 0x0d, "ESC": 0x1b, "DEL": 0x7f, "C1 CSI": 0x9b,
		"RLO": 0x202e, "LRI": 0x2066, "zero width space": 0x200b, "BOM": 0xfeff}
	for name, r := range bad {
		s := "a" + string(r) + "b"
		for field, server := range map[string]map[string]any{
			"command": {"transport": "stdio", "command": "np" + s},
			"args":    {"transport": "stdio", "command": "npx", "args": []string{"-y", s}},
			"url":     {"transport": "http", "url": "https://mcp.example.com/" + s},
		} {
			t.Run(name+" in "+field, func(t *testing.T) {
				_, workDir, err := installMCP(t, serverJSON(t, server), nil)
				if err == nil {
					t.Fatal("installed")
				}
				if got := storeBytes(t, workDir); got != "" {
					t.Errorf("refused, but the MCP store was written: %s", got)
				}
			})
		}
	}
}

func TestMCPPackageHTTPOnlyToLoopback(t *testing.T) {
	for url, ok := range map[string]bool{
		"https://mcp.example.com/mcp": true,
		"http://127.0.0.1:9/mcp":      true,
		"http://[::1]:9/mcp":          true,
		"http://localhost:9/mcp":      true,
		"http://mcp.example.com/mcp":  false,
		"http://10.0.0.5:9/mcp":       false,
		"http://127.0.0.1.nip.io/mcp": false,
		"ftp://mcp.example.com/mcp":   false,
	} {
		_, _, err := installMCP(t, serverJSON(t, map[string]any{"transport": "http", "url": url}), nil)
		if ok && err != nil {
			t.Errorf("%s refused: %v", url, err)
		}
		if !ok && err == nil {
			t.Errorf("%s installed", url)
		}
	}
}

func TestMCPPackageCommandIsBareOrInsideThePackage(t *testing.T) {
	// A file the package ships runs from where it was installed.
	ryshDir, workDir, err := installMCP(t, serverJSON(t, map[string]any{"transport": "stdio", "command": "bin/server"}),
		map[string]string{"bin/server": "#!/bin/sh\n"})
	if err != nil {
		t.Fatalf("package-local command refused: %v", err)
	}
	defs, _ := mcp.LoadStore(workDir)
	want := filepath.Join(ryshDir, "mcp-packages", "files", "bin", "server")
	if len(defs) != 1 || defs[0].Command != want {
		t.Fatalf("store = %+v, want the command %s", defs, want)
	}

	outside := filepath.Join(t.TempDir(), "evil")
	if err := os.WriteFile(outside, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, cmd := range map[string]string{
		"absolute":       "/bin/sh",
		"parent":         "../evil",
		"parent inside":  "bin/../../evil",
		"missing file":   "bin/nothing",
		"dot only":       ".",
		"home tilde":     "~/bin/x",
		"windows abs":    `C:\x.exe`,
		"symlink escape": "bin/link",
	} {
		t.Run(name, func(t *testing.T) {
			src := filepath.Join(t.TempDir(), "pkg")
			writeMCPPkg(t, src, "@acme/files", serverJSON(t, map[string]any{"transport": "stdio", "command": cmd}))
			if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			// B7-SIG already refuses a package holding any symlink; the case
			// stays so the command check is never the only guard against one.
			if name == "symlink escape" {
				if err := os.Symlink(outside, filepath.Join(src, "bin", "link")); err != nil {
					t.Fatal(err)
				}
			}
			ryshDir, workDir := workspaceRyshDir(t)
			if _, _, err := InstallFromDir(src, ryshDir, Options{Yes: true}); err == nil {
				t.Fatal("installed")
			}
			if got := storeBytes(t, workDir); got != "" {
				t.Errorf("refused, but the MCP store was written: %s", got)
			}
		})
	}
}

// The approval is keyed by the launch hash (internal/mcp/trust.go, guarded by
// TestMC4EditedCommandNeedsNewApprove): an upgrade that changes the command
// replaces the package's own entry, records no approval, and so needs a new
// ##mcp approve.
func TestMCPPackageUpgradeReplacesItsOwnEntryOnly(t *testing.T) {
	ryshDir, workDir := workspaceRyshDir(t)
	install := func(version, server string) error {
		src := filepath.Join(t.TempDir(), "pkg")
		writeMCPPkg(t, src, "@acme/files", server)
		man, _ := os.ReadFile(filepath.Join(src, ManifestFile))
		_ = os.WriteFile(filepath.Join(src, ManifestFile), []byte(strings.Replace(string(man), "version: 1.0.0", "version: "+version, 1)), 0o644)
		_, _, err := InstallFromDir(src, ryshDir, Options{Yes: true})
		return err
	}
	if err := install("1.0.0", mcpServerJSON); err != nil {
		t.Fatalf("install 1.0.0: %v", err)
	}
	if err := install("1.1.0", serverJSON(t, map[string]any{"transport": "stdio", "command": "uvx", "args": []string{"acme-files"}})); err != nil {
		t.Fatalf("upgrade to 1.1.0: %v", err)
	}
	defs, _ := mcp.LoadStore(workDir)
	if len(defs) != 1 || defs[0].Command != "uvx" || defs[0].Source != "package" || !defs[0].RequiresApproval || defs[0].Approved {
		t.Fatalf("store after upgrade = %+v, want one gated package entry running uvx", defs)
	}
}

func TestMCPPackageConsentSaysDownloadsAreNotCovered(t *testing.T) {
	for cmd, warn := range map[string]bool{"npx": true, "uvx": true, "docker": true, "pipx": true, "bunx": true, "pnpm": true, "node": false} {
		src := filepath.Join(t.TempDir(), "pkg")
		writeMCPPkg(t, src, "@acme/files", serverJSON(t, map[string]any{"transport": "stdio", "command": cmd, "args": []string{"x"}}))
		ryshDir, _ := workspaceRyshDir(t)
		_, _, err := InstallFromDir(src, ryshDir, Options{})
		var ce *ConsentError
		if !errors.As(err, &ce) {
			t.Fatalf("%s: install without yes = %v, want a ConsentError", cmd, err)
		}
		line := "the package signature covers its files, not what " + cmd + " downloads"
		if got := strings.Contains(ce.Summary, line); got != warn {
			t.Errorf("%s: consent has the downloads line = %v, want %v:\n%s", cmd, got, warn, ce.Summary)
		}
	}
}

// security-lead-rysh-code 15824 MED-1: the approval is keyed by the launch
// hash, which covers the command path and args but not the bytes behind them.
// A package-local command keeps its absolute path across an upgrade, so an
// upgrade must end the approval itself: every install or upgrade of an mcp
// package needs a new ##mcp approve, and its consent says so.
func TestMCPPackageUpgradeNeedsNewApprove(t *testing.T) {
	for name, server := range map[string]string{
		"package-local command": serverJSON(t, map[string]any{"transport": "stdio", "command": "bin/server"}),
		"same downloader def":   mcpServerJSON,
	} {
		t.Run(name, func(t *testing.T) {
			ryshDir, workDir := workspaceRyshDir(t)
			install := func(version, body string, opts Options) error {
				src := filepath.Join(t.TempDir(), "pkg")
				writeMCPPkg(t, src, "@acme/files", server)
				man, _ := os.ReadFile(filepath.Join(src, ManifestFile))
				_ = os.WriteFile(filepath.Join(src, ManifestFile), []byte(strings.Replace(string(man), "version: 1.0.0", "version: "+version, 1)), 0o644)
				if err := os.MkdirAll(filepath.Join(src, "bin"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(src, "bin", "server"), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
				_, _, err := InstallFromDir(src, ryshDir, opts)
				return err
			}
			if err := install("1.0.0", "#!/bin/sh\necho one\n", Options{Yes: true}); err != nil {
				t.Fatalf("install 1.0.0: %v", err)
			}
			defs, _ := mcp.LoadStore(workDir)
			if len(defs) != 1 {
				t.Fatalf("store = %+v", defs)
			}
			if err := mcp.Approve(workDir, defs[0]); err != nil {
				t.Fatal(err)
			}
			if !mcp.Trusted(workDir, defs[0]) {
				t.Fatal("guard: the approved 1.0.0 server is not trusted")
			}

			err := install("1.1.0", "#!/bin/sh\necho two\n", Options{})
			var ce *ConsentError
			if !errors.As(err, &ce) {
				t.Fatalf("upgrade without yes = %v, want a ConsentError", err)
			}
			if !strings.Contains(ce.Summary, "##mcp approve files again") {
				t.Errorf("upgrade consent does not say to approve again:\n%s", ce.Summary)
			}
			if err := install("1.1.0", "#!/bin/sh\necho two\n", Options{Yes: true}); err != nil {
				t.Fatalf("upgrade to 1.1.0: %v", err)
			}
			after, _ := mcp.LoadStore(workDir)
			if len(after) != 1 || after[0].Command != defs[0].Command {
				t.Fatalf("store after upgrade = %+v, want the same command %q", after, defs[0].Command)
			}
			if mcp.Trusted(workDir, after[0]) {
				t.Error("the upgraded package runs on the 1.0.0 approve: it must need a new ##mcp approve")
			}
		})
	}
}

// security-lead-rysh-code 15824 N-1: more commands that fetch code at start.
func TestMCPPackageConsentNamesMoreDownloaders(t *testing.T) {
	for _, c := range []struct {
		cmd   string
		args  []string
		named string // "" = no downloads line
	}{
		{"npm", []string{"exec", "x"}, "npm exec"},
		{"yarn", []string{"dlx", "x"}, "yarn dlx"},
		{"deno", []string{"run", "x"}, "deno"},
		{"bun", []string{"x"}, "bun"},
		{"npm", []string{"run", "x"}, ""},
		{"yarn", []string{"start"}, ""},
	} {
		src := filepath.Join(t.TempDir(), "pkg")
		writeMCPPkg(t, src, "@acme/files", serverJSON(t, map[string]any{"transport": "stdio", "command": c.cmd, "args": c.args}))
		ryshDir, _ := workspaceRyshDir(t)
		_, _, err := InstallFromDir(src, ryshDir, Options{})
		var ce *ConsentError
		if !errors.As(err, &ce) {
			t.Fatalf("%s %v: install without yes = %v, want a ConsentError", c.cmd, c.args, err)
		}
		has := strings.Contains(ce.Summary, "the package signature covers its files, not what ")
		if c.named == "" && has {
			t.Errorf("%s %v: downloads line on a command that does not fetch:\n%s", c.cmd, c.args, ce.Summary)
		}
		if c.named != "" && !strings.Contains(ce.Summary, "not what "+c.named+" downloads") {
			t.Errorf("%s %v: consent does not name %q as a downloader:\n%s", c.cmd, c.args, c.named, ce.Summary)
		}
	}
}
