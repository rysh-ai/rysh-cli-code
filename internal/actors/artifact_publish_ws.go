// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/courier"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	"github.com/rysh-ai/rysh-cli-code/internal/upstream"
)

// CW-N1 (out/cw-n1-design.md A.1-A.4, B.3): the workspace's half. Publishing
// answers only the desktop client that asked (security-lead 1174 CW-2): the
// link is never written to a pane, so a share's stream and other local
// clients never see it. ##artifact publish in a pane therefore refuses and
// points at the desktop button.

const (
	artifactTTLDefault = time.Hour
	artifactTTLMin     = time.Minute
	artifactTTLMax     = 7 * 24 * time.Hour
)

type artifactLinkCreate func(cfg config.Config, shareID, name, label string, ttl time.Duration) (upstream.ArtifactLink, error)
type artifactLinkDelete func(cfg config.Config, linkID string) error
type artifactCommentDeliver func(ctx context.Context, pub *msg.NATSPublisher, paneID, text string) error

// The seams the publish path calls; tests replace them.
var (
	createArtifactLink artifactLinkCreate     = upstream.CreateArtifactLink
	deleteArtifactLink artifactLinkDelete     = upstream.DeleteGuestLink
	deliverToAgent     artifactCommentDeliver = func(ctx context.Context, pub *msg.NATSPublisher, paneID, text string) error {
		t, err := courier.SnapshotVia(pub, paneID)
		if err != nil {
			return err
		}
		r, err := courier.Plan(t, courier.IsSocket)
		if err != nil {
			return err
		}
		return courier.Dispatch(ctx, pub, r, t, text)
	}
)

// ownPaneShare is the share of mine that holds paneID (pane, group, lane or
// tab), or "" when the pane is not in one.
func (w *WorkspaceActor) ownPaneShare(paneID string) string {
	return w.ownShareOfPane(paneID)[paneID]
}

// artifactPublishCheck validates a publish request before any server call.
func artifactPublishCheck(req *msg.MsgArtifactPublishRequest, root, share string) (time.Duration, string, string) {
	if !validArtifactName(req.Name) {
		return 0, "bad_request", "invalid artifact name"
	}
	if share == "" {
		return 0, "not_shared", "share the pane first (##share pane)"
	}
	ttl := artifactTTLDefault
	if req.TTLSeconds != 0 {
		ttl = time.Duration(req.TTLSeconds) * time.Second
	}
	if ttl < artifactTTLMin || ttl > artifactTTLMax {
		return 0, "bad_request", "the expiry must be between 1 minute and 7 days"
	}
	if !artifactLabelOK(req.Label) {
		return 0, "bad_request", "the label must be one line of at most 80 characters, without control characters"
	}
	if root == "" {
		return 0, "io_error", "could not resolve the pane's working directory"
	}
	if _, code, m := readArtifact(root, req.Name); code != "" {
		return 0, code, m
	}
	return ttl, "", ""
}

// handleArtifactPublishRequest answers the desktop's artifact_publish. The
// server call runs off the mailbox; the list entry is added only on success.
func (w *WorkspaceActor) handleArtifactPublishRequest(req *msg.MsgArtifactPublishRequest, env *msg.RequestEnvelope) {
	share := w.ownPaneShare(req.PaneID)
	root := ""
	if snap := w.paneSnapshotByID(req.PaneID); snap != nil {
		root = artifactPaneRoot(*snap)
	}
	ttl, code, m := artifactPublishCheck(req, root, share)
	if code == "" && artifactPublishes.full(share, req.Name) {
		code, m = "too_many", fmt.Sprintf("a share publishes at most %d artifacts", artifactPublishMax)
	}
	if code != "" {
		_ = env.Reply(&msg.MsgArtifactPublishReply{Code: code, Error: m})
		return
	}
	cfg, r := w.cfg, *req
	go func() { _ = env.Reply(publishArtifact(cfg, artifactPublishes, share, r, ttl)) }()
}

// publishArtifact creates the link and records it; the reply carries the page
// URL once. A server refusal records nothing.
func publishArtifact(cfg config.Config, reg *artifactPublishRegistry, share string, req msg.MsgArtifactPublishRequest, ttl time.Duration) *msg.MsgArtifactPublishReply {
	link, err := createArtifactLink(cfg, share, req.Name, req.Label, ttl)
	if err != nil {
		var le *upstream.ArtifactLinkError
		if errors.As(err, &le) {
			return &msg.MsgArtifactPublishReply{Code: le.Code(), Error: le.Error()}
		}
		return &msg.MsgArtifactPublishReply{Code: "error", Error: err.Error()}
	}
	if !artifactLinkIDRE.MatchString(link.LinkID) {
		return &msg.MsgArtifactPublishReply{Code: "error", Error: "publish: the server's link id is not valid"}
	}
	p := artifactPublish{Name: req.Name, PaneID: req.PaneID, LinkID: link.LinkID, ExpiresAt: link.ExpiresAt, Comments: req.Comments}
	if !reg.add(share, p) {
		_ = deleteArtifactLink(cfg, link.LinkID)
		return &msg.MsgArtifactPublishReply{Code: "too_many", Error: fmt.Sprintf("a share publishes at most %d artifacts", artifactPublishMax)}
	}
	return &msg.MsgArtifactPublishReply{URL: upstream.ArtifactPageURL(cfg, link.Token), LinkID: link.LinkID,
		ExpiresAt: link.ExpiresAt.UTC().Format(time.RFC3339)}
}

