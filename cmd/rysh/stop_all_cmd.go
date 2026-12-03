// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"io"

	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/remote"
)

// runStopAllHost is `rysh stop-all --host <ssh-host> [--dir <remote workspace>]
// [--ssh-config <file>] [--bin <remote rysh>]` (SC-E3): `##agents stop-all` on
// another machine over the user's own ssh, with the same hardening as remote
// panes and send --host. The remote command is fixed; no user text reaches it.
func runStopAllHost(args []string, stdout, stderr io.Writer) (int, error) {
	const usage = "usage: rysh stop-all --host <ssh-host> [--dir <remote workspace>] [--ssh-config <file>] [--bin <remote rysh>]   (on this machine: rysh exec -- '##agents stop-all')"
	var o remote.SSHOptions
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
		default:
			return 2, errors.New(progname.Rewrite(usage))
		}
		if i+1 >= len(args) {
			return 2, errors.New(progname.Rewrite(usage))
		}
		i++
		*dst = args[i]
	}
	if o.Host == "" {
		return 2, errors.New(progname.Rewrite(usage))
	}
	o.SSHBinary = remoteSendSSHBinary
	return remote.RunStopAll(o, stdout, stderr)
}
