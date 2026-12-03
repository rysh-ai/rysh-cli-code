// SPDX-License-Identifier: Apache-2.0

package main

// `rysh keys` — write raw bytes to a pane's terminal, as typing would.
//
//	rysh keys [--session <n>] --pane-id <pane> --b64 <base64 bytes>
//
// It exists so scripts (ryshfan, token-compare finding 1) stop opening their
// own bus connection: the daemon refuses one without the session credential,
// and a refused publish was lost silently. This goes through the session's own
// connection (cli.InterruptPane, the stop_pane path) and fails loudly.
// The bytes are base64 so a lone Enter (DQ==) or an escape survives argv.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/cli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
)

const keysUsage = "usage: rysh keys [--session <name>] --pane-id <pane> --b64 <base64 bytes>"

// parseKeysArgs parses `rysh keys`; data is never empty.
func parseKeysArgs(args []string) (sess, paneID string, data []byte, err error) {
	rest := args[1:]
	rest, sess = extractStringFlag(rest, "--session")
	rest, paneID = extractStringFlag(rest, "--pane-id")
	rest, b64 := extractStringFlag(rest, "--b64")
	if paneID == "" || b64 == "" || len(rest) > 0 {
		return "", "", nil, errors.New(progname.Rewrite(keysUsage))
	}
	data, err = base64.StdEncoding.DecodeString(b64)
	if err != nil || len(data) == 0 {
		return "", "", nil, fmt.Errorf("--b64: not base64 bytes (%s)", progname.Rewrite(keysUsage))
	}
	return sess, paneID, data, nil
}

// runKeysCmd implements `rysh keys`.
func runKeysCmd(cfg config.Config, args []string) error {
	sess, paneID, data, err := parseKeysArgs(args)
	if err != nil {
		return err
	}
	if sess == "" {
		sess = cfg.SessionName
	}
	store, err := session.NewStore(cfg)
	if err != nil {
		return err
	}
	// Resolve a given-name or title to the id first, as `rysh screen` does.
	resp, err := cli.RyshCommandQuiet(store, sess, "", "", "pane info "+paneID+" --json")
	if err != nil {
		return err
	}
	if !resp.OK {
		return fmt.Errorf("pane %s: %s", paneID, strings.TrimSpace(resp.Error+" "+resp.Output))
	}
	var rec actors.PaneRecord
	if err := json.Unmarshal([]byte(strings.TrimSpace(resp.Output)), &rec); err != nil || rec.ID == "" {
		return fmt.Errorf("pane %s: unreadable pane record", paneID)
	}
	return cli.InterruptPane(store, sess, rec.ID, data)
}