// runArtifactShareCommand is ##artifact publish|unpublish|published|comments
// for the pane's share. It never prints a link token.
func runArtifactShareCommand(ctx context.Context, out *strings.Builder, cfg config.Config, pub *msg.NATSPublisher, reg *artifactPublishRegistry, paneID, share string, args []string) error {
	sub := args[0]
	if sub == "publish" {
		fmt.Fprint(out, "artifact publish: use Publish link in the desktop app's artifact panel; the link is shown only to the window that asks, never in a pane\n")
		return errors.New("artifact publish: desktop only")
	}
	if share == "" {
		fmt.Fprint(out, "artifact: this pane is not in a share of yours (##share pane)\n")
		return errors.New("artifact: not shared")
	}
	name := ""
	rest := args[1:]
	switch sub {
	case "unpublish":
		if len(rest) != 1 || !validArtifactName(rest[0]) {
			fmt.Fprint(out, "usage: ##artifact unpublish <name>.html\n")
			return errors.New("artifact unpublish: name required")
		}
		p, ok := reg.remove(share, rest[0])
		if !ok {
			fmt.Fprintf(out, "artifact %s is not published\n", rest[0])
			return errors.New("artifact unpublish: not published")
		}
		if err := deleteArtifactLink(cfg, p.LinkID); err != nil {
			fmt.Fprintf(out, "[rysh] unpublished %s here; revoke on the server failed: %v; the link is refused by this Mac but still listed on the server\n", p.Name, err)
			return err
		}
		fmt.Fprintf(out, "[rysh] unpublished %s; its link is revoked\n", p.Name)
		return nil
	case "published":
		list := reg.list(share)
		if len(list) == 0 {
			fmt.Fprint(out, "no artifacts published\n")
			return nil
		}
		for _, p := range list {
			c := "off"
			if p.Comments {
				c = "on"
			}
			fmt.Fprintf(out, "  %-40s until %s  comments %s  queued %d\n", p.Name, p.ExpiresAt.UTC().Format(time.RFC3339), c, len(reg.queued(share, p.Name)))
		}
		return nil
	case "comments":
		action := ""
		if len(rest) > 0 && (rest[0] == "send" || rest[0] == "drop") {
			action, rest = rest[0], rest[1:]
		}
		if len(rest) > 1 || (len(rest) == 1 && rest[0] != "all" && !validArtifactName(rest[0])) {
			fmt.Fprint(out, "usage: ##artifact comments [send|drop] [<name>.html|all]\n")
			return errors.New("artifact comments: bad arguments")
		}
		if len(rest) == 1 && rest[0] != "all" {
			name = rest[0]
		}
		switch action {
		case "drop":
			n := len(reg.take(share, name))
			fmt.Fprintf(out, "[rysh] dropped %d comment(s)\n", n)
			return nil
		case "send":
			return sendArtifactComments(ctx, out, pub, reg, paneID, share, name)
		}
		cs := reg.queued(share, name)
		if len(cs) == 0 {
			fmt.Fprint(out, "no comments queued\n")
			return nil
		}
		for _, c := range cs {
			fmt.Fprintf(out, "%s  %q on %s:\n", c.At.UTC().Format(time.RFC3339), c.AuthorName, c.Name)
			for _, l := range strings.Split(c.Text, "\n") {
				fmt.Fprintf(out, "  > %s\n", l)
			}
		}
		return nil
	}
	fmt.Fprint(out, "usage: ##artifact unpublish <name>.html | published | comments [send|drop] [<name>.html|all]\n")
	return fmt.Errorf("artifact: unknown subcommand %q", sub)
}

// sendArtifactComments delivers the queued comments to the pane's agent
// through the courier (never the terminal), one block per artifact. A
// comment leaves the queue only when its block was delivered.
func sendArtifactComments(ctx context.Context, out *strings.Builder, pub *msg.NATSPublisher, reg *artifactPublishRegistry, paneID, share, name string) error {
	cs := reg.take(share, name)
	if len(cs) == 0 {
		fmt.Fprint(out, "no comments queued\n")
		return nil
	}
	byName := map[string][]artifactComment{}
	var order []string
	for _, c := range cs {
		if _, ok := byName[c.Name]; !ok {
			order = append(order, c.Name)
		}
		byName[c.Name] = append(byName[c.Name], c)
	}
	var failed error
	for _, n := range order {
		text, sent := composeArtifactComments(n, byName[n], artifactCommentsMaxOut)
		if err := deliverToAgent(ctx, pub, paneID, text); err != nil {
			failed = err
			reg.requeue(share, byName[n])
			fmt.Fprintf(out, "artifact comments on %s: not delivered: %v (kept)\n", n, err)
			continue
		}
		reg.requeue(share, byName[n][sent:])
		fmt.Fprintf(out, "[rysh] sent %d comment(s) on %s to the agent\n", sent, n)
	}
	return failed
}
