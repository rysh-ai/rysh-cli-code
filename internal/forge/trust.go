// SPDX-License-Identifier: Apache-2.0

package forge

import "github.com/rysh-ai/rysh-cli-code/internal/approvals"

// MC-4b (security-lead ledger 324 note): an integration reads the credentials
// its definition names (credential_env, basic_*_env, auth.*_env) and sends
// them to the URL its definition or spec names, on the first tool call. The
// project's .rysh/forge/integrations.json can come with a cloned repository,
// so its "enabled" decides nothing on its own: an integration is enabled only
// when the user approved this exact definition and spec on this machine
// (##integration enable), recorded in ~/.rysh (internal/approvals).

const approvalKind = "integration"

// definitionHash covers the whole stored definition except where and whether
// it is enabled, plus the spec's bytes (whose servers decide the URL when
// base_url is empty).
func definitionHash(def Integration, spec []byte) string {
	def.Enabled, def.Scope = false, ""
	return approvals.Hash(def, spec)
}

func integrationTrusted(workDir string, def Integration, spec []byte) (bool, string) {
	return approvals.Check(approvalKind, storePath(workDir), def.Name, definitionHash(def, spec), "##integration enable "+def.Name)
}

func recordIntegrationApproval(workDir string, def Integration, spec []byte) error {
	return approvals.Record(approvalKind, storePath(workDir), def.Name, definitionHash(def, spec))
}

func forgetIntegrationApproval(workDir, name string) error {
	return approvals.Forget(approvalKind, storePath(workDir), name)
}
