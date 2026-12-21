// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ManagedSpec is the managed: section (SC-E8, design out/surpass-e8-design.md;
// security-lead GO ledger 441): settings an organization pushes to every
// machine from rysh.ai. Unlike every other section it SETS things (a model,
// pane environment), so it is read only from the org file — the central
// document or a local policy.org_file — and never from the project file,
// which an agent in the session can write.
type ManagedSpec struct {
	DefaultModel  string   `yaml:"default_model"`
	ModelsAllowed []string `yaml:"models_allowed"`
	Env           struct {
		Set  map[string]string `yaml:"set"`
		Deny []string          `yaml:"deny"`
	} `yaml:"env"`
	// Agents.Allowed is the agent pane kinds the workspace may start
	// (ORG-POLICY a); nil is not managed. Agents.Sandbox "required" makes
	// every agent launch sandboxed (MODE-CAP); "" is not managed.
	Agents struct {
		Allowed *[]string `yaml:"allowed"`
		Sandbox string    `yaml:"sandbox"`
	} `yaml:"agents"`
	Privacy struct {
		SNATLocked *bool  `yaml:"snat_locked"`
		Shares     string `yaml:"shares"` // on | off
		Memory     string `yaml:"memory"` // on | off
	} `yaml:"privacy"`
	present bool
}

// Managed limits.
const (
	MaxManagedEnv      = 32
	MaxManagedEnvValue = 1024
	MaxManagedEnvDeny  = 64
	MaxManagedAgents   = 64
)

// ManagedSandboxRequired is the one value managed.agents.sandbox takes.
const ManagedSandboxRequired = "required"

