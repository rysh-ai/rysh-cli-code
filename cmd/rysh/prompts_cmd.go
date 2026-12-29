// SPDX-License-Identifier: Apache-2.0

package main

// `rysh prompts …` (PROMPT-LIB, root design 150): a pure alias of
// `rysh exec -- '##prompts …'`, like `rysh schedule` (schedule_cmd.go).

import "github.com/rysh-ai/rysh-cli-code/internal/config"

// promptsExecArgs is the argument list runExecCmd takes for `rysh prompts …`.
func promptsExecArgs(args []string) []string { return aliasExecArgs("prompts", args) }

// runPromptsCmd implements `rysh prompts …` (= ##prompts).
func runPromptsCmd(cfg config.Config, args []string) error {
	return runExecCmd(cfg, promptsExecArgs(args))
}
