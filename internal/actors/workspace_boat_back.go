// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/boatmove"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
)

// PANE-HANDOFF (rysh-0.2.30): ##boat back, the way back from Boat. A pane
// moved with ##boat move comes back here with its work and its conversation
// (`##boat back [<pane>]`), or its sandbox's work and session go into a new
// directory, on this machine or another one (`##boat back <sandbox> --into
// <dir>`): local -> Boat -> any machine. Only the v1 sandbox API is used:
// panes, exec, GET files, stop.
//
// The order is the safety: nothing is written here and the sandbox is not
// stopped until its agent is idle, every part is in and matches its sha256,
// the session has not moved on in the sandbox during the download, and the
// plan has no conflict. Until the stop, a refusal leaves the session whole in
// the sandbox; after it, the session runs here (or from the new directory).

// boatBackAPI is what a way back needs from the server client.
type boatBackAPI interface {
	SandboxPanes(ctx context.Context, id string) ([]hosted.Pane, error)
	SandboxExec(ctx context.Context, id string, r hosted.SandboxExecRequest) (hosted.SandboxExecResult, error)
	SandboxGetFile(ctx context.Context, id, path string) ([]byte, error)
	SandboxStop(ctx context.Context, id string) (hosted.Sandbox, error)
}

const (
	// boatBackPart is one part's size: GET files takes 16 MiB at most.
	boatBackPart = 15 << 20
	// boatBackMaxParts bounds the download: the move's own total in parts.
	boatBackMaxParts = 140
	// boatBackExecSeconds is the exec route's longest run.
	boatBackExecSeconds = 50
	// boatBackTimeout bounds a whole way back.
	boatBackTimeout = 20 * time.Minute
)

type boatBackReq struct {
	Sandbox   string
	SessionID string // empty: the only session in the sandbox
	Dir       string
	Projects  string
	Manifest  *boatmove.Manifest // nil: a new directory, on any machine
}

type boatBackResult struct {
	Plan       boatmove.BackPlan
	SessionID  string
	Transcript string
	// Stopped is set once the sandbox is stopped: an error after it is a
	// write here that failed, with the session no longer running there.
	Stopped bool
}

// boatExecErr is a sandbox script that failed: its exit code and the start
// of its stderr, quoted (sandbox text never reaches the pane raw).
func boatExecErr(what string, r hosted.SandboxExecResult) error {
	e := strings.TrimSpace(r.Stderr)
	if len(e) > 200 {
		e = e[:200]
	}
	if r.Truncated {
		return fmt.Errorf("the sandbox's %s printed more than the exec route returns", what)
	}
	return fmt.Errorf("the sandbox's %s failed (exit %d): %q", what, r.ExitCode, e)
}

