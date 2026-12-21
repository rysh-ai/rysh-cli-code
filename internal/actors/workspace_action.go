// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/safegit"
)

// workspace_action.go — SC-E7. Editable repository action prompts: Review,
// Create PR, Fix errors, Resolve conflicts. Each is a file under
// <rysh dir>/actions/<name>.md, written with rysh's default the first time it
// is used and the user's to edit from then on. `##action <name> [@pane|id]`
// fills {branch} and {pane} and sends the prompt into the target agent pane
// by the same route as `##ansa prompt`. An emptied file is refused, never
// silently replaced.

var actionDefaults = map[string]string{
	"review": "Review the changes on branch {branch} against its base. List correctness bugs first, then " +
		"risky changes and missing tests, each with file:line. Do not change any file.",
	"create-pr": "Open a pull request for branch {branch}: write a short title and a body that says what " +
		"changed and why, and how it was tested. Push the branch first if it is not pushed. Do not merge.",
	"fix-errors": "Run the build and the tests for branch {branch}, fix every error they report, and run " +
		"them again until they pass. Change only what the errors need.",
	"resolve-conflicts": "Branch {branch} has merge conflicts. Resolve each one keeping both sides' intent, " +
		"build and test, and say for every file which side you kept and why.",
}

// loadActionPrompt reads the action's prompt, writing the default first if the
// file does not exist yet.
func loadActionPrompt(ryshDir, name string) (string, error) {
	def, ok := actionDefaults[name]
	if !ok {
		def, ok = reviewActionDefaults[name]
	}
	if !ok {
		return "", fmt.Errorf("unknown action %q (actions: %s)", name, strings.Join(actionNames(), ", "))
	}
	dir := filepath.Join(ryshDir, "actions")
	path := filepath.Join(dir, name+".md")
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(def+"\n"), 0o644); err != nil {
			return "", err
		}
		return def + "\n", nil
	case err != nil:
		return "", err
	case strings.TrimSpace(string(b)) == "":
		return "", fmt.Errorf("%s is empty: write the prompt back, or delete the file to get rysh's default", path)
	}
	return string(b), nil
}

func actionNames() []string {
	out := make([]string, 0, len(actionDefaults))
	for k := range actionDefaults {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// fillActionPrompt replaces {key} with vars[key].
func fillActionPrompt(text string, vars map[string]string) string {
	for k, v := range vars {
		text = strings.ReplaceAll(text, "{"+k+"}", v)
	}
	return text
}

// handleActionCommand is `##action list | path <name> | <name> [@pane|pane-id]`.
func (w *WorkspaceActor) handleActionCommand(out *strings.Builder, paneID string, args []string) error {
	usage := "usage: ##action list | ##action path <name> | ##action <name> [@pane|pane-id]"
	if len(args) == 0 {
		fmt.Fprintln(out, usage)
		return errors.New("##action: " + usage)
	}
	switch args[0] {
	case "list":
		for _, n := range actionNames() {
			fmt.Fprintf(out, "  %-18s %s\n", n, filepath.Join(w.cfg.RyshDir, "actions", n+".md"))
		}
		return nil
	case "path":
		if len(args) < 2 {
			fmt.Fprintln(out, usage)
			return errors.New("##action path: needs a name")
		}
		if _, err := loadActionPrompt(w.cfg.RyshDir, args[1]); err != nil {
			fmt.Fprintf(out, "##action: %v\n", err)
			return err
		}
		fmt.Fprintln(out, filepath.Join(w.cfg.RyshDir, "actions", args[1]+".md"))
		return nil
	}
	name := args[0]
	if _, ok := reviewActionDefaults[name]; ok {
		err := fmt.Errorf("%s is sent by ##review pr <n> to the reviewer it starts, not by ##action (##action path %s edits it)", name, name)
		fmt.Fprintf(out, "##action: %v\n", err)
		return err
	}
	target := paneID
	if len(args) > 1 {
		target = args[1]
	}
	text, err := loadActionPrompt(w.cfg.RyshDir, name)
	if err != nil {
		fmt.Fprintf(out, "##action: %v\n", err)
		return err
	}
	vars := map[string]string{"pane": strings.TrimPrefix(target, "@"), "branch": w.actionBranch(target)}
	prompt := strings.Join(strings.Fields(fillActionPrompt(text, vars)), " ")
	return w.ansaSendFromPane(out, paneID, target, msg.AnsaModePrompt, prompt)
}

// actionBranch is the git branch in the target pane's directory, or "the
// current branch" when it cannot be read.
func (w *WorkspaceActor) actionBranch(target string) string {
	id := w.resolvePaneID(strings.TrimPrefix(target, "@"))
	cwd, _ := nativeAgentCwd(w.paneSnapshotByID(id))
	if cwd == "" {
		return "the current branch"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := safegit.Command(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = cwd
	b, err := cmd.Output()
	if br := strings.TrimSpace(string(b)); err == nil && br != "" && br != "HEAD" {
		return br
	}
	return "the current branch"
}
