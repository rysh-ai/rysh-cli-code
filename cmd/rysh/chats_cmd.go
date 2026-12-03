// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/chatsearch"
	"github.com/rysh-ai/rysh-cli-code/internal/cli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

// chats_cmd.go — `rysh chats search` (E7-SRCH, out/e7-srch-design.md): the CLI
// face of ##search. It sends the ##search line to the daemon, which owns the
// sources and does the redaction; the CLI only maps flags and prints. The
// plain name `rysh search` is the registry search (main.go).

const chatsSearchUsage = "usage: rysh chats search <query> [--session <name>|--all-sessions] [--pane <id>] [--regex] [--json]"

type chatsSearchOpts struct {
	Session string // scope: this session's sources ("" = the daemon's own)
	Line    string // the ##search line sent to the daemon (without ##)
	JSON    bool
}

// parseChatsSearchArgs maps `chats search ...` (args after "chats") to the
// ##search line.
func parseChatsSearchArgs(args []string) (chatsSearchOpts, error) {
	usage := errors.New(progname.Rewrite(chatsSearchUsage))
	if len(args) == 0 || args[0] != "search" {
		return chatsSearchOpts{}, usage
	}
	rest := args[1:]
	rest, sess := extractStringFlag(rest, "--session")
	rest, pane := extractStringFlag(rest, "--pane")
	rest, all := extractBoolFlag(rest, "--all-sessions")
	rest, regex := extractBoolFlag(rest, "--regex")
	rest, asJSON := extractBoolFlag(rest, "--json")
	query := strings.TrimSpace(strings.Join(rest, " "))
	if query == "" || (all && sess != "") {
		return chatsSearchOpts{}, usage
	}
	parts := []string{"search"}
	if all {
		parts = append(parts, "--all-sessions")
	}
	if sess != "" {
		parts = append(parts, "--session", sess)
	}
	if pane != "" {
		parts = append(parts, "--pane", pane)
	}
	if regex {
		parts = append(parts, "--regex")
	}
	if asJSON {
		parts = append(parts, "--json")
	}
	parts = append(parts, query)
	return chatsSearchOpts{Session: sess, Line: strings.Join(parts, " "), JSON: asJSON}, nil
}

// printChatsSearchOutput prints the daemon's answer. Under --json it must be
// a chatsearch.Result, re-encoded on one line.
func printChatsSearchOutput(w io.Writer, output string, asJSON bool) error {
	if !asJSON {
		_, err := io.WriteString(w, output)
		return err
	}
	var res chatsearch.Result
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &res); err != nil {
		return fmt.Errorf("chats search: the daemon answer is not JSON: %w", err)
	}
	if res.Hits == nil {
		res.Hits = []chatsearch.Hit{}
	}
	_, err := fmt.Fprintln(w, jsonLine(res))
	return err
}

// runChatsCmd implements `rysh chats ...`.
func runChatsCmd(cfg config.Config, args []string) error {
	o, err := parseChatsSearchArgs(args)
	if err != nil {
		return err
	}
	// The search runs in the caller's session daemon (shared NATS reaches
	// every session's bucket); --session only scopes it. Outside a session
	// the named session's own daemon answers.
	daemon := cfg.SessionName
	if daemon == "" {
		daemon = o.Session
	}
	store, err := session.NewStore(cfg)
	if err != nil {
		return err
	}
	resp, err := cli.RyshCommandQuiet(store, daemon, "", "", o.Line)
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("chats search: %s", strings.TrimSpace(resp.Error+" "+resp.Output))
	}
	return printChatsSearchOutput(os.Stdout, resp.Output, o.JSON)
}