func boatBack(ctx context.Context, api boatBackAPI, req boatBackReq) (res boatBackResult, err error) {
	if !boatSandboxIDRe.MatchString(req.Sandbox) {
		return res, fmt.Errorf("%q is not a sandbox id", req.Sandbox)
	}
	panes, err := api.SandboxPanes(ctx, req.Sandbox)
	if err != nil {
		return res, err
	}
	for _, p := range panes {
		if p.Status == "working" {
			return res, fmt.Errorf("the sandbox's agent (pane %s) is working: let it finish its turn, then bring it back (nothing was changed)", shortID(p.ID))
		}
	}
	// The session id goes on stdin only, never in an argv.
	out, err := api.SandboxExec(ctx, req.Sandbox, hosted.SandboxExecRequest{
		Argv:           []string{"sh", "-c", boatmove.PackScript, "sh", strconv.Itoa(boatBackPart)},
		Stdin:          req.SessionID + "\n",
		TimeoutSeconds: boatBackExecSeconds,
	})
	if err != nil {
		return res, err
	}
	if out.ExitCode != 0 || out.Truncated {
		return res, boatExecErr("pack", out)
	}
	pack, err := boatmove.ParsePack(out.Stdout)
	if err != nil {
		return res, err
	}
	if req.SessionID != "" && pack.SessionID != req.SessionID {
		return res, fmt.Errorf("the sandbox packed session %s, not %s", pack.SessionID, req.SessionID)
	}
	if len(pack.Parts) > boatBackMaxParts {
		return res, fmt.Errorf("the sandbox's work is more than %d parts: nothing was taken", boatBackMaxParts)
	}

	staging, err := os.MkdirTemp("", "rysh-boat-back-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(staging)
	archive, err := os.OpenFile(filepath.Join(staging, "archive.tgz"), os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res, err
	}
	defer archive.Close()
	for i, name := range pack.Parts {
		b, err := api.SandboxGetFile(ctx, req.Sandbox, pack.Home+"/.rysh-back/"+name)
		if err != nil {
			return res, fmt.Errorf("downloading %s: %w (nothing was changed)", name, err)
		}
		h := sha256.Sum256(b)
		if len(b) > boatBackPart || hex.EncodeToString(h[:]) != pack.PartSHA256[i] {
			return res, fmt.Errorf("%s does not match the sha256 the sandbox printed (nothing was changed)", name)
		}
		if _, err := archive.Write(b); err != nil {
			return res, err
		}
	}
	if _, err := archive.Seek(0, 0); err != nil {
		return res, err
	}
	s, err := boatmove.Unpack(archive, filepath.Join(staging, "u"))
	if err != nil {
		return res, err
	}
	if got, err := transcriptLine(s.Transcript); err != nil || got != pack.Transcript {
		return res, errors.New("the session in the archive is not the one the sandbox printed (nothing was changed)")
	}
	out, err = api.SandboxExec(ctx, req.Sandbox, hosted.SandboxExecRequest{
		Argv:           []string{"sh", "-c", boatmove.CheckScript, "sh"},
		Stdin:          pack.SessionID + "\n",
		TimeoutSeconds: boatBackExecSeconds,
	})
	if err != nil {
		return res, err
	}
	if out.ExitCode != 0 || out.Truncated {
		return res, boatExecErr("session check", out)
	}
	if live, err := boatmove.ParseCheck(out.Stdout); err != nil || live != pack.Transcript {
		return res, errors.New("the session went on in the sandbox during the download: nothing was changed; bring it back when its agent is idle")
	}
	plan, err := boatmove.PlanBack(req.Manifest, req.Dir, s)
	res.Plan = plan
	if err != nil {
		return res, err
	}
	if req.Manifest == nil {
		if found, _ := filepath.Glob(filepath.Join(req.Projects, "*", pack.SessionID+".jsonl")); len(found) > 0 {
			return res, fmt.Errorf("session %s is already on this machine (%s): a second copy would fork it (nothing was changed)", pack.SessionID, found[0])
		}
	}

	// From here the session leaves the sandbox: stop it, then write here.
	if _, err := api.SandboxStop(ctx, req.Sandbox); err != nil {
		return res, fmt.Errorf("stopping the sandbox: %w (nothing was changed here)", err)
	}
	res.Stopped, res.SessionID = true, pack.SessionID
	if err := plan.Apply(); err != nil {
		return res, err
	}
	res.Transcript, err = boatmove.PlaceTranscript(req.Manifest, req.Projects, req.Dir, pack.SessionID, s)
	return res, err
}

// transcriptLine is a transcript file's line as the sandbox prints it.
func transcriptLine(p string) (string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return strconv.Itoa(len(b)) + " " + hex.EncodeToString(h[:]), nil
}

// parseBoatBack reads `##boat back [<pane>]` or `##boat back <sandbox> --into <dir>`.
func parseBoatBack(args []string) (pane, sandbox, into string, err error) {
	var pos []string
	hasInto := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--into="):
			hasInto, into = true, strings.TrimPrefix(a, "--into=")
		case a == "--into":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return "", "", "", errors.New("--into needs a directory")
			}
			i++
			hasInto, into = true, args[i]
		case strings.HasPrefix(a, "-"):
			return "", "", "", fmt.Errorf("unknown flag %q", a)
		default:
			pos = append(pos, a)
		}
	}
	if hasInto {
		if strings.TrimSpace(into) == "" {
			return "", "", "", errors.New("--into needs a directory")
		}
		if len(pos) != 1 || !boatSandboxIDRe.MatchString(pos[0]) {
			return "", "", "", errors.New("--into takes the sandbox id: ##boat back <sandbox> --into <dir>")
		}
		return "", pos[0], into, nil
	}
	if len(pos) > 1 {
		return "", "", "", errors.New("one pane at a time")
	}
	if len(pos) == 1 {
		pane = pos[0]
	}
	return pane, "", "", nil
}

// cutBoatLink clears a pane's Boat link: its agent runs here again.
func (w *WorkspaceActor) cutBoatLink(pane string) {
	for _, k := range []string{boatMetaSandbox, boatMetaPane} {
		_ = sendPaneMetaAsDaemon(w.pub, pane, k, "")
	}
}

// boatBackDir is where moves keep their manifests.
func boatBackDir() (string, error) {
	d, err := hostedStateDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "boat-back"), nil
}

// keepBoatManifest keeps a finished move's manifest for the way back.
func keepBoatManifest(m boatmove.Manifest, res boatMoveResult) error {
	dir, err := boatBackDir()
	if err != nil {
		return err
	}
	m.Sandbox, m.RemotePane = res.Sandbox.ID, res.RemotePane
	return boatmove.SaveManifest(dir, m)
}

type boatBackMsg struct {
	sourcePane, pane string
	sandbox          string
	into             string
	res              boatBackResult
	err              error
}

