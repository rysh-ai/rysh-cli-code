// SPDX-License-Identifier: Apache-2.0

package actors

// workspace_checkpoint.go — ##checkpoint and `rysh undo` (gap G7,
// out/gap09-design.md). The snapshots themselves live in internal/checkpoint;
// this file only resolves which work tree a pane edits and prints results.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/rysh-ai/rysh-cli-code/internal/checkpoint"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
)

const checkpointUsage = "usage: ##checkpoint [list [--json]] | save [label] | diff [n] | restore <n> [--json] [--no-tell] | undo [--json] [--no-tell] | rewind <n>\n"

// checkpointTimeout bounds one command; a snapshot of a huge tree is the slow
// case, and the actor goroutine must not wait on it forever.
const checkpointTimeout = 2 * time.Minute

// handleCheckpointCommand runs ##checkpoint for a pane, in the directory the
// pane's agent works in.
func (w *WorkspaceActor) handleCheckpointCommand(out *strings.Builder, paneID string, args []string) error {
	if strings.TrimSpace(paneID) == "" {
		fmt.Fprint(out, "checkpoint: no active pane\n")
		return errors.New("checkpoint: no active pane")
	}
	if len(args) > 0 && strings.EqualFold(strings.TrimSpace(args[0]), "rewind") {
		fg, _ := w.ansaRouterFor().tr.Probe(paneID)
		if why := rewindBlocked(fg); why != "" {
			fmt.Fprintf(out, "checkpoint: %s\n", why)
			return errors.New("checkpoint: " + why)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkpointTimeout)
	defer cancel()
	res, err := runCheckpointCommandResult(ctx, out, w.checkpointDir(paneID), paneID, args)
	if err != nil || !res.Done {
		return err
	}
	if res.NewSession != "" {
		if err := w.setPaneMetaConfirmed(paneID, metaClaudeSessionID, res.NewSession); err != nil {
			fmt.Fprintf(out, "checkpoint: the files and the conversation are rewound, but the pane did not take the new session (%v): resume it with claude --resume %s\n", err, res.NewSession)
			return err
		}
		if !res.JSON {
			return nil // the agent is not running (rewindBlocked): nothing to tell
		}
	}
	// SC-E4: keep the agent's chat consistent — tell it what was undone.
	told, why := false, ""
	snap := w.paneSnapshotByID(paneID)
	var meta map[string]string
	if snap != nil {
		meta = snap.Meta
	}
	prog, _ := w.ansaRouterFor().tr.Probe(paneID)
	if ok, reason := shouldTellAgent(meta, prog, res.NoTell); ok {
		r := w.routeThroughAnsa("", paneID, msg.AnsaModePrompt, restoreNote(res))
		told, why = r.OK, "told the agent in this pane what was undone"
		if !r.OK {
			why = "could not tell the agent: " + ansaRefusalLine(r)
		}
	} else {
		why = reason
	}
	if res.JSON {
		b, _ := json.Marshal(map[string]any{
			"restored_to": res.Restored.Label, "restored_commit": res.Restored.Commit,
			"safety_checkpoint": res.Safety.N, "files": res.Files, "agent_told": told, "agent_note": why,
		})
		out.Write(b)
		return nil
	}
	fmt.Fprintf(out, "%s\n", why)
	return nil
}

// restoreResult is what a restore or undo did (SC-E4).
type restoreResult struct {
	Done     bool
	Restored checkpoint.Checkpoint
	Safety   checkpoint.Checkpoint
	Files    []string
	NoTell   bool
	JSON     bool
	// NewSession is the claude session a rewind forked (CHECKPOINT).
	NewSession string
}

// newConversationID names a forked claude session; a test pins it.
var newConversationID = uuid.NewString

// rewindBlocked says why ##checkpoint rewind must wait for the pane's
// foreground program, or "": a running claude holds its conversation and
// would go on writing the transcript the rewind forks.
func rewindBlocked(foreground string) string {
	if strings.TrimSpace(foreground) == "" {
		return ""
	}
	return fmt.Sprintf("%s is running in this pane: quit it first (/exit), then ##checkpoint rewind again", strings.TrimSpace(foreground))
}

// claudeTranscript finds the one transcript of a claude session.
func claudeTranscript(sid string) (string, error) {
	m, err := filepath.Glob(filepath.Join(claudeProjectsDir(), "*", sid+".jsonl"))
	switch {
	case err != nil:
		return "", err
	case len(m) == 0:
		return "", fmt.Errorf("claude session %s has no transcript in the claude home", sid)
	case len(m) > 1:
		return "", fmt.Errorf("claude session %s has %d transcripts; rewind needs one", sid, len(m))
	}
	return m[0], nil
}

// checkpointJSON is one checkpoint as the web and desktop buttons read it.
type checkpointJSON struct {
	N      int    `json:"n"`
	Seq    int    `json:"seq"`
	Label  string `json:"label"`
	Time   string `json:"time"`
	Commit string `json:"commit"`
}

// restoreNote is what the pane's agent is told after a restore: rysh cannot
// rewind its conversation, so it says what moved.
func restoreNote(r restoreResult) string {
	files := strings.Join(r.Files, ", ")
	if files == "" {
		files = "(no file differed)"
	}
	return fmt.Sprintf("[rysh] Your files were put back to the checkpoint %q from %s. Edits made after it are undone in: %s. "+
		"Re-read those files before you continue; do not rely on edits you made after that point.",
		r.Restored.Label, r.Restored.Time.UTC().Format("2006-01-02 15:04 UTC"), files)
}

// shouldTellAgent: only an agent rysh started, running in the foreground, and
// not with --no-tell.
func shouldTellAgent(meta map[string]string, foreground string, noTell bool) (bool, string) {
	switch {
	case noTell:
		return false, "agent not told (--no-tell)"
	case strings.TrimSpace(meta[metaAgentNative]) == "":
		return false, "no agent rysh started in this pane: nothing told"
	case strings.TrimSpace(foreground) == "":
		return false, "the pane's agent is not running: nothing told (tell it when you restart it)"
	}
	return true, ""
}

// checkpointDir is the directory a pane's checkpoints are taken in: where its
// agent was launched (the shell may have moved since), else the shell's cwd.
func (w *WorkspaceActor) checkpointDir(paneID string) string {
	snap := w.paneSnapshotByID(paneID)
	if snap != nil {
		if d := strings.TrimSpace(snap.Meta[metaAgentCwd]); d != "" {
			return d
		}
	}
	dir, _ := nativeAgentCwd(snap)
	return dir
}

// runCheckpointCommand is the handler body, free of the actor so it is tested
// against real repositories.
func runCheckpointCommand(ctx context.Context, out *strings.Builder, dir, paneID string, args []string) error {
	_, err := runCheckpointCommandResult(ctx, out, dir, paneID, args)
	return err
}

// runCheckpointCommandResult is runCheckpointCommand that also returns what a
// restore or undo did, and takes --json / --no-tell.
func runCheckpointCommandResult(ctx context.Context, out *strings.Builder, dir, paneID string, args []string) (restoreResult, error) {
	var res restoreResult
	var rest []string
	for _, a := range args {
		switch a {
		case "--json":
			res.JSON = true
		case "--no-tell":
			res.NoTell = true
		default:
			rest = append(rest, a)
		}
	}
	args = rest
	fail := func(err error) (restoreResult, error) {
		fmt.Fprintf(out, "checkpoint: %v\n", err)
		return restoreResult{}, err
	}
	store, err := checkpoint.Open(dir, paneID)
	if err != nil {
		return fail(err)
	}
	sub := "list"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	num := func(def int) (int, error) {
		if len(args) < 2 {
			if def > 0 {
				return def, nil
			}
			return 0, errors.New(strings.TrimSuffix(checkpointUsage, "\n"))
		}
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 {
			return 0, fmt.Errorf("%s(not a checkpoint number: %q)", checkpointUsage, args[1])
		}
		return n, nil
	}
	switch sub {
	case "list", "ls":
		list, err := store.List(ctx)
		if err != nil {
			return fail(err)
		}
		if res.JSON {
			rows := make([]checkpointJSON, 0, len(list))
			for _, cp := range list {
				rows = append(rows, checkpointJSON{N: cp.N, Seq: cp.Seq, Label: cp.Label, Time: cp.Time.UTC().Format(time.RFC3339), Commit: cp.Commit})
			}
			b, _ := json.Marshal(rows)
			out.Write(b)
			return res, nil
		}
		if len(list) == 0 {
			fmt.Fprintf(out, "no checkpoints for this pane in %s\n", store.Root())
			return res, nil
		}
		fmt.Fprintf(out, "checkpoints in %s (1 = newest):\n", store.Root())
		for _, cp := range list {
			fmt.Fprintf(out, "  #%-3d %s  %s  %s\n", cp.N, cp.Time.Format("2006-01-02 15:04:05"), shortSHA(cp.Commit), cp.Label)
		}
	case "save":
		cp, created, err := store.Save(ctx, strings.Join(args[1:], " "))
		if err != nil {
			return fail(err)
		}
		if created {
			fmt.Fprintf(out, "saved checkpoint #1 %s %q\n", shortSHA(cp.Commit), cp.Label)
		} else {
			fmt.Fprintf(out, "no change since checkpoint #1 %q\n", cp.Label)
		}
	case "diff":
		n, err := num(1)
		if err != nil {
			return fail(err)
		}
		d, err := store.Diff(ctx, n)
		if err != nil {
			return fail(err)
		}
		if strings.TrimSpace(d) == "" {
			fmt.Fprintf(out, "no change since checkpoint #%d\n", n)
		} else {
			fmt.Fprintf(out, "changes since checkpoint #%d:\n%s\n", n, d)
		}
	case "restore":
		n, err := num(0)
		if err != nil {
			return fail(err)
		}
		restored, safety, err := store.Restore(ctx, n)
		if err != nil {
			return fail(err)
		}
		res.Done, res.Restored, res.Safety = true, restored, safety
		res.Files, _ = store.ChangedBetween(ctx, safety.Tree, restored.Tree)
		if !res.JSON {
			printRestored(out, restored)
		}
	case "rewind":
		// The conversation is forked first: a rewind that cannot fork the
		// conversation leaves the files as they are.
		n, err := num(0)
		if err != nil {
			return fail(err)
		}
		list, err := store.List(ctx)
		if err != nil {
			return fail(err)
		}
		if n > len(list) {
			return fail(fmt.Errorf("no checkpoint #%d (##checkpoint list)", n))
		}
		conv := list[n-1].Conversation
		if conv.IsZero() {
			return fail(fmt.Errorf("checkpoint #%d has no conversation mark: ##checkpoint restore %d puts back the files only", n, n))
		}
		src, err := claudeTranscript(conv.SessionID)
		if err != nil {
			return fail(err)
		}
		newID := newConversationID()
		fork, err := checkpoint.ForkClaudeTranscript(src, conv.Message, newID)
		if err != nil {
			return fail(err)
		}
		restored, safety, err := store.Restore(ctx, n)
		if err != nil {
			_ = os.Remove(fork)
			return fail(err)
		}
		res.Done, res.Restored, res.Safety, res.NewSession, res.NoTell = true, restored, safety, newID, true
		res.Files, _ = store.ChangedBetween(ctx, safety.Tree, restored.Tree)
		if !res.JSON {
			printRestored(out, restored)
			fmt.Fprintf(out, "the conversation is forked at that turn as claude session %s (the original is kept); type ##claude to continue from there\n", newID)
		}
	case "undo":
		restored, safety, err := store.Undo(ctx)
		if err != nil {
			return fail(err)
		}
		res.Done, res.Restored, res.Safety = true, restored, safety
		res.Files, _ = store.ChangedBetween(ctx, safety.Tree, restored.Tree)
		if !res.JSON {
			printRestored(out, restored)
		}
	default:
		fmt.Fprint(out, checkpointUsage)
		return restoreResult{}, fmt.Errorf("unknown ##checkpoint subcommand: %q", sub)
	}
	return res, nil
}

func printRestored(out *strings.Builder, cp checkpoint.Checkpoint) {
	fmt.Fprintf(out, "restored checkpoint %s %q; the replaced files are saved as #1 (##checkpoint restore 1 brings them back)\n",
		shortSHA(cp.Commit), cp.Label)
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
