// SPDX-License-Identifier: Apache-2.0

package sshtest

import "os/exec"

// The throwaway sshd tests do not run on native Windows (Gate); these keep the
// package building there.
func ownGroup(*exec.Cmd) {}

func killGroup(int) {}