// boatBackOff turns ##boat back off in v0.2.30 (FE-5): security-lead row 2168
// holds what a sandbox's archive may write here (PH-1: a link member into
// .git or .rysh, then a member written through it; PH-2: agent and editor
// settings coming back). It refuses before any call to the server, so the
// session stays whole in its sandbox. The boatmove fix turns it back on.
const boatBackOff = true

var errBoatBackOff = errors.New("##boat back is off in this release (a security hold on what a sandbox may write here): nothing was taken, and the session stays in its sandbox, untouched")

// handleBoatBack starts a way back off the mailbox.
func (w *WorkspaceActor) handleBoatBack(out *strings.Builder, srcPane string, args []string) error {
	if boatBackOff {
		return errBoatBackOff
	}
	o := ryshWriter(out)
	ref, sandbox, into, err := parseBoatBack(args)
	if err != nil {
		o.Usage(boatUsage)
		return err
	}
	req := boatBackReq{Projects: claudeProjectsDir()}
	pane := ""
	if into != "" {
		abs, err := filepath.Abs(into)
		if err != nil {
			return err
		}
		req.Sandbox, req.Dir = sandbox, abs
		o.Header("bring sandbox " + sandbox + " into " + abs)
	} else {
		pane = srcPane
		if ref != "" {
			if pane = w.resolvePaneID(ref); pane == "" {
				return fmt.Errorf("no pane %q", ref)
			}
		}
		snap := w.paneSnapshotByID(pane)
		if snap == nil {
			return errors.New("no such pane")
		}
		sandbox = strings.TrimSpace(snap.Meta[boatMetaSandbox])
		if sandbox == "" {
			return fmt.Errorf("pane %s is not in Boat (##boat move moves it there)", shortID(pane))
		}
		dir, err := boatBackDir()
		if err != nil {
			return err
		}
		m, err := boatmove.LoadManifest(dir, sandbox)
		if err != nil {
			return fmt.Errorf("no record of the move to sandbox %s here (%v): bring it into a new directory with ##boat back %s --into <dir>", sandbox, err, sandbox)
		}
		req.Sandbox, req.SessionID, req.Dir, req.Manifest = sandbox, m.SessionID, m.Cwd, &m
		o.Header("bring pane " + shortID(pane) + " back from Boat sandbox " + sandbox)
	}
	api, _, err := w.hostedTools()
	if err != nil {
		return err
	}
	bapi, ok := api.(boatBackAPI)
	if !ok {
		return errors.New("this build's server client has no sandbox files")
	}
	o.Row("packing the sandbox's work and session… the sandbox keeps running until both are here and checked")
	system, self := w.actorSystem, w.selfPID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), boatBackTimeout)
		defer cancel()
		res, err := boatBack(ctx, bapi, req)
		if system != nil && self != nil {
			system.Root.Send(self, &boatBackMsg{sourcePane: srcPane, pane: pane, sandbox: req.Sandbox, into: into, res: res, err: err})
		}
	}()
	return nil
}

// boatBackRowCap is how many refused paths the hand-back lists.
const boatBackRowCap = 20

// onBoatBack finishes a way back on the mailbox.
func (w *WorkspaceActor) onBoatBack(m *boatBackMsg) {
	var out strings.Builder
	o := ryshWriter(&out)
	switch {
	case m.err != nil && !m.res.Stopped:
		o.Header("way back refused: nothing changed here")
		o.Row("%v", m.err)
		o.Row("the sandbox %s keeps running with the session", m.sandbox)
	case m.err != nil:
		o.Header("way back failed after the sandbox was stopped")
		o.Row("%v", m.err)
		o.Row("the sandbox %s is stopped and still holds the session and the work; fix the cause and run ##boat back again", m.sandbox)
	default:
		if m.pane != "" {
			w.cutBoatLink(m.pane)
			if dir, err := boatBackDir(); err == nil {
				_ = boatmove.RemoveManifest(dir, m.sandbox)
			}
			w.scheduleNativeAgentResume(nativeResumeDelay, nativeResumeRetries)
			o.Header("back from Boat")
		} else {
			o.Header("brought into " + m.res.Plan.Dir)
		}
		o.Row("took    %d files, removed %d", len(m.res.Plan.Take), len(m.res.Plan.Delete))
		for i, r := range m.res.Plan.Refused {
			if i == boatBackRowCap {
				o.Row("        … and %d more not taken", len(m.res.Plan.Refused)-boatBackRowCap)
				break
			}
			o.Row("not taken %s", r)
		}
		o.Row("session %s, transcript %s", m.res.SessionID, m.res.Transcript)
		if m.pane != "" {
			o.Row("the agent resumes in pane %s on the same session", shortID(m.pane))
		} else {
			o.Row("resume it: cd %s && claude --resume %s", m.res.Plan.Dir, m.res.SessionID)
		}
		o.Row("sandbox %s is stopped", m.sandbox)
	}
	_ = w.pub.SendPaneRyshOutput(m.sourcePane, out.String())
}
