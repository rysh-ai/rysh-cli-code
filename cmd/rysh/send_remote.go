// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"io"

	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
)

// remoteSendSSHBinary replaces ssh from PATH (tests only; never set elsewhere).
var remoteSendSSHBinary string

// sendHasHost reports whether a `rysh send` names --host.
func sendHasHost(args []string) bool {
	for _, a := range args {
		if a == "--host" {
			return true
		}
	}
	return false
}

// runRemoteSend is `rysh send <session> <input> --host <ssh-host> [--dir <remote
// workspace>] [--ssh-config <file>] [--bin <remote rysh>] [--pane <id>]
// [--mode shell|prompt]` (SC-E10): the remote rysh send over the user's own
// ssh, with the same hardening as remote panes and no relay.
func runRemoteSend(args []string, stdout, stderr io.Writer) (int, error) {
	const usage = "usage: rysh send <session-name> <input> --host <ssh-host> [--dir <remote workspace>] [--ssh-config <file>] [--bin <remote rysh>] [--pane <pane-id>] [--mode shell|prompt]"
	var o remote.SSHOptions
	var r remote.SendRequest
	var pos []string
	for i := 1; i < len(args); i++ {
		var dst *string
		switch args[i] {
		case "--host":
			dst = &o.Host
		case "--dir":
			dst = &o.RemoteDir
		case "--ssh-config":
			dst = &o.ConfigFile
		case "--bin":
			dst = &o.RemoteBinary
		case "--pane":
			dst = &r.Pane
		case "--mode":
			dst = &r.Mode
		default:
			pos = append(pos, args[i])
			continue
		}
		if i+1 >= len(args) {
			return 2, errors.New(progname.Rewrite(usage))
		}
		i++
		*dst = args[i]
	}
	if len(pos) != 2 {
		return 2, errors.New(progname.Rewrite(usage))
	}
	r.Session, r.Input = pos[0], pos[1]
	o.SSHBinary = remoteSendSSHBinary
	return remote.RunSend(o, r, stdout, stderr)
}
