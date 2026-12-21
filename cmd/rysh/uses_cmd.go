// SPDX-License-Identifier: Apache-2.0

package main

// UX-8 (design 150): `ry uses [--json]`, the use-case dashboard's list from a
// shell. It reads the caller's picked uses (GET /api/me/uses) with the
// upstream key; the server reads them for a signed-in person only (403 for a
// key) and not at all while its flag is off (404). Then, and with no server
// set up, it lists every use and says why on stderr. Nothing is picked here:
// picking is on the web.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"

	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/hosted"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// useInfo is one use: its id, title, one line and plan line.
type useInfo struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Line  string `json:"line"`
	Plan  string `json:"plan"`
}

// usesCatalog is the seven uses in their fixed order, word for word from
// rysh-server web/src/lib/uses.ts (USES; the claims read UX-5 passed those
// strings, so none is new here).
var usesCatalog = []useInfo{
	{"ade", "Agentic development environment",
		"Run several coding agents on your machine, each in its own git worktree, with approvals and review.",
		"Free to start"},
	{"parallel-agents", "Parallel agents, like Conductor or T3 Code",
		"Bring your Conductor or T3 Code setup: one task, one worktree, one pane.",
		"Free to start"},
	{"team-handoff", "Team handoff",
		"Share a live pane with a teammate, and hand tasks to their agent.",
		"Team"},
	{"sandboxes", "rysh Sandboxes",
		"A Linux machine rysh runs for your agent's work.",
		"Free and Solo: one sandbox per account, free while they open. Team: 30 sandbox unit-hours a month per seat; one hour of the smallest sandbox uses one unit-hour."},
	{"company", "AI-native company",
		"Your UK company's website, chatbot and books in one place.",
		"Solo or Team"},
	{"assistant", "Personal assistant",
		"rysh Assistant runs on our servers, in its own sandbox. It answers you on Slack.",
		"$29 a month. Places are limited; when they are full, you join the waitlist."},
	{"chatbots", "Website chatbots",
		"A chatbot on your website that answers from what it learns about your business.",
		"Free to start: 5 chatbot AI replies a day"},
}

const usesUsage = "usage: rysh uses [--json]"

// parseUsesArgs reads `uses [--json]`.
func parseUsesArgs(args []string) (bool, error) {
	switch {
	case len(args) == 1:
		return false, nil
	case len(args) == 2 && args[1] == "--json":
		return true, nil
	}
	return false, errors.New(progname.Rewrite(usesUsage))
}

// topUses is the picked uses, or the derived defaults when none are picked,
// in the catalog's order; an id the CLI does not know is dropped.
func topUses(st hosted.UsesState) []string {
	picked := st.Derived
	if st.Chosen && len(st.Uses) > 0 {
		picked = st.Uses
	}
	in := map[string]bool{}
	for _, id := range picked {
		in[id] = true
	}
	top := []string{}
	for _, u := range usesCatalog {
		if in[u.ID] {
			top = append(top, u.ID)
		}
	}
	return top
}

// usesWebOrigin is the server's scheme and host when a browser may be sent
// there (https, or http on loopback), else "".
func usesWebOrigin(c *hosted.Client) string {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" {
		return ""
	}
	if u.Scheme == "http" {
		h := u.Hostname()
		if ip := net.ParseIP(h); h != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return ""
		}
	} else if u.Scheme != "https" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// usesDo prints the uses; c nil means no server is set up.
func usesDo(ctx context.Context, c *hosted.Client, asJSON bool, stdout, stderr io.Writer) int {
	var top []string
	fromServer, pickOnWeb := false, false
	if c == nil {
		fmt.Fprintln(stderr, "no rysh server is set up here; these are all the uses")
	} else if st, err := c.MyUses(ctx); err == nil {
		top, fromServer, pickOnWeb = topUses(st), true, true
	} else {
		var ae *hosted.APIError
		switch {
		case errors.As(err, &ae) && (ae.Status == http.StatusForbidden || ae.Status == http.StatusUnauthorized):
			pickOnWeb = true
			fmt.Fprintln(stderr, "your picked uses are read by a signed-in person on the web, not with this workspace key; these are all the uses")
		case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
			fmt.Fprintln(stderr, "this rysh server does not keep picked uses yet; these are all the uses")
		default:
			fmt.Fprintf(stderr, "could not read your picked uses (%v); these are all the uses\n", err)
		}
	}
	if top == nil {
		top = []string{}
	}
	if asJSON {
		b, _ := json.Marshal(struct {
			FromServer bool      `json:"from_server"`
			Top        []string  `json:"top"`
			Uses       []useInfo `json:"uses"`
		}{fromServer, top, usesCatalog})
		fmt.Fprintln(stdout, string(b))
		return 0
	}
	isTop := map[string]bool{}
	for _, id := range top {
		isTop[id] = true
	}
	block := func(heading string, want bool) {
		fmt.Fprintln(stdout, heading)
		for _, u := range usesCatalog {
			if isTop[u.ID] == want {
				fmt.Fprintf(stdout, "  %s\n      %s\n      %s\n", u.Title, u.Line, u.Plan)
			}
		}
	}
	if fromServer {
		if len(top) > 0 {
			block("Your uses", true)
		}
		if len(top) < len(usesCatalog) {
			block("More from rysh", false)
		}
	} else {
		block("Uses of rysh", false)
	}
	if pickOnWeb {
		if o := usesWebOrigin(c); o != "" {
			fmt.Fprintf(stdout, "Pick or change your uses on the web: %s/\n", o)
		}
	}
	return 0
}

// runUsesCmd is `rysh uses`: the upstream server when one is set up.
func runUsesCmd(cfg config.Config, args []string) (int, error) {
	asJSON, err := parseUsesArgs(args)
	if err != nil {
		return 1, err
	}
	var c *hosted.Client
	conn := hosted.Conn{URL: cfg.Upstream.URL, APIKey: cfg.Upstream.APIKey, WorkspaceID: cfg.Upstream.Workspace}
	if conn.Validate() == nil {
		c = &hosted.Client{Conn: conn}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return usesDo(ctx, c, asJSON, os.Stdout, os.Stderr), nil
}
