// SPDX-License-Identifier: Apache-2.0

package actors

// FS-1 (security-lead ledger 1137): files the browse surfaces (/fs and the
// share relay's fs) never serve, whatever the pane's folder or the share's
// root. The web login holds the signing key and the devices registry the
// approved device ids: with both, a files device could mint a token for an
// approved control device. The control door's secret files, rysh's own
// named-value secret stores (SS-1, ledger 1182: policy denies them only when
// a user writes that rule) and the sandbox's always-hidden paths are refused
// for the same reason.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
)

// browseSecretMsg is the refusal's message; it names the rule, never a file.
const browseSecretMsg = "rysh login and secret files are never served"

// browseSecretDenied reports whether p (absolute, clean) is a file or folder
// the browser must refuse: a *-auth.json or *-devices.json file, anything
// under .rysh/web or named .rysh/web-*, anything under .rysh/secrets or
// .rysh/agent-secrets, the control door's secret folder, or a sandbox
// always-hidden path. Names compare without case: the macOS file
// system does not tell .RYSH/WEB-AUTH.JSON from .rysh/web-auth.json.
func browseSecretDenied(p string) bool {
	lp := strings.ToLower(filepath.ToSlash(p))
	base := lp[strings.LastIndexByte(lp, '/')+1:]
	if strings.HasSuffix(base, "-auth.json") || strings.HasSuffix(base, "-devices.json") {
		return true
	}
	parts := strings.Split(lp, "/")
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] != ".rysh" {
			continue
		}
		switch next := parts[i+1]; {
		case next == "web", strings.HasPrefix(next, "web-"), next == "secrets", next == "agent-secrets":
			return true
		}
	}
	for _, root := range browseSecretRoots() {
		if withinFold(root, p) {
			return true
		}
	}
	return false
}

// browseSecretRoots are the folders refused whole: the control door's secret
// folder and the sandbox's always-hidden paths, each as written and with its
// symlinks resolved (so /var/... and /private/var/... both match).
func browseSecretRoots() []string {
	var roots []string
	if d, err := web.ControlSecretDir(); err == nil && d != "" {
		roots = append(roots, d)
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		roots = append(roots, sandbox.SensitivePaths(home)...)
	}
	out := make([]string, 0, 2*len(roots))
	for _, r := range roots {
		r = filepath.Clean(r)
		out = append(out, r)
		if real := canonicalizeMissing(r); real != "" && real != r {
			out = append(out, real)
		}
	}
	return out
}

// canonicalizeMissing resolves p's symlinks, walking up to the nearest
// folder that exists when p itself does not.
func canonicalizeMissing(p string) string {
	rest := ""
	for cur := p; ; cur = filepath.Dir(cur) {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, rest)
		}
		if filepath.Dir(cur) == cur {
			return ""
		}
		rest = filepath.Join(filepath.Base(cur), rest)
	}
}

// withinFold is withinRoot without case.
func withinFold(root, target string) bool {
	r, t := strings.ToLower(filepath.Clean(root)), strings.ToLower(filepath.Clean(target))
	return t == r || strings.HasPrefix(t, r+string(filepath.Separator))
}
