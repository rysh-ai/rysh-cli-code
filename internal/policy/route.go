// SPDX-License-Identifier: Apache-2.0

package policy

// approval.route (APPROVE-ROUTE, sprint 0.2.35): when an approval request
// goes to the team, the code owners of the paths it touches are asked first;
// after a wait set by the request's risk, the backup group is asked as well.
// Who may answer does not change: that is the server's rule.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	// DefaultRouteHighAfter is how long the owners of a high-risk request
	// have before the backup group is asked.
	DefaultRouteHighAfter = 15 * time.Minute
	// DefaultRouteNormalAfter is the same for a normal request.
	DefaultRouteNormalAfter = 60 * time.Minute
	// maxRouteAfter bounds a wait: a team approval lives at most 24 h.
	maxRouteAfter = 24 * time.Hour
)

// routeGroup is a backup group name: plain, so it cannot carry markup into a
// chat message.
var routeGroup = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ApprovalRoute is the approval.route block. A zero wait is the default.
type ApprovalRoute struct {
	Backup      string
	HighAfter   time.Duration
	NormalAfter time.Duration
}

// After is how long the owners have before the backup group is asked.
func (r ApprovalRoute) After(high bool) time.Duration {
	if high {
		if r.HighAfter > 0 {
			return r.HighAfter
		}
		return DefaultRouteHighAfter
	}
	if r.NormalAfter > 0 {
		return r.NormalAfter
	}
	return DefaultRouteNormalAfter
}

// parseRoute decodes approval.route strictly; a value the gate cannot use is
// an error, so the file fails closed.
func parseRoute(node *yaml.Node) (ApprovalRoute, error) {
	var r ApprovalRoute
	if node == nil || node.Kind == 0 {
		return r, nil
	}
	if node.Kind != yaml.MappingNode {
		return r, errors.New("approval.route: must be a mapping (backup, high_after, normal_after)")
	}
	raw, err := yaml.Marshal(node)
	if err != nil {
		return r, fmt.Errorf("approval.route: %w", err)
	}
	var y struct {
		Backup      string `yaml:"backup"`
		HighAfter   string `yaml:"high_after"`
		NormalAfter string `yaml:"normal_after"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&y); err != nil && !errors.Is(err, io.EOF) {
		return r, fmt.Errorf("approval.route: %w", err)
	}
	if y.Backup != "" && !routeGroup.MatchString(y.Backup) {
		return r, fmt.Errorf("approval.route.backup: %q is not a group name (letters, digits, . _ -)", y.Backup)
	}
	r.Backup = y.Backup
	for _, w := range []struct {
		name string
		in   string
		out  *time.Duration
	}{{"high_after", y.HighAfter, &r.HighAfter}, {"normal_after", y.NormalAfter, &r.NormalAfter}} {
		if w.in == "" {
			continue
		}
		d, err := time.ParseDuration(w.in)
		if err != nil || d <= 0 || d > maxRouteAfter {
			return ApprovalRoute{}, fmt.Errorf("approval.route.%s: %q must be a duration above 0 and at most 24h", w.name, w.in)
		}
		*w.out = d
	}
	return r, nil
}

// mergeRoute: the org's backup group stands when it names one; each wait is
// the shorter of the two.
func mergeRoute(org, project ApprovalRoute) ApprovalRoute {
	m := ApprovalRoute{Backup: project.Backup}
	if org.Backup != "" {
		m.Backup = org.Backup
	}
	m.HighAfter = min(org.After(true), project.After(true))
	m.NormalAfter = min(org.After(false), project.After(false))
	return m
}
