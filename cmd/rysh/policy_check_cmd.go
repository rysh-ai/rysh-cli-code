// SPDX-License-Identifier: Apache-2.0

package main

// rysh policy check — the policy PR check (POLICY-CODE, sprint 0.2.35).
//
//	rysh policy check [--org] [--base FILE] FILE
//
// Dry-runs FILE (the policy at a PR's head) against --base (the policy at its
// base; absent or missing: the PR adds the file) and prints every command
// whose verdict changes. It exits non-zero when FILE does not parse, and with
// --org (FILE is the org policy) when any change loosens a verdict. Nothing is
// switched on: both files are only read.

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/rysh-ai/rysh-cli-code/internal/policytest"
)

const policyUsage = "usage: rysh policy check [--org] [--base FILE] FILE"

// policyCheckRows caps the rows printed per change.
const policyCheckRows = 50

func runPolicyCmd(args []string) error {
	return runPolicy(args, os.Stdout)
}

func runPolicy(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "check" {
		return errors.New(policyUsage)
	}
	var o policytest.CheckOptions
	rest := args[1:]
	for len(rest) > 0 {
		switch rest[0] {
		case "--org":
			o.Org = true
			rest = rest[1:]
		case "--base":
			if len(rest) < 2 {
				return errors.New(policyUsage)
			}
			o.BasePath, rest = rest[1], rest[2:]
		default:
			if o.HeadPath != "" {
				return errors.New(policyUsage)
			}
			o.HeadPath, rest = rest[0], rest[1:]
		}
	}
	if o.HeadPath == "" {
		return errors.New(policyUsage)
	}
	r, err := policytest.Check(o)
	if err != nil {
		return err
	}
	r.Format(out, func(s string) string { return s }, policyCheckRows)
	if len(r.Fail) > 0 {
		return fmt.Errorf("policy check failed: %d change(s) loosen the org policy", len(r.Fail))
	}
	return nil
}