var (
	managedModel = regexp.MustCompile(`^[A-Za-z0-9._:/@-]{1,128}$`)
	// managedAgentKind is an agent pane kind (agentcli's Kind, acp).
	managedAgentKind = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	envNameShape     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// ManagedEnvAllowed reports whether name may be set by managed.env.set: the
// E8-1 allow-list (proxies in both cases, LANG, LC_*, TZ, ORG_*), and no ORG_
// name that reads like a credential (a secret goes through ##secret, never a
// pushed policy). agentenv applies it again at the pane, with its own
// credential filter on top (agentenv.ManagedSetAllowed).
func ManagedEnvAllowed(name string) bool {
	if !managedEnvName.MatchString(name) {
		return false
	}
	for _, w := range []string{"PASSWORD", "PASSPHRASE", "TOKEN", "KEY", "PAT", "SECRET", "CREDENTIAL", "AUTH"} {
		if strings.Contains(name, w) {
			return false
		}
	}
	return true
}

// managedEnvName is the shape E8-1 allows.
var managedEnvName = regexp.MustCompile(`^((HTTP|HTTPS|ALL|NO)_PROXY|(http|https|all|no)_proxy|LANG|TZ|LC_[A-Z]+|ORG_[A-Z0-9_]+)$`)

func parseManaged(node *yaml.Node) (ManagedSpec, error) {
	var spec ManagedSpec
	if node == nil || node.Kind == 0 {
		return spec, nil
	}
	if node.Kind != yaml.MappingNode {
		return spec, errors.New("managed: must be a mapping")
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return spec, fmt.Errorf("managed: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		return ManagedSpec{}, fmt.Errorf("managed: %w", err)
	}
	spec.present = true
	if m := spec.DefaultModel; m != "" && !managedModel.MatchString(m) {
		return ManagedSpec{}, fmt.Errorf("managed.default_model: %q is not a model name", m)
	}
	for _, m := range spec.ModelsAllowed {
		if !managedModel.MatchString(m) {
			return ManagedSpec{}, fmt.Errorf("managed.models_allowed: %q is not a model name", m)
		}
	}
	if spec.DefaultModel != "" && spec.ModelsAllowed != nil && !managedHas(spec.ModelsAllowed, spec.DefaultModel) {
		return ManagedSpec{}, fmt.Errorf("managed.default_model %q is not in managed.models_allowed", spec.DefaultModel)
	}
	if len(spec.Env.Set) > MaxManagedEnv {
		return ManagedSpec{}, fmt.Errorf("managed.env.set: at most %d names", MaxManagedEnv)
	}
	for name, v := range spec.Env.Set {
		if !ManagedEnvAllowed(name) {
			return ManagedSpec{}, fmt.Errorf("managed.env.set: %q is not allowed (proxies, LANG, LC_*, TZ and ORG_* only)", name)
		}
		if len(v) > MaxManagedEnvValue || strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return ManagedSpec{}, fmt.Errorf("managed.env.set: the value of %s must be one line of at most %d bytes", name, MaxManagedEnvValue)
		}
	}
	if len(spec.Env.Deny) > MaxManagedEnvDeny {
		return ManagedSpec{}, fmt.Errorf("managed.env.deny: at most %d names", MaxManagedEnvDeny)
	}
	for _, name := range spec.Env.Deny {
		if !envNameShape.MatchString(name) {
			return ManagedSpec{}, fmt.Errorf("managed.env.deny: %q is not an environment name", name)
		}
	}
	if a := spec.Agents.Allowed; a != nil {
		if len(*a) > MaxManagedAgents {
			return ManagedSpec{}, fmt.Errorf("managed.agents.allowed: at most %d kinds", MaxManagedAgents)
		}
		for _, k := range *a {
			if !managedAgentKind.MatchString(k) {
				return ManagedSpec{}, fmt.Errorf("managed.agents.allowed: %q is not an agent kind (claude, codex, acp, ...)", k)
			}
		}
	}
	if v := spec.Agents.Sandbox; v != "" && v != ManagedSandboxRequired {
		return ManagedSpec{}, fmt.Errorf("managed.agents.sandbox: %q is not %s", v, ManagedSandboxRequired)
	}
	for key, v := range map[string]string{"shares": spec.Privacy.Shares, "memory": spec.Privacy.Memory} {
		if v != "" && v != "on" && v != "off" {
			return ManagedSpec{}, fmt.Errorf("managed.privacy.%s: %q is not on or off", key, v)
		}
	}
	return spec, nil
}

// ManagedRules is the managed: section in force: the org file's only.
type ManagedRules struct {
	DefaultModel  string
	ModelsAllowed []string // empty: any model
	EnvSet        map[string]string
	EnvDeny       []string
	SNATLocked    bool
	SharesOff     bool
	MemoryOff     bool
	// AgentsAllowed is managed.agents.allowed: the agent pane kinds this
	// workspace may start (ORG-POLICY a). nil: not managed, any kind.
	AgentsAllowed []string
	// AgentsSandboxRequired is managed.agents.sandbox: required: no agent
	// pane starts unsandboxed in this workspace, whatever sandbox.yaml says.
	AgentsSandboxRequired bool
	// Keys are the managed key names set, sorted (for the session line and
	// ##policy: names, never values).
	Keys []string
	// ProjectIgnored is true when the project file has a managed: section,
	// which is never applied (##policy warns).
	ProjectIgnored bool
	Err            error
}

// AgentAllowed reports whether the managed policy lets a pane start agent
// kind: never when the policy did not load (fail closed), any kind when
// agents.allowed is not managed, else only a listed kind.
func (r ManagedRules) AgentAllowed(kind string) bool {
	if r.Err != nil {
		return false
	}
	if r.AgentsAllowed == nil {
		return true
	}
	return managedHas(r.AgentsAllowed, kind)
}

// Active reports whether any managed key is in force.
func (r ManagedRules) Active() bool { return len(r.Keys) > 0 }

// Summary is the key names, with the env.set names: never a value.
func (r ManagedRules) Summary() string {
	parts := make([]string, 0, len(r.Keys))
	for _, k := range r.Keys {
		if k == "env.set" {
			names := make([]string, 0, len(r.EnvSet))
			for n := range r.EnvSet {
				names = append(names, n)
			}
			sort.Strings(names)
			k += " (" + strings.Join(names, ", ") + ")"
		}
		parts = append(parts, k)
	}
	return strings.Join(parts, ", ")
}

// ManagedRules is the managed: section from the org file. A policy that
// failed to load carries Err (the caller fails closed).
func (p *Policy) ManagedRules() ManagedRules {
	var r ManagedRules
	if p == nil {
		return r
	}
	if p.Err != nil {
		r.Err = p.Err
		return r
	}
	r.ProjectIgnored = p.Managed.present
	if !p.OrgActive || !p.OrgManaged.present {
		return r
	}
	s := p.OrgManaged
	add := func(k string, set bool) {
		if set {
			r.Keys = append(r.Keys, k)
		}
	}
	r.DefaultModel = s.DefaultModel
	add("default_model", s.DefaultModel != "")
	if s.ModelsAllowed != nil {
		r.ModelsAllowed = append([]string(nil), s.ModelsAllowed...)
		sort.Strings(r.ModelsAllowed)
	}
	add("models_allowed", s.ModelsAllowed != nil)
	if len(s.Env.Set) > 0 {
		r.EnvSet = map[string]string{}
		for k, v := range s.Env.Set {
			r.EnvSet[k] = v
		}
	}
	add("env.set", len(s.Env.Set) > 0)
	if len(s.Env.Deny) > 0 {
		r.EnvDeny = append([]string(nil), s.Env.Deny...)
		sort.Strings(r.EnvDeny)
	}
	add("env.deny", len(s.Env.Deny) > 0)
	r.SNATLocked = s.Privacy.SNATLocked != nil && *s.Privacy.SNATLocked
	add("privacy.snat_locked", s.Privacy.SNATLocked != nil)
	r.SharesOff = s.Privacy.Shares == "off"
	add("privacy.shares", s.Privacy.Shares != "")
	r.MemoryOff = s.Privacy.Memory == "off"
	add("privacy.memory", s.Privacy.Memory != "")
	if a := s.Agents.Allowed; a != nil {
		r.AgentsAllowed = append([]string{}, *a...)
		sort.Strings(r.AgentsAllowed)
	}
	add("agents.allowed", s.Agents.Allowed != nil)
	r.AgentsSandboxRequired = s.Agents.Sandbox == ManagedSandboxRequired
	add("agents.sandbox", s.Agents.Sandbox != "")
	sort.Strings(r.Keys)
	return r
}

func managedHas(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
