// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// POLICY-CODE step 3: `[policy] org_repo` names a local clone of the org's
// policy repository and org_repo_sha the one commit whose policy file governs
// (org_repo_path, default policy.yaml). A branch or tag can move under a
// session; a full sha cannot, so the policy changes only when the pin does,
// and that pin is reviewed like any other config change. Nothing is fetched:
// the commit must already be in the clone. Every way the pin cannot be read
// fails closed, as a missing org_file does.

// pinnedPrefix marks an org policy source that is a pinned commit, not a
// file path; config builds it with PinnedOrgSource and LoadOrg reads it.
const pinnedPrefix = "rysh-org-repo:"

type pinnedOrg struct {
	Repo     string `json:"repo"`
	SHA      string `json:"sha"`
	Path     string `json:"path"`
	Conflict bool   `json:"conflict,omitempty"`
}

// PinnedOrgSource is the org policy source for `[policy] org_repo`: the policy
// file at path (empty: policy.yaml) at commit sha of the clone at repo.
// conflict says policy.org_file is set as well, which LoadOrg refuses.
func PinnedOrgSource(repo, sha, path string, conflict bool) string {
	b, _ := json.Marshal(pinnedOrg{Repo: repo, SHA: sha, Path: path, Conflict: conflict})
	return pinnedPrefix + string(b)
}

// fullSHA is a whole SHA-1 or SHA-256 object name.
var fullSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// pinnedReadTimeout bounds the one git read.
const pinnedReadTimeout = 10 * time.Second

// loadPinned is LoadOrg for a pinned source.
func loadPinned(src string) *Policy {
	fail := func(name string, err error) *Policy {
		p := Empty()
		p.Path, p.Err = name, err
		return p
	}
	var o pinnedOrg
	if err := json.Unmarshal([]byte(strings.TrimPrefix(src, pinnedPrefix)), &o); err != nil {
		return fail(src, fmt.Errorf("org policy source: %w", err))
	}
	rel := o.Path
	if rel == "" {
		rel = FileName
	}
	name := o.Repo + "@" + o.SHA + ":" + rel
	switch {
	case o.Conflict:
		return fail(name, fmt.Errorf("policy.org_file and policy.org_repo are both set; set one — refusing to run without a single org policy"))
	case o.Repo == "" || !filepath.IsAbs(o.Repo):
		return fail(name, fmt.Errorf("policy.org_repo %q is not an absolute path to a local clone — refusing to run without the org policy", o.Repo))
	case !fullSHA.MatchString(o.SHA):
		return fail(name, fmt.Errorf("policy.org_repo_sha %q is not a full commit sha (a branch, tag or short sha can move) — refusing to run without the org policy", o.SHA))
	case path.IsAbs(rel) || rel != path.Clean(rel) || rel == ".." || strings.HasPrefix(rel, "../") || strings.Contains(rel, `\`):
		return fail(name, fmt.Errorf("policy.org_repo_path %q is not a path inside the repository — refusing to run without the org policy", rel))
	}
	ctx, cancel := context.WithTimeout(context.Background(), pinnedReadTimeout)
	defer cancel()
	// --no-replace-objects: a replace ref in the clone must not swap the
	// pinned commit's content; ^{commit}: the sha must name a commit.
	cmd := safegit.Command(ctx, "--no-replace-objects", "-C", o.Repo, "cat-file", "blob", o.SHA+"^{commit}:"+rel)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		why := strings.TrimSpace(strings.SplitN(stderr.String(), "\n", 2)[0])
		if why == "" {
			why = err.Error()
		}
		return fail(name, fmt.Errorf("org policy %s cannot be read (is that commit in the clone?) — refusing to run without it: %s", name, why))
	}
	p, perr := parse(data, name)
	if perr != nil {
		return fail(name, fmt.Errorf("parse org policy %s: %w", name, perr))
	}
	return p
}
