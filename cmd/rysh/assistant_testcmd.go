// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// errAssistantTestFailed is the non-zero exit of `rysh assistant test` after
// its JSON line says ok false.
var errAssistantTestFailed = errors.New("rysh assistant test: the channel check did not pass")

// assistantTestResult is the one JSON line `rysh assistant test` prints. The
// hosted run's test route (ASSIST-ONBOARD, rysh-server /api/v1/assistant/
// channels/:channel/test) relays it as is.
type assistantTestResult struct {
	OK       bool   `json:"ok"`
	Channel  string `json:"channel"`
	Identity string `json:"identity"`
	Error    string `json:"error"`
}

// runAssistantTest is `rysh assistant test --channel <c>`: the doctor channel
// check (checkAssistantChannel) for one channel of the assistant profile, as
// one JSON line. ok is true only on PASS: a channel with no non-binding check
// is not ok. It runs where the secrets are (inside the hosted run), so no
// value leaves it; the error text is already redacted to ${NAME}.
func runAssistantTest(args []string, deps doctorDeps, out io.Writer) error {
	channel := strings.TrimSpace(flagVal(args, "--channel"))
	if channel == "" {
		return errors.New("rysh assistant test: --channel <slack|email|…> is required")
	}
	res := assistantTestResult{Channel: channel}
	chk := checkAssistantChannel(skillFilePath(assistantName), channel, deps)
	switch {
	case chk == nil:
		res.Error = "no channel to check"
	case chk.Status == doctorPass:
		res.OK = true
		res.Identity = chk.Identity.Username
	default:
		res.Error = chk.Detail
	}
	line, err := json.Marshal(res)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, string(line))
	if !res.OK {
		return errAssistantTestFailed
	}
	return nil
}
