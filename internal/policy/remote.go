// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// Remote reach (design 119): who may reach this session's web UI from another
// device, and how far. The section is optional:
//
//	remote:
//	  routes: [relay, tailscale]     # allowed routes; org ∩ project
//	  require_device_approval: true  # default on; off only from the org/user file (PL-2)
//	  max_scope: [view, control]     # org ∩ project; an approval cannot grant more
//	  lan: false                     # org AND project
//
// In design 119 S1 only require_device_approval and max_scope bind (the
// shared web door's device registry, internal/web/devices.go); routes and lan
// start binding with the routes that use them (S2 tailscale and lan, S3 relay).
// A policy that failed to load keeps approval on, opens no route and caps
// every device at view.

// The scopes a device token can carry, in the order they are shown.
var RemoteScopes = []string{"view", "control", "files", "browser", "ports", "admin"}

// remoteRoutes are the route kinds, in the order they are shown.
var remoteRoutes = []string{"relay", "tailscale", "lan"}

// RemoteSpec is the remote: section as written. Nil / empty means not set.
type RemoteSpec struct {
	Routes                []string `yaml:"routes"`
	RequireDeviceApproval *bool    `yaml:"require_device_approval"`
	MaxScope              []string `yaml:"max_scope"`
	LAN                   *bool    `yaml:"lan"`
	set                   bool
	routesSet, scopeSet   bool
}

// RemoteRules is the resolved remote-reach policy.
type RemoteRules struct {
	Routes                []string
	RequireDeviceApproval bool
	MaxScope              []string
	LAN                   bool
	// Reason is set when the rules are the narrowest because the policy
	// failed to load.
	Reason string
}

func parseRemote(node *yaml.Node) (RemoteSpec, error) {
	var spec RemoteSpec
	if node == nil || node.Kind == 0 {
		return spec, nil
	}
	if node.Kind != yaml.MappingNode {
		return spec, errors.New("remote: must be a mapping with routes, require_device_approval, max_scope and lan")
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return spec, fmt.Errorf("remote: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&spec); err != nil {
		return RemoteSpec{}, fmt.Errorf("remote: %w", err)
	}
	for _, r := range spec.Routes {
		if !contains(remoteRoutes, r) {
			return RemoteSpec{}, fmt.Errorf("remote.routes: %q is not one of %s", r, strings.Join(remoteRoutes, ", "))
		}
	}
	for _, s := range spec.MaxScope {
		if !contains(RemoteScopes, s) {
			return RemoteSpec{}, fmt.Errorf("remote.max_scope: %q is not one of %s", s, strings.Join(RemoteScopes, ", "))
		}
	}
	for _, k := range pairs(node) {
		switch k {
		case "routes":
			spec.routesSet = true
		case "max_scope":
			spec.scopeSet = true
		}
	}
	spec.set = true
	return spec, nil
}

// RemoteRules resolves the remote-reach policy, strictest wins between the
// project file and the org file.
func (p *Policy) RemoteRules() RemoteRules {
	r := RemoteRules{
		Routes:                []string{"relay", "tailscale"},
		RequireDeviceApproval: true,
		MaxScope:              append([]string(nil), RemoteScopes...),
	}
	if p == nil {
		return r
	}
	if p.Err != nil {
		return RemoteRules{RequireDeviceApproval: true, MaxScope: []string{"view"}, Routes: []string{},
			Reason: "the policy failed to load (fail-closed); fix it and run ##policy reload"}
	}
	for _, s := range []RemoteSpec{p.Remote, p.OrgRemote} {
		if s.routesSet {
			r.Routes = intersect(r.Routes, s.Routes, remoteRoutes)
		}
		if s.scopeSet {
			r.MaxScope = intersect(r.MaxScope, s.MaxScope, RemoteScopes)
		}
	}
	// PL-2: only the org or user file can turn device approval off; a
	// project file (a cloned repo's .rysh/policy.yaml) can only turn it on.
	if v := p.OrgRemote.RequireDeviceApproval; v != nil {
		r.RequireDeviceApproval = *v
	}
	if v := p.Remote.RequireDeviceApproval; v != nil && *v {
		r.RequireDeviceApproval = true
	}
	// lan needs a yes from every file that has a remote: section, and at least one.
	lan, lanSaid := true, false
	for _, s := range []RemoteSpec{p.Remote, p.OrgRemote} {
		if s.LAN != nil {
			lanSaid = true
			lan = lan && *s.LAN
		} else if s.set {
			lan = false
		}
	}
	r.LAN = lanSaid && lan
	return r
}

// intersect keeps the members of a that are also in b, in order's order.
func intersect(a, b, order []string) []string {
	out := []string{}
	for _, x := range order {
		if contains(a, x) && contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func (p *Policy) remoteSummary() string {
	if !p.Remote.set && !p.OrgRemote.set {
		return ""
	}
	r := p.RemoteRules()
	return fmt.Sprintf("  remote:        routes=%s require_device_approval=%v max_scope=%s lan=%v\n",
		strings.Join(r.Routes, ","), r.RequireDeviceApproval, strings.Join(r.MaxScope, ","), r.LAN)
}
