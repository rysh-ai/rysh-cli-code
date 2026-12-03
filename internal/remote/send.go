// SPDX-License-Identifier: Apache-2.0

package remote

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strings"
)

// SendInputMax caps the input of one send --host (the remote argv).
const SendInputMax = 64 << 10

var paneIDRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$`)

// SendRequest is one `rysh send` to run on the remote machine (SC-E10).
type SendRequest struct {
	Session string // required: the remote session
	Input   string
	Pane    string // optional pane id
	Mode    string // "", "shell" or "prompt"
}

// SendSSHArgs returns ssh's argv for `rysh send --host`: the same options as
// remote panes, then one remote command in which every argument is
// single-quoted, so the input never runs in the remote shell.
func SendSSHArgs(o SSHOptions, r SendRequest) ([]string, error) {
	if r.Session == "" {
		return nil, errors.New("send --host needs a session name")
	}
	if err := ValidateSessionName(r.Session); err != nil {
		return nil, err
	}
	if r.Input == "" {
		return nil, errors.New("send --host needs input")
	}
	if len(r.Input) > SendInputMax {
		return nil, fmt.Errorf("input is over %d bytes", SendInputMax)
	}
	if r.Pane != "" && !paneIDRE.MatchString(r.Pane) {
		return nil, fmt.Errorf("invalid pane id %q", r.Pane)
	}
	if r.Mode != "" && r.Mode != "shell" && r.Mode != "prompt" {
		return nil, fmt.Errorf("invalid mode %q (want shell or prompt)", r.Mode)
	}
	args, err := sshOptionArgs(o)
	if err != nil {
		return nil, err
	}
	remote := remoteBin(o) + " send " + shellQuote(r.Session) + " " + shellQuote(r.Input)
	if r.Pane != "" {
		remote += " --pane " + shellQuote(r.Pane)
	}
	if r.Mode != "" {
		remote += " --mode " + shellQuote(r.Mode)
	}
	return append(args, "--", o.Host, inRemoteDir(o, remote)), nil
}

// StopAllSSHArgs returns ssh's argv for `rysh stop-all --host` (SC-E3): the
// same options as remote panes, and one FIXED remote command — no user text
// reaches the remote shell.
func StopAllSSHArgs(o SSHOptions) ([]string, error) {
	args, err := sshOptionArgs(o)
	if err != nil {
		return nil, err
	}
	remote := remoteBin(o) + " exec -- " + shellQuote("##agents stop-all")
	return append(args, "--", o.Host, inRemoteDir(o, remote)), nil
}

// RunStopAll runs `##agents stop-all` on the host and returns its exit code.
func RunStopAll(o SSHOptions, stdout, stderr io.Writer) (int, error) {
	args, err := StopAllSSHArgs(o)
	if err != nil {
		return 2, err
	}
	return runSSH(o, args, "remote ##agents stop-all", stdout, stderr)
}

// RunSend runs the remote send and returns its exit code. The remote output
// goes to stdout/stderr; an ssh failure (exit 255) comes back classified.
func RunSend(o SSHOptions, r SendRequest, stdout, stderr io.Writer) (int, error) {
	args, err := SendSSHArgs(o, r)
	if err != nil {
		return 2, err
	}
	return runSSH(o, args, "remote rysh send", stdout, stderr)
}

// runSSH runs ssh with args; what names the remote command in errors.
func runSSH(o SSHOptions, args []string, what string, stdout, stderr io.Writer) (int, error) {
	var err error
	bin := o.SSHBinary
	if bin == "" {
		if bin, err = exec.LookPath("ssh"); err != nil {
			return 2, errors.New("ssh not found on PATH")
		}
	}
	tail := &tailBuffer{max: 4096}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = stdout
	cmd.Stderr = io.MultiWriter(stderr, tail)
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit) && exit.ExitCode() == 255:
		return 255, fmt.Errorf("ssh %s: %s", o.Host, ClassifySSHError(tail.String()))
	case errors.As(err, &exit):
		return exit.ExitCode(), fmt.Errorf("%s exited %d", what, exit.ExitCode())
	}
	return 1, fmt.Errorf("ssh: %s", strings.TrimSpace(err.Error()))
}
