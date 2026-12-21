// SPDX-License-Identifier: Apache-2.0

package autoplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
)

// SWARM (design 141): the planner seat splits one
// goal into n parts that can run at the same time, each with the repo-relative
// paths it may change, plus the merger's job. A split is checked whole before
// any task exists: exactly n parts, each complete, scopes clean and disjoint.

// Part is one independent sub-task of a swarm: what to do, how a checker can
// tell it is done, and the repo-relative paths it may change.
type Part struct {
	ID       int      `json:"id"`
	Title    string   `json:"title"`
	Do       string   `json:"do"`
	DoneWhen string   `json:"done_when"`
	Scope    []string `json:"scope"`
}

// Split is the planner's answer to a swarm: N parts and the merger's job.
type Split struct {
	Parts  []Part `json:"parts"`
	Merge  string `json:"merge"`
	GiveUp string `json:"give_up,omitempty"`
}

// TaskSink makes one board task (and its worktree) per part.
type TaskSink interface {
	Add(ctx context.Context, title, body string, scope []string) (string, error)
}

const splitShape = `{"parts":[{"id":1,"title":"<short name>","do":"<what to do>","done_when":"<how a checker can tell it is done>","scope":["<repo-relative path this part may change>"]}],"merge":"<how to combine the parts and what to test>"}  or  {"give_up":"<why>"}`

func splitPrompt(goal string, n int) string {
	return fmt.Sprintf("You are the planner. Split this goal into exactly %d parts that separate agents can do AT THE SAME TIME, "+
		"each in its own worktree. Give every part the repo-relative paths it may change; no two parts may change the same path. "+
		"Then say how a merger combines them.\nGoal:\n%s\n\nAnswer with JSON only, exactly this shape:\n%s\n", n, goal, splitShape)
}

func splitRepairPrompt(raw string, n int, err error) string {
	return fmt.Sprintf("Your last answer was not a valid split into exactly %d parts (%v). Answer again with JSON only, exactly this shape:\n%s\n\nYour last answer:\n%s\n",
		n, err, splitShape, clip(raw, 2000))
}

// ParseSplit reads a split of exactly n parts with disjoint scopes, or a
// give_up reason. Nothing in it is trusted: unknown fields are refused and
// every scope is cleaned before the overlap check.
func ParseSplit(raw string, n int) (Split, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	var sp Split
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&sp); err != nil {
		return Split{}, fmt.Errorf("not the split JSON: %w", err)
	}
	if g := strings.TrimSpace(sp.GiveUp); g != "" {
		return Split{GiveUp: g}, nil
	}
	if err := sp.check(n); err != nil {
		return Split{}, err
	}
	return sp, nil
}

// check is the whole-split rule ParseSplit and CreateTasks share. It reads the
// split and never changes it.
func (sp Split) check(n int) error {
	if n < 1 {
		return errors.New("no parts")
	}
	if len(sp.Parts) != n {
		return fmt.Errorf("%d parts, want exactly %d", len(sp.Parts), n)
	}
	if strings.TrimSpace(sp.Merge) == "" {
		return errors.New("no merge job")
	}
	type owned struct {
		path string
		part int
	}
	var seen []owned
	for i, pt := range sp.Parts {
		if strings.TrimSpace(pt.Do) == "" || strings.TrimSpace(pt.DoneWhen) == "" || len(pt.Scope) == 0 {
			return fmt.Errorf("part %d needs do, done_when and at least one scope", i+1)
		}
		for _, raw := range pt.Scope {
			p, err := cleanScope(raw)
			if err != nil {
				return fmt.Errorf("part %d scope %q: %w", i+1, raw, err)
			}
			for _, o := range seen {
				if overlaps(o.path, p) {
					return fmt.Errorf("part %d scope %q overlaps part %d scope %q", i+1, raw, o.part, o.path)
				}
			}
			seen = append(seen, owned{p, i + 1})
		}
	}
	return nil
}

// cleanScope returns the repo-relative path a scope names, or an error for an
// absolute path, a path that leaves the repo, or the whole repo.
func cleanScope(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "/") || strings.Contains(s, `\`) {
		return "", errors.New("must be a repo-relative path")
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." {
			return "", errors.New("must not leave the repo")
		}
	}
	if p := path.Clean(s); p != "." {
		return p, nil
	}
	return "", errors.New("must not be the whole repo")
}

// overlaps says whether a and b share a path: equal, or one is a directory
// prefix of the other at a segment boundary.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(b, a+"/") || strings.HasPrefix(a, b+"/")
}

// SplitGoal asks the planner seat for a split of goal into n parts, with one
// repair turn for an invalid answer.
func SplitGoal(ctx context.Context, p Planner, goal string, n int) (Split, error) {
	raw, err := p.Ask(ctx, splitPrompt(goal, n))
	if err != nil {
		return Split{}, err
	}
	sp, perr := ParseSplit(raw, n)
	if perr == nil {
		return sp, nil
	}
	raw, err = p.Ask(ctx, splitRepairPrompt(raw, n, perr))
	if err != nil {
		return Split{}, err
	}
	return ParseSplit(raw, n)
}

// CreateTasks makes one task per part, in id order, only for a valid split;
// a board error stops at once and names the part.
func CreateTasks(ctx context.Context, sink TaskSink, s Split) ([]string, error) {
	if s.GiveUp != "" {
		return nil, fmt.Errorf("planner gave up: %s", s.GiveUp)
	}
	if err := s.check(len(s.Parts)); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(s.Parts))
	for _, pt := range s.Parts {
		body := fmt.Sprintf("%s\n\nDone when: %s\nScope (change only these paths): %s", pt.Do, pt.DoneWhen, strings.Join(pt.Scope, ", "))
		id, err := sink.Add(ctx, pt.Title, body, pt.Scope)
		if err != nil {
			return ids, fmt.Errorf("part %d (%s): %w", pt.ID, pt.Title, err)
		}
		ids = append(ids, id)
	}
	return ids, nil
}
