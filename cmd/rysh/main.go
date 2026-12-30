// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"github.com/rysh-ai/rysh-cli-code/internal/agentcli"
	"github.com/rysh-ai/rysh-cli-code/internal/agentenv"
	"github.com/rysh-ai/rysh-cli-code/internal/progname"
	"github.com/rysh-ai/rysh-cli-code/internal/usagehist"
	"github.com/rysh-ai/rysh-cli-code/internal/web"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/asynkron/protoactor-go/actor"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/rysh-ai/rysh-cli-code/internal/actors"
	"github.com/rysh-ai/rysh-cli-code/internal/agentic"
	"github.com/rysh-ai/rysh-cli-code/internal/browserinstance"
	"github.com/rysh-ai/rysh-cli-code/internal/bus"
	"github.com/rysh-ai/rysh-cli-code/internal/cdp"
	"github.com/rysh-ai/rysh-cli-code/internal/cli"
	"github.com/rysh-ai/rysh-cli-code/internal/config"
	"github.com/rysh-ai/rysh-cli-code/internal/logging"
	"github.com/rysh-ai/rysh-cli-code/internal/mcp"
	"github.com/rysh-ai/rysh-cli-code/internal/metrics"
	"github.com/rysh-ai/rysh-cli-code/internal/msg"
	coord "github.com/rysh-ai/rysh-cli-code/internal/peercoord"
	"github.com/rysh-ai/rysh-cli-code/internal/pipeline"
	"github.com/rysh-ai/rysh-cli-code/internal/sandbox"
	"github.com/rysh-ai/rysh-cli-code/internal/session"
	"github.com/rysh-ai/rysh-cli-code/internal/tui"
)

// version, commit and date are set by goreleaser at build time via -ldflags.
// A build without them fills version and commit from build info (buildinfo.go).
var (
	version = defaultVersion
	commit  = defaultCommit
	date    = "unknown"
)

func main() {
	applyBuildInfo()
	// Native contacts are local and must bypass config, daemon discovery and logs.
	if len(os.Args) > 1 && os.Args[1] == "facetime" {
		if err := runFaceTimeCmd(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "FaceTime:", err)
			os.Exit(1)
		}
		return
	}

	// exec-clean is the agent-exec env scrub (internal/agentenv): it filters its
	// own environment and exec()s the agent in place, so it must not load config,
	// discover a daemon or log — it is typed in front of every agent launch.
	if len(os.Args) > 1 && os.Args[1] == "exec-clean" {
		os.Exit(agentenv.Main(os.Args[2:], os.Environ(), os.Stdout, os.Stderr, agentenv.SysExec))
	}
	// N3-CX Codex: ##codex --steerable types codex-host behind codex's static
	// scrub; it starts the supervised app-server and execs the TUI on it. Like
	// exec-clean: no config, no daemon, no log.
	if len(os.Args) > 1 && os.Args[1] == "codex-host" {
		os.Exit(agentenv.CodexHostMain(os.Args[2:], os.Environ(), os.Stderr, agentenv.SysExec))
	}
	// T3-1: rysh's ACP client for one agent (##acp types it behind
	// exec-clean). Like exec-clean: no config, no daemon, no log.
	if len(os.Args) > 1 && os.Args[1] == "acp" {
		os.Exit(runACPMain(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	// The two ends of a network: proxy sandbox's bridge (gap01 slice 2). Like
	// exec-clean: no config, no daemon, no log.
	if len(os.Args) > 1 && os.Args[1] == "sandbox-bridge" {
		os.Exit(sandbox.BridgeMain(os.Args[2:], os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "sandbox-forward" {
		os.Exit(sandbox.ForwardMain(os.Args[2:], os.Stderr))
	}
	// CURSOR-GOV / KIRO-GOV: a governed Cursor or Kiro pane's hook runs inside its sandbox, where
	// the rysh dir and the host's ~/.rysh are hidden. Like exec-clean: no
	// config, no daemon, no log.
	if len(os.Args) > 2 && os.Args[1] == "hook" && hookUsesGateDir(os.Args[2:]) {
		os.Exit(runHookCmd(os.Args[1:]))
	}

	// Extract global flags before subcommand dispatch. These are accepted in any
	// position (before or after the subcommand) and are stripped from the args
	// handed to the command router.
	rawArgs := os.Args[1:]
	rawArgs, configPath := extractStringFlag(rawArgs, "--config")
	rawArgs, shared := extractBoolFlag(rawArgs, "--shared")
	rawArgs, upgrade := extractBoolFlag(rawArgs, "--upgrade")
	// --force answers the upgrade guard's question up front (see upgrade_guard.go).
	rawArgs, force := extractBoolFlag(rawArgs, "--force")
	args, logLevel := extractLogLevel(rawArgs)

	// Resolve --config to an absolute path and validate it exists. Making it
	// absolute ensures the spawned daemon (which inherits the caller's CWD) loads
	// the very same file.
	if configPath != "" {
		if abs, err := filepath.Abs(configPath); err == nil {
			configPath = abs
		}
		if _, err := os.Stat(configPath); err != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: config file not found: %s\n"), configPath)
			os.Exit(1)
		}
	}

	cfg := config.LoadFrom(configPath)
	cfg.ShareFirstTab = shared

	if logLevel != "" {
		if !logging.ValidLevel(logLevel) {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: invalid log level %q (valid: off, debug, info, warn, error)\n"), logLevel)
			os.Exit(1)
		}
		cfg.LogLevel = logLevel
	}

	logger := logging.Setup(cfg.LogLevel, cfg.SessionName)

	err := run(cfg, logger, args, configPath, shared, upgrade, force)
	// `##rysh restart` in the TUI: become `rysh attach <session> --upgrade
	// --force`, running whatever binary is on disk now (restart.go).
	var restart *restartRequest
	if errors.As(err, &restart) {
		err = reexecAttach(restart.session, configPath, logLevel)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), err)
		os.Exit(1)
	}
}

func run(cfg config.Config, logger *slog.Logger, args []string, configPath string, shared, upgrade, force bool) error {
	// Sweep the registry for orphaned daemons before handling any command, so a
	// dead-PID record or a wedged daemon (alive but no longer serving NATS, e.g.
	// the one that lingered for 8 days holding the NATS port) is cleaned up
	// rather than confusing attach/create/list. Skipped when this process IS the
	// daemon, and for commands that don't touch sessions.
	if len(args) > 0 && args[0] == "peer" && os.Getenv("RYSH_PEER_CONTEXT") != "" {
		return runPeerCmd(cfg, args)
	}
	maybeReapOrphans(cfg, logger, args)

	// Fail fast on a host that cannot allocate a PTY (native Windows). Every
	// pane is a PTY-backed shell, so a session would start, render, and then
	// fail on the first pane with a low-level error. Refusing up front with the
	// supported path is more honest than a broken session.
	if err := requirePTY(args); err != nil {
		return err
	}

	if len(args) == 0 {
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		// If a live session daemon exists, auto-attach to it.
		sessionName := cfg.SessionName
		if sessionName == "" {
			sessionName = "default"
		}
		cfg.SessionName = sessionName
		// Opening a session the OTHER front-end created is allowed — both drive
		// the same daemon — but the terminal cannot paint every surface the
		// desktop app can, so say what will look different before attaching.
		// Checked before both the attach-to-live and spawn-fresh paths.
		if rec, err := store.Get(sessionName); err == nil {
			notes, serr := session.EnsureCanOpen(rec, session.NormalizeSource(cfg.SessionSource))
			if serr != nil {
				return serr
			}
			printDegradations(rec, notes)
		}
		if rec, err := store.Get(sessionName); err == nil &&
			rec.PID > 0 && session.ProcessAlive(rec.PID) && rec.NATSPort > 0 {
			// Decide whether to restart the daemon (see maybeUpgradeDaemon).
			restart, derr := maybeUpgradeDaemon(cfg, upgrade, force, rec)
			if derr != nil {
				return derr
			}
			if restart {
				// Ask before killing live work — a restart takes every pane's
				// PTY with it (see upgrade_guard.go).
				if err := upgradeDaemon(store, sessionName, rec, force); err != nil {
					return fmt.Errorf("upgrade: %w", err)
				}
				// fall through to spawn a fresh daemon below
			} else {
				// Clean up stale TUI PIDs before attaching (allows multi-TUI).
				rec.CleanStalePIDs()
				_, _ = store.Upsert(rec)
				return runAttachUI(cfg, logger, store, rec)
			}
		}
		// No live daemon (or stopped for --upgrade) — spawn one and attach.
		h, err := spawnDaemon(sessionName, cfg.LogLevel, configPath, shared)
		if err != nil {
			return err
		}
		defer h.cleanup()
		rec, err := waitForSession(store, sessionName, daemonStartTimeout(), h)
		if err != nil {
			return daemonStartError(sessionName, err)
		}
		return runAttachUI(cfg, logger, store, rec)
	}

	// CLI equivalents of "##" system commands. Any of the rysh-command flags
	// (e.g. --cmd, --pane, --tab, --new, --agent, ...) routes here:
	//   rysh --cmd  --tab-id <t> --pane-id <p> "echo hailo"   == ##cmd echo hailo
	//   rysh --pane --pane-id <p> info                         == ##pane info
	// The flag names the rysh command; --session/--tab-id/--pane-id target the
	// session and pane; the remaining args form the command body.
	if name, ok := detectRyshCmd(args); ok {
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		sess, tabID, paneID, body := parseRyshArgs(args, name)
		if sess == "" {
			sess = cfg.SessionName
		}
		command := name
		if body != "" {
			command = name + " " + body
		}
		return cli.RyshCommand(store, sess, tabID, paneID, command)
	}

	switch args[0] {
	case "attach":
		if len(args) < 2 {
			return errors.New("attach requires a session name")
		}
		cfg.SessionName = args[1]
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		rec, err := store.Get(args[1])
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("session %q not found", args[1])
			}
			return err
		}
		// Attaching to the other front-end's session is allowed; report the
		// surfaces this front-end will render differently.
		notes, serr := session.EnsureCanOpen(rec, session.NormalizeSource(cfg.SessionSource))
		if serr != nil {
			return serr
		}
		printDegradations(rec, notes)
		// If the daemon is still alive, attach a TUI client to its NATS server.
		if rec.PID > 0 && session.ProcessAlive(rec.PID) && rec.NATSPort > 0 {
			// Decide whether to restart the daemon: the explicit --upgrade flag
			// forces it; otherwise the configured upgrade-on-attach mode decides
			// based on whether the live daemon's binary differs from this one.
			restart, derr := maybeUpgradeDaemon(cfg, upgrade, force, rec)
			if derr != nil {
				return derr
			}
			if restart {
				if err := upgradeDaemon(store, args[1], rec, force); err != nil {
					return fmt.Errorf("upgrade: %w", err)
				}
				// fall through to spawn a fresh daemon below
			} else {
				// Clean up stale TUI PIDs before attaching (allows multi-TUI).
				rec.CleanStalePIDs()
				_, _ = store.Upsert(rec)
				return runAttachUI(cfg, logger, store, rec)
			}
		}
		// Daemon is dead (or stopped for --upgrade) — spawn a fresh one
		// (will restore from KV) and attach.
		h, serr := spawnDaemon(args[1], cfg.LogLevel, configPath, shared)
		if serr != nil {
			return serr
		}
		defer h.cleanup()
		rec, err = waitForSession(store, args[1], daemonStartTimeout(), h)
		if err != nil {
			return daemonStartError(args[1], err)
		}
		return runAttachUI(cfg, logger, store, rec)
	case "restart":
		// rysh restart <session> — stop the daemon and start a fresh one from
		// this binary (always --upgrade --force). --from-daemon is passed by
		// `##rysh restart` inside the daemon: wait for it to finish replying.
		if len(args) < 2 {
			return errors.New("restart requires a session name")
		}
		var delay time.Duration
		for _, a := range args[2:] {
			if a == "--from-daemon" {
				delay = time.Second
			}
		}
		return restartSession(cfg, args[1], configPath, shared, delay)
	case "detach":
		if len(args) < 2 {
			return errors.New("detach requires a session name")
		}
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return detachSession(store, args[1])
	case "list-sessions":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return listSessions(store)
	case "install":
		return runRegistryInstall(cfg, args[1:])
	case "search":
		return runRegistrySearch(cfg, args[1:])
	case "update":
		return runRegistryUpdate(cfg, args[1:])
	case "list-packages":
		return runRegistryList(cfg)
	case "uninstall":
		return runRegistryUninstall(cfg, args[1:])
	case "eval":
		if len(args) > 1 && args[1] == "compare" {
			// design 127: exits directly, like `rysh run`, so the code reaches
			// the caller as decided (0 every planned run ran, 4 the cap stopped
			// runs, 1 an error).
			code, cerr := runEvalCompare(cfg, configPath, args[2:])
			if cerr != nil {
				fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), cerr)
			}
			os.Exit(code)
			return nil // unreachable; satisfies the compiler after os.Exit
		}
		if len(args) > 1 && args[1] == "suite" {
			// EVAL-SUITE: exits like compare (0 every case ran in full, 4 the
			// cap stopped runs, 1 a case failed to run).
			code, serr := runEvalSuite(cfg, configPath, args[2:])
			if serr != nil {
				fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), serr)
			}
			os.Exit(code)
			return nil // unreachable; satisfies the compiler after os.Exit
		}
		return runEval(cfg, configPath, args[1:])
	case "run":
		// CI mode (design 009): throwaway detached session, prompt-mode
		// execution, fail-closed exit codes. Exits the process directly so the
		// code reaches the CI runner exactly as decided (0 done, 1 error,
		// 2 partial-saved, 3 gate-blocked, 4 budget-exhausted, 5 timeout);
		// cleanup completes before returning.
		code, rerr := runRunCmd(cfg, configPath, args[1:])
		if rerr != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), rerr)
		}
		os.Exit(code)
		return nil // unreachable; satisfies the compiler after os.Exit
	case "stop":
		if len(args) < 2 {
			return errors.New("stop requires a session name")
		}
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return stopSession(store, args[1])
	case "delete-session":
		if len(args) < 2 {
			return errors.New("delete-session requires a session name")
		}
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		// Capture the session's workdir BEFORE deleting the record, then reap
		// any headless Chromiums the killed daemon leaves behind (the forced
		// kill skips actor shutdown, so HeadlessBrowserActor never closes its
		// browser).
		var browserRoot string
		if rec, err := store.Get(args[1]); err == nil && rec.Path != "" {
			browserRoot = browserinstance.RootDir(rec.Path)
		}
		if err := store.Delete(args[1]); err != nil {
			return err
		}
		if browserRoot != "" {
			if killed := cdp.SweepOrphanedHeadless(browserRoot); len(killed) > 0 {
				fmt.Printf("reaped %d orphaned headless browser(s)\n", len(killed))
			}
		}
		return nil

	case "send":
		// rysh send <session-name> <input> [--pane <pane-id>] [--mode shell|prompt]
		// With --host <ssh-host> it runs on another machine over ssh (SC-E10).
		if sendHasHost(args) {
			code, serr := runRemoteSend(args, os.Stdout, os.Stderr)
			if serr != nil {
				fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), serr)
			}
			os.Exit(code)
			return nil
		}
		if len(args) < 3 {
			return errors.New(progname.Rewrite("usage: rysh send <session-name> <input> [--pane <pane-id>] [--mode shell|prompt]"))
		}
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		sessName := args[1]
		inputText := args[2]
		paneID := flagVal(args[3:], "--pane")
		mode := flagVal(args[3:], "--mode")
		return cli.PaneSendInput(store, sessName, paneID, inputText, mode)

	case "notify":
		// rysh notify test — one synthetic needs-you alert through the
		// configured sinks (gap02 / G6).
		return runNotifyCmd(cfg, args, os.Stdout)

	case "agents":
		// rysh agents — Claude Code, Codex, OpenCode, Cursor's agent, Grok
		// Build, Kiro, Antigravity, Pi, Muse Code and fx: installed, logged in,
		// and how the proxy covers each (SC-E1, T3-1, T3-1b).
		runAgentsCmd(context.Background(), os.Stdout, agentcli.DefaultDeps())
		// ACP-ANY: the ACP profiles ##<name> runs (design 136).
		runACPProfileRows(os.Stdout, cfg, agentcli.DefaultDeps())
		return nil

	case "stop-all":
		// rysh stop-all --host <ssh-host> — ##agents stop-all on another
		// machine over ssh (SC-E3).
		code, serr := runStopAllHost(args, os.Stdout, os.Stderr)
		if serr != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), serr)
		}
		os.Exit(code)
		return nil

	case "crash-report":
		// rysh crash-report send <file>: a report the desktop app built (design
		// 154). See crash_report_cmd.go.
		if err := runCrashReportCmd(args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(crashReportExitCode(err))
		}
		return nil

	case "privacy":
		// rysh privacy — local-only mode and every path to a rysh server
		// (SC-E9). Names and states only.
		runPrivacyCmd(cfg, os.Stdout)
		return nil

	case "service":
		// rysh service install|uninstall|status — a launchd/systemd unit that
		// keeps a session running across logout and reboot (gap02 slice 2).
		// Prints unless --write; never loads or unloads anything.
		env, err := defaultServiceEnv()
		if err != nil {
			return err
		}
		return runServiceCmd(cfg, args, env)

	case "remote-serve":
		// rysh remote-serve [--session <name>] — the far end of `##remote add`
		// (design 070): framed JSON on stdio, run by the local rysh over ssh.
		return runRemoteServeCmd(cfg, args)

	case "exec":
		// rysh exec [flags] -- '##<command>' — the generic door into the ##
		// language, replacing the hand-maintained --<name> allowlist. See
		// exec_cmd.go (design 021 §3.3).
		return runExecCmd(cfg, args)

	case "login":
		// rysh login [--server <url>]: sign this computer in through the
		// browser and keep the sign-in per user (PD-CLI-LOGIN). See login_cmd.go.
		if err := runLoginCmd(args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return nil
	case "sandbox":
		// rysh sandbox …: rysh Sandboxes from a shell (rr-order-154 C10). exec
		// exits with the remote command's code. See sandbox_cmd.go.
		code, serr := runSandboxCmd(cfg, args)
		if serr != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), serr)
		}
		os.Exit(code)
		return nil
	case "uses":
		// rysh uses [--json]: the use-case dashboard's list (UX-8, design 150).
		// See uses_cmd.go.
		code, uerr := runUsesCmd(cfg, args)
		if uerr != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), uerr)
		}
		os.Exit(code)
		return nil
	case "steer":
		// rysh steer --pane-id <id> -- <text>: a message into a running turn
		// without stopping it (rr-order-154 C6). See steer_cmd.go.
		if err := runSteerCmd(cfg, args); err != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), err)
			os.Exit(steerExitCode(err))
		}
		return nil

	case "ansa":
		// rysh ansa send <@name|pane-id> -- <text> — route through the session
		// router WITHOUT focusing a pane or echoing into one. Deliberately not
		// the generated `rysh --ansa` alias, which goes through the ## path and
		// does both. See ansa_cmd.go.
		return runAnsaCmd(cfg, args)

	case "fleet":
		// rysh fleet ls|show|register|state|member|forget — the session's fleet
		// registry (design 028 §6.5). The surface fleetctl reads and writes;
		// the manifest under .rysh/fleet/ is a cache, not the truth. See
		// fleet_cmd.go.
		return runFleetCmd(cfg, args)

	case "mates", "heymates", "family":
		// rysh mates ls|show|chat|watch|login|logout|serve|apply — heymates
		// (design 093) from the terminal: a client of rysh-server's /api/mates.
		// See family_cmd.go. `mates` is the name (hm-order-010); `heymates` and
		// `family` stay working aliases: the hosted runner still execs
		// `rysh_local family apply|serve` from a digest-pinned image.
		return runFamilyCmd(cfg, args)

	case "meeting":
		return runMeetingCmd(cfg, args)
	case "peer-agent":
		if len(args) != 2 {
			return fmt.Errorf("peer-agent requires its local execution file")
		}
		return coord.RunAgent(args[1])
	case "peer":
		return runPeerCmd(cfg, args)

	case "skills":
		// rysh skills status|install|update|remove — the bundled rysh skills
		// in ~/.claude/skills and the Codex skills dir (row SK). See
		// skills_cmd.go.
		return runSkillsCmd(cfg, args, os.Stdout)

	case "usage":
		// rysh usage history [--days 7|30|90 | --hours 24] [--by
		// model|workspace|day] [--json] [--csv PATH] and rysh usage limits:
		// this machine's own agent-harness usage records (design 096 H-4,
		// T3-6), priced with the config's usage.pricing. See
		// usage_history_cmd.go.
		applyUsagePricing(cfg.Usage.Pricing)
		return runUsageHistory(args, usagehist.DefaultOptions(), os.Stdout)

	case "board":
		// rysh board post [--as <pane-id>] -- <text> — post to the agents
		// board WITHOUT focusing anything or echoing into a pane. Deliberately
		// not the generated `rysh --board` alias, which goes through the ##
		// path and does both. See board_cmd.go (design 025 §4).
		return runBoardCmd(cfg, args)

	case "cron":
		// rysh cron apply <job-name> <file> — the non-interactive half of
		// `##cron edit <name>`, chained onto $EDITOR's exit so a saved edit
		// applies without round-tripping the file's raw content through the
		// "##" command parser. See cron_cmd.go.
		return runCronCmd(cfg, args)

	case "schedule":
		// rysh schedule <##cron args> — top-level alias of ##cron (gap06).
		// See schedule_cmd.go.
		return runScheduleCmd(cfg, args)

	case "prompts":
		// rysh prompts <##prompts args> — alias of ##prompts (PROMPT-LIB,
		// root design 150). See prompts_cmd.go.
		return runPromptsCmd(cfg, args)

	case "trigger":
		// rysh trigger <##trigger args> — signed loopback webhooks that start
		// an @agent or prompt (gap06). See schedule_cmd.go.
		return runTriggerCmd(cfg, args)

	case "script":
		// rysh script <file.rysh> [args...] — run a bash script in which ##
		// lines are rysh commands. See script_cmd.go (design 021).
		return runScriptCmd(cfg, args)

	case "prompt":
		// rysh prompt -- '<text>' — submit a prompt to a RUNNING session's pane
		// and block until the turn ends. See prompt_cmd.go (design 021 §3.7).
		return runPromptCmd(cfg, args)

	case "hook":
		// rysh hook emit --rysh-dir <d> — called by a bridged claude pane's
		// hooks; exit 2 refuses a tool call. See hook_cmd.go (gap G8).
		os.Exit(runHookCmd(args))
		return nil

	case "undo":
		// rysh undo [--pane-id <p>] [--to <n> | --list] — put back the files
		// the agent's last turn changed. See undo_cmd.go (gap G7).
		return runUndoCmd(cfg, args)

	case "wait":
		// rysh wait --pane-id <p> --until idle|needs-you|exited|any — block
		// until a pane reaches a state, from outside the daemon. See
		// wait_cmd.go (design 069).
		code, werr := runWaitCmd(cfg, args)
		if werr != nil {
			fmt.Fprintf(os.Stderr, progname.Rewrite("rysh: %v\n"), werr)
		}
		if code != 0 {
			os.Exit(code)
		}
		return nil

	case "screen":
		// rysh screen --pane-id <p> [--json] — a pane's current screen rows.
		return runScreenCmd(cfg, args)
	case "keys":
		// rysh keys --pane-id <p> --b64 <bytes> — raw keys into a pane.
		return runKeysCmd(cfg, args)
	case "chats":
		// rysh chats search <query> [...] — search what was said (= ##search).
		return runChatsCmd(cfg, args[1:])

	case "web":
		// rysh web start|stop <session> — design 007's top-level entry to the
		// in-daemon web viewer; see web_cmd.go.
		return runWebCmd(cfg, args)

	// --- Forge: API spec → governed agent tools / SDKs / docs / MCP server ---

	case "forge":
		return runForgeCommand(args[1:])

	// --- Entity management CLI commands ---

	case "tab":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return runTabCommand(store, args[1:])

	case "lane":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return runLaneCommand(store, args[1:])

	case "pane-group":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return runPaneGroupCommand(store, args[1:])

	case "pane":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return runPaneCommand(store, args[1:])

	case "stacked-pane":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return runStackedPaneCommand(store, args[1:])

	case "pipeline":
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		return runPipelineCommand(store, args[1:])

	case "create":
		// rysh create <session-name> [--detached|-d]
		// In detached mode the daemon is spawned and left running headlessly;
		// control returns to the shell prompt instead of attaching a TUI.
		createArgs := args[1:]
		detached := hasFlag(createArgs, "--detached", "-d")
		positional := positionalArgs(createArgs)
		if len(positional) < 1 {
			return errors.New("create requires a session name")
		}
		sessionName := positional[0]
		cfg.SessionName = sessionName
		store, err := session.NewStore(cfg)
		if err != nil {
			return err
		}
		// Refuse to create if a session with that name already exists and is alive.
		if rec, err := store.Get(sessionName); err == nil {
			if rec.PID > 0 && session.ProcessAlive(rec.PID) {
				return fmt.Errorf(progname.Rewrite("session %q is still running (PID %d, state: %s); use \"rysh attach %s\" to reattach or \"rysh stop %s\" to stop it"), sessionName, rec.PID, rec.State, sessionName, sessionName)
			}
			return fmt.Errorf(progname.Rewrite("session %q already exists (state: %s); use \"rysh attach %s\" to reattach or \"rysh delete-session %s\" to remove it"), sessionName, rec.State, sessionName, sessionName)
		}
		// Spawn daemon process.
		h, err := spawnDaemon(sessionName, cfg.LogLevel, configPath, shared)
		if err != nil {
			return err
		}
		defer h.cleanup()
		rec, err := waitForSession(store, sessionName, daemonStartTimeout(), h)
		if err != nil {
			return err
		}
		if detached {
			// Detached mode: leave the daemon running headlessly and return to
			// the shell prompt without attaching a TUI — once its workspace
			// answers, so a script or ##command run next is not lost.
			if err := waitForWorkspace(rec, daemonStartTimeout(), h); err != nil {
				return err
			}
			fmt.Printf(progname.Rewrite("[created session %q in detached mode (PID %d); attach with \"rysh attach %s\"]\n"), sessionName, rec.PID, sessionName)
			return nil
		}
		return runAttachUI(cfg, logger, store, rec)

	case "connect":
		// Company connect (design 037): claim a dashboard connect code, write
		// the company workspace, open it. --json for the desktop app.
		return runConnect(cfg, logger, args[1:])
	case "mcp":
		// rysh mcp serve [--session <name>] [--allow-write] — a stdio MCP
		// server for this session, for outside clients (design 067).
		return runMCPCmd(cfg, args)
	case "company":
		// The bound company at the shell, and as a stdio MCP server for agents
		// (design 037, second cut): `rysh company status|orders|…|mcp`.
		return runCompanyCLI(cfg, args[1:])
	case "onboard":
		// Guided first-run wizard: provider + key (validated), optional first
		// humanoid, start hand-off. Flag-driven fallback for scripts/no-TTY.
		return runOnboard(cfg, configPath, args[1:], logger)

	case "import":
		// rysh import <source> [file] — tmux, Zellij, Warp, iTerm2, MCP and
		// Claude Code setups into rysh (design 065). Preview by default;
		// --apply writes behind a backup that --undo restores. See
		// import_cmd.go.
		return runImportCmd(args[1:])

	case "policy":
		// rysh policy check — dry-run a PR's policy file against its base
		// (POLICY-CODE). See policy_check_cmd.go.
		return runPolicyCmd(args[1:])

	case "doctor":
		// Diagnostics: provider / channels / daemon / config checks, each
		// PASS/WARN/FAIL with a one-line fix. Non-zero exit iff any FAIL.
		return runDoctor(cfg, configPath, args[1:])

	case "channel":
		// Channel plugin management: install / list / remove out-of-process
		// channel plugins (openclaw_roadmap design 002, WS2 P1-P3).
		return runChannelCmd(cfg, args[1:])

	case setupCommand:
		// Guided remote setup (E33 G9): provider → chat app → bot steps →
		// hidden token → validate → owner → daemon → verify → binding summary.
		return runSetup(cfg, configPath, args[1:])

	case "crew":
		// Role agents with a scheduled task in one line (CREW-ID).
		return runCrew(cfg, args[1:], os.Stdout)
	case "assistant":
		// Personal assistant mode: one-command single-user always-on humanoid
		// profile with fail-closed safety defaults (design 007, WS7 PM1-PM3).
		return runAssistant(cfg, configPath, args[1:])

	case "daemon":
		// Internal: spawned by spawnDaemon(). Runs the backend (NATS + actors)
		// headlessly; TUI clients attach/detach independently.
		if len(args) < 2 {
			return errors.New("daemon requires a session name")
		}
		cfg.SessionName = args[1]
		return runDaemon(cfg, logger, configPath)

	case "version", "--version", "-V":
		fmt.Printf(progname.Rewrite("rysh %s (commit: %s, built: %s)\n"), version, commit, date)
		return nil
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		return fmt.Errorf(progname.Rewrite("unknown command: %s\nRun \"rysh help\" for usage"), args[0])
	}
}

// runDaemon runs the backend (NATS server + actors + PTYs) as a headless
// daemon process. It is spawned by spawnDaemon() and blocks until SIGTERM/SIGINT.
// TUI clients attach and detach independently via runAttachUI().
func runDaemon(cfg config.Config, logger *slog.Logger, configPath string) error {
	// First, before anything can start a child process: take the control
	// door's secret handover out of the environment (web/control_secret.go).
	// The value is never logged; a refused file keeps the door closed.
	if err := web.TakeControlSecretHandover(); err != nil {
		logger.Warn("web control door: secret handover refused; the door stays closed", "err", err)
	}
	// NOTE: goHeadless() is deferred until after critical init so that errors
	// are visible if the daemon is run directly from a terminal for debugging
	// (e.g. ./rysh daemon test4).

	msg.InitMsgLog(cfg.LogMessages)
	startPprof(logger)

	sessionName := cfg.SessionName
	if sessionName == "" {
		sessionName = "default"
	}
	msg.SetSessionPrefix(sessionName)
	// SC-C3: the hosted agent API's tool set (off unless upstream.agent_api).
	wireAgentAPITools(cfg, sessionName)

	// Row SK: the bundled rysh skills, on first run and after an upgrade, and
	// RYSH_SKILLS_DIR for every pane — before any pane starts.
	autoInstallSkills(cfg, logger)

	// Make the session aware of where its configuration and rysh state live.
	// cfg.ConfigFile / cfg.RyshDir were resolved during config.Load using the
	// search order: <cwd>/rysh.config.yaml, <cwd>/.rysh/rysh.config.yaml,
	// ~/.rysh/rysh.config.yaml. Ensure the rysh dir exists so downstream
	// consumers can rely on it, and surface the decision in the daemon log.
	if cfg.RyshDir != "" {
		if err := os.MkdirAll(cfg.RyshDir, 0o755); err != nil {
			logger.Warn(progname.Rewrite("rysh: could not create rysh dir"), "rysh_dir", cfg.RyshDir, "err", err)
		}
	}
	logger.Info(progname.Rewrite("rysh: resolved config"),
		"config_file", cfg.ConfigFile, "rysh_dir", cfg.RyshDir, "session", sessionName)

	// Arm the crash log BEFORE anything that can panic, and well before
	// goHeadless() takes fd 2 away. Without this a panic in any goroutine exits
	// the process with status 2 and writes its report to /dev/null, which is the
	// entire reason repeated daemon deaths on this session were undiagnosable:
	// the supervisor logged `code=2 signal=null` and there was nothing else,
	// anywhere, to read. See crashlog.go.
	crashLog, noteCrashLog := installCrashLog(cfg.RyshDir, sessionName)
	if crashLog != "" {
		logger.Info(progname.Rewrite("rysh: crash log armed"), "path", crashLog)
	}

	// Reap headless Chromiums orphaned by a previous daemon that died without
	// actor shutdown (force-kill, crash) — mirrors the orphaned-daemon sweep.
	if killed := cdp.SweepOrphanedHeadless(browserinstance.RootDir(daemonWorkDir(cfg))); len(killed) > 0 {
		logger.Info(progname.Rewrite("rysh: reaped orphaned headless browsers"), "pids", killed)
	}

	store, err := session.NewStore(cfg)
	if err != nil {
		return err
	}

	// Either front-end may serve either kind of session — the daemon is the
	// same either way — so this is no longer a refusal. What it still owns is
	// PROVENANCE: Source records which front-end created the session, is stamped
	// once, and must survive every later daemon. Restamping it with the current
	// invocation's front-end would relabel an app-created session "cli" the
	// first time the terminal restarted it, and the terminal would then stop
	// explaining why its web panes are placeholders.
	recordSource := session.NormalizeSource(cfg.SessionSource)
	if existing, gerr := store.Get(sessionName); gerr == nil {
		if _, serr := session.EnsureCanOpen(existing, recordSource); serr != nil {
			return serr
		}
		if existing.Source != "" {
			recordSource = existing.Source
		}
	}

	b, err := bus.New(bus.Config{
		Mode:        cfg.NATS.Mode,
		URL:         cfg.NATS.URL,
		DataDir:     cfg.NATS.DataDir,
		SessionName: cfg.SessionName,
		Port:        cfg.NATS.Port,
		// The project root, as in the session record below: a guest compares it
		// with its host's, and an owner answers it (design 028 §9 limit 7).
		Workspace:         mustGetwd(),
		RefuseForeignHost: daemonRefusesForeignHost(cfg),
	})
	if err != nil {
		return fmt.Errorf("start nats bus: %w", err)
	}
	defer b.Close()

	daemonVer, daemonHash := binaryIdentity()
	// The record Path is the session's project root (the daemon's cwd, where
	// rysh.config.yaml lives). It is reused as the cwd to respawn the daemon
	// (session.SpawnDaemon). The pane working directory is per-workspace and is
	// NOT the session Path.
	// The bus's store, absolute, for sandboxes to hide (design 101 PM-3b):
	// bus.New falls back to <cwd>/.rysh/nats when none is configured.
	natsDataDir := cfg.NATS.DataDir
	if natsDataDir == "" {
		natsDataDir = filepath.Join(mustGetwd(), ".rysh", "nats")
	}
	if abs, aerr := filepath.Abs(natsDataDir); aerr == nil {
		natsDataDir = abs
	} else {
		natsDataDir = ""
	}
	record := session.Record{
		Name:        cfg.SessionName,
		Path:        mustGetwd(),
		State:       "detached",
		PID:         os.Getpid(),
		PIDStart:    selfStart(),
		NATSPort:    b.ClientPort(),
		NATSDataDir: natsDataDir,
		Version:     daemonVer,
		BinHash:     daemonHash,
		ConfigFile:  cfg.ConfigFile,
		RyshDir:     cfg.RyshDir,
		Source:      recordSource,
	}
	if _, err := store.Upsert(record); err != nil {
		return err
	}

	// Critical init done — session record written, waitForSession can find us.
	// Now go headless so the daemon survives terminal close.
	goHeadless()

	// On exit, mark stopped.
	defer func() {
		// This marker is what separates the three deaths that the supervisor
		// reports identically. It is written only on an ORDERLY return from
		// runDaemon, so in the crash log: header + "clean shutdown" = the daemon
		// was asked to stop (code=0); header + a runtime crash report = it
		// panicked (code=2); header + nothing at all = it was killed outright
		// (SIGKILL) and never got to run this.
		noteCrashLog("clean shutdown")
		record.State = "stopped"
		record.PID = 0
		_, _ = store.Upsert(record)
	}()

	// Keep the boot Upsert's guarantee standing for the daemon's whole
	// lifetime: heal the record if anything clobbers it while we live. The
	// guard's stop (registered after the mark-stopped defer above, so it runs
	// first — LIFO) waits out any in-flight check, so shutdown can mark the
	// record stopped without being raced.
	stopRecordGuard := startSessionRecordGuard(store, record, sessionRecordGuardInterval, logger)
	defer stopRecordGuard()

	// Restore pipeline prompts from KV if available.
	if plKV := b.PipelineKV(); plKV != nil {
		_ = pipeline.RestoreFromKV(plKV)
	}

	// Spawn the WorkspaceActor via the proto.actor ActorSystem.
	agSetup := agentic.NewSetup(cfg, b.PipelineKV())
	if agSetup == nil {
		agSetup = agentic.NewSetupAlwaysOn(cfg, b.PipelineKV())
	}
	// Session teardown: cancel every live forge streaming session (gRPC
	// server-streaming / GraphQL subscriptions) so no stream outlives the
	// daemon session that started it. Scoped instances are already torn down
	// by teardownScope; this covers globally-enabled integrations.
	if agSetup.Forge != nil {
		defer agSetup.Forge.Close()
	}

	// Layer in the externalised prompts from rysh-cli-agent-prompts/. This
	// supersedes the in-package fallback consts, assembles the full system
	// prompt (default + project memory + env block + todo guidance), and
	// pushes sub-agent / compaction prompt overrides into rysh-shared.
	{
		workDir, _ := os.Getwd()
		// Reusable reloader closure used by SIGHUP and ##agent reload-prompts
		// (follow-up 2b). Captures the workDir from startup time.
		loadFresh := func() *agentic.Prompts {
			ReloadPromptStore()
			return &agentic.Prompts{
				Default:             LoadPrompt("system_default.md"),
				TodoGuidance:        LoadPrompt("system_todo_guidance.md"),
				EnvBlockTemplate:    LoadPrompt("system_env_block.md"),
				EmailGovernance:     LoadPrompt("system_email_governance.md"),
				SubAgent:            LoadPrompt("system_sub_agent.md"),
				CompactionSummarize: LoadPrompt("system_compaction_summarize.md"),
			}
		}
		agSetup.PromptReloader = loadFresh
		agSetup.ApplyPrompts(loadFresh(), workDir)
	}

	// Wire the in-process metrics sink. Shared across every orchestrator
	// created through this Setup. ##agent metrics dumps it. Follow-up 3b.
	// When the [metrics] flag is on, fan out to a Prometheus sink too and
	// serve it on /metrics; the in-process sink stays primary so ##agent
	// metrics is unaffected.
	{
		inproc := metrics.New()
		if cfg.MetricsEnabled {
			prom := metrics.NewPrometheus()
			agSetup.Metrics = metrics.NewMulti(inproc, prom)
			stopMetrics := startMetricsServer(cfg.MetricsListen, prom.Handler())
			defer func() {
				sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = stopMetrics(sctx)
				scancel()
			}()
		} else {
			agSetup.Metrics = inproc
		}
	}

	// Follow-up 6b: surface live MCP server restart state to the TUI. The
	// manager fires a StatusEvent on every transition; forward it as
	// MsgMCPStatus on the session-global mcp.status subject, which the TUI
	// footer renders. Installed BEFORE Bootstrap so the initial connect wave
	// and the heartbeat both report.
	if agSetup.MCP != nil {
		pub := b.Publisher()
		agSetup.MCP.SetStatusEmitter(func(ev mcp.StatusEvent) {
			_ = pub.Send(msg.T("mcp", "status"), &msg.MsgMCPStatus{
				Server:  ev.Server,
				Phase:   string(ev.Phase),
				Attempt: ev.Attempt,
				Max:     ev.Max,
				Detail:  ev.Detail,
			})
		})
	}

	// Connect to configured MCP servers (.rysh/mcp.json) and register their
	// tools into the shared registry BEFORE the farm spawns any pane — panes
	// clone the registry at creation, so this ordering makes MCP tools visible
	// to every pane and agent. Bounded internally; a down server is skipped.
	{
		mcpCtx, mcpCancel := context.WithTimeout(context.Background(), 45*time.Second)
		agSetup.BootstrapMCP(mcpCtx)
		mcpCancel()
	}

	// Enable Forge integrations (.rysh/forge) marked enabled, registering their
	// generated tools into the shared registry before any pane clones it.
	{
		fCtx, fCancel := context.WithTimeout(context.Background(), 30*time.Second)
		agSetup.BootstrapForge(fCtx)
		fCancel()
	}

	// ABLA — the agents-board listener (design 025 / 026). Session-scoped and
	// always on, spawned at the actor-system ROOT and BEFORE the workspace farm,
	// because it has to be listening before anything exists that could post.
	//
	// It is the fix for a defect that made the board quietly useless: collection
	// and persistence used to live in the TUI, so nothing was heard and nothing
	// was written while no TUI had a board open — which is the normal state of a
	// session. ABLA collects; a TUI only reads.
	//
	// SpawnNamed, not Spawn: the name is what makes it a singleton, so a second
	// spawn fails loudly instead of silently double-recording every post. A
	// failure here is logged, not fatal — a session must still start when its
	// monitoring view cannot.
	ablaActor := actors.NewAgentBoardListenerActor(b.Conn(), b.Codecs(), b.BoardKV())
	ablaProps := actor.PropsFromProducer(func() actor.Actor { return ablaActor })
	if _, aerr := b.ActorSystem().Root.SpawnNamed(ablaProps, "agent-board-listener"); aerr != nil {
		slog.Warn(progname.Rewrite("rysh: agents-board listener not started; the board will not record"),
			"err", aerr)
	}

	// Board courier (design 050, polling-stream): delivers board commands into
	// each recipient agent's own session — claude inbox socket, codex queue —
	// never through the pane's keyboard. Singleton by name, beside ABLA; a
	// failure is logged, not fatal.
	courierActor := actors.NewBoardCourierActor(b.Conn(), b.Codecs(), b.Publisher())
	courierProps := actor.PropsFromProducer(func() actor.Actor { return courierActor })
	if _, cerr := b.ActorSystem().Root.SpawnNamed(courierProps, "board-courier"); cerr != nil {
		slog.Warn(progname.Rewrite("rysh: board courier not started; board commands will not be delivered"),
			"err", cerr)
	}

	// Company follower (design 037): a session bound to an AI-native company
	// keeps its snapshot fresh daemon-side, so the terminal and the desktop
	// app both attach to a session that already knows its company. Singleton
	// by name; a failure is logged, not fatal.
	if cfg.Company.Enabled() {
		companyActor := actors.NewCompanyActor(b.Conn(), b.Publisher(), cfg.Company, cfg.Upstream)
		companyProps := actor.PropsFromProducer(func() actor.Actor { return companyActor })
		if _, cerr := b.ActorSystem().Root.SpawnNamed(companyProps, "company"); cerr != nil {
			slog.Warn(progname.Rewrite("rysh: company follower not started; the company view will be empty"), "err", cerr)
		}
	}

	// AFA — the agent-fleet registry (design 028 §6.5). Root-spawned beside
	// ABLA and BEFORE the workspace farm, for the same reason: `fleetctl` may
	// register a fleet before any workspace has finished starting, and a
	// registration that arrives before the registry is listening is a fleet
	// nothing knows about.
	//
	// SpawnNamed makes it a singleton. Two registries would each answer queries
	// from their own half of the truth, which is worse than none — a caller
	// would see a fleet appear and disappear depending on which one replied.
	fleetActor := actors.NewAgentFleetActor(b.Conn(), b.Codecs(), b.FleetKV())
	// The status scout (design 056) runs the session's own claude CLI.
	fleetActor.SetScoutCommand(cfg.ClaudeCommand)
	fleetProps := actor.PropsFromProducer(func() actor.Actor { return fleetActor })
	if _, ferr := b.ActorSystem().Root.SpawnNamed(fleetProps, "agent-fleet"); ferr != nil {
		slog.Warn(progname.Rewrite("rysh: fleet registry not started; fleets will not be tracked"),
			"err", ferr)
	}

	// The fleet board (design 030 §9.2, W2): one row per registered fleet,
	// kept beside the AFA it reads. Singleton by name; a failure is logged,
	// not fatal — a session must start when its monitoring view cannot.
	fleetBoardActor := actors.NewFleetBoardActor(b.Conn(), b.Codecs(), b.FleetBoardKV())
	fleetBoardProps := actor.PropsFromProducer(func() actor.Actor { return fleetBoardActor })
	if _, fberr := b.ActorSystem().Root.SpawnNamed(fleetBoardProps, "fleet-board"); fberr != nil {
		slog.Warn(progname.Rewrite("rysh: fleet board not started; fleet rows will not be kept"), "err", fberr)
	}

	// The WorkspaceFarmActor is the session root. It spawns one WorkspaceActor
	// per workspace (config-defined, falling back to a single workspace) and
	// keeps exactly one active at a time. The session-scoped ws.* subjects are
	// owned by whichever WorkspaceActor is currently active, so the TUI and the
	// rest of the system are unchanged. Subscription limits are enforced
	// per-workspace: each WorkspaceActor builds its own limits checker from its
	// resolved upstream config (its own api_key) and fetches limits in the
	// background.
	farmActor := actors.NewWorkspaceFarmActor(
		cfg,
		b.Publisher(),
		agSetup,
		b.Conn(),
		b.WorkspaceKV(),
		b.PaneKV(),
		b.AgentKV(),
		b.SecretKV(),
		b.VariableKV(),
		sessionName,
		configPath,
	)
	farmActor.SetGuestOf(b.GuestOf)
	farmProps := actor.PropsFromProducer(func() actor.Actor { return farmActor })
	farmPID, err := b.ActorSystem().Root.SpawnNamed(farmProps, "workspace-farm")
	if err != nil {
		return fmt.Errorf("spawn workspace farm actor: %w", err)
	}

	// Follow-up item 2: SIGHUP triggers prompt hot-reload through the same
	// reloader the ##agent reload-prompts command uses (item 2b). The
	// SIGHUP path here ONLY updates the Setup; broadcasting MsgReloadPrompts
	// to active pane / agent / humanoid actors is owned by the workspace
	// command path (which has the actor topology to enumerate).
	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	go func() {
		for range hupCh {
			agSetup.Reload() // re-reads disk, applies to Setup; in-flight actors keep their snapshot
			slog.Info(progname.Rewrite("rysh: prompt store reloaded via SIGHUP"), "files", len(PromptInventory()))
		}
	}()

	// Follow-up 2b: when a prompt override directory is configured, watch it and
	// auto-reload on edit (debounced). The watcher only publishes a trigger to
	// ws.inbox; the active WorkspaceActor runs the same reload + broadcast as
	// ##agent reload-prompts, so a stale-prompt edit takes effect on the next
	// user prompt without a manual command or SIGHUP. No-op when no override dir.
	if dir := PromptOverrideDir(); dir != "" {
		pub := b.Publisher()
		onReload := func() {
			_ = pub.Send(msg.T("ws", "inbox"), &msg.MsgReloadPromptsRequest{Reason: "fsnotify"})
		}
		if stopWatch, werr := startPromptWatcher(dir, onReload); werr != nil {
			slog.Warn(progname.Rewrite("rysh: prompt auto-reload watcher disabled"), "dir", dir, "err", werr)
		} else if stopWatch != nil {
			defer stopWatch()
			slog.Info(progname.Rewrite("rysh: prompt auto-reload watching"), "dir", dir)
		}
	}

	// gap02 (G6): tell the user, through the sinks they configured, when a
	// pane in this session needs them and no one has answered (opt-in).
	if stopNotify := startNeedsYouNotifier(cfg, sessionName, b.ClientPort(), logger); stopNotify != nil {
		defer stopNotify()
	}

	// Block until shutdown signal (SIGTERM from "rysh stop" / "rysh delete-session").
	shutdownCh := make(chan os.Signal, 1)
	signal.Notify(shutdownCh, syscall.SIGTERM, syscall.SIGINT)
	<-shutdownCh

	// Stop the actor tree before returning, and WAIT for it. Pane state is
	// written to KV either by the 2s-gated maybePersist — which only runs when
	// a client requests a snapshot — or by each actor's *actor.Stopping
	// handler. A detached session with no TUI attached gets no snapshot
	// requests at all, so Stopping is its ONLY chance to persist: returning
	// straight from the signal silently dropped every pending write, which is
	// how `##pane model` and `##pane name` came back empty after a restart
	// despite both being marked persistent.
	//
	// StopFuture cascades through the tree (farm → workspaces → tabs → lanes →
	// groups → panes), so each pane's flushKV runs. The timeout bounds a wedged
	// actor: `rysh stop` SIGKILLs after ~1s anyway, so waiting longer here would
	// only trade a clean flush for a hard kill.
	if farmPID != nil {
		if err := b.ActorSystem().Root.StopFuture(farmPID).Wait(); err != nil {
			slog.Warn(progname.Rewrite("rysh: actor tree did not stop cleanly; some pane state may not be persisted"), "err", err)
		}
	}

	return nil
}

// runAttachUI connects a TUI-only client to an already-running session daemon.
// The daemon owns the NATS server and actors; this process only drives the TUI.
func runAttachUI(cfg config.Config, logger *slog.Logger, store *session.Store, rec session.Record) error {
	msg.InitMsgLog(cfg.LogMessages)

	// Set the NATS subject prefix to the session name.
	sessionName := cfg.SessionName
	if sessionName == "" {
		sessionName = "default"
	}
	msg.SetSessionPrefix(sessionName)

	// Connect to the session's existing NATS server (external mode).
	//
	// SessionName is NOT optional here, and F-23 is what it costs to omit it.
	// bus.New derives every KV bucket from it (`rysh-board-<session>`, …) and
	// falls back to "default" when it is empty, so an attaching TUI silently
	// opened rysh-board-DEFAULT while the daemon wrote rysh-board-<session>.
	// Subjects were unaffected — they come from SetSessionPrefix above — so the
	// live tail worked and only the restore was dead: the board rendered posts
	// that arrived while you watched and no history at all, over an empty
	// bucket, while displaying "Nothing posted yet."
	//
	// It is passed the SAME `sessionName` the subject prefix is built from,
	// deliberately. The defect existed because one fact had two sources; giving
	// them one source is the fix, not remembering to update both.
	b, err := bus.New(bus.Config{
		Mode:        "external",
		URL:         fmt.Sprintf("nats://127.0.0.1:%d", rec.NATSPort),
		SessionName: sessionName,
		Attach:      true,
	})
	if err != nil {
		return fmt.Errorf("connect to session %q: %w", rec.Name, err)
	}
	defer b.Close()

	// Register this TUI PID in the session record.
	myPID := os.Getpid()
	rec.AddTUIPID(myPID)
	rec.State = "running"
	_, _ = store.Upsert(rec)

	if notice := config.UntrustedNotice(cfg); notice != "" {
		fmt.Fprintln(os.Stderr, notice+" Review it: ##ws trust") // WT-3; also shown in the TUI
	}
	model, err := tui.NewModel(cfg, logger, b)
	if err != nil {
		return fmt.Errorf(progname.Rewrite("failed to initialize rysh: %w"), err)
	}

	program := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion())

	// SIGUSR1 handler for external detach (Unix only; no-op on Windows).
	stopDetach := setupDetachSignal(program)
	defer stopDetach()

	finalModel, err := program.Run()

	if err != nil {
		return fmt.Errorf("run ui: %w", err)
	}

	// Unregister this TUI PID on exit.
	// Re-read the record to avoid clobbering other TUI PID changes.
	if latest, err := store.Get(rec.Name); err == nil {
		latest.RemoveTUIPID(myPID)
		latest.CleanStalePIDs()
		if len(latest.TUIPIDs) == 0 {
			// Last TUI detached — mark session as detached.
			latest.State = "detached"
		}
		// else: other TUIs still attached, keep state as "running".
		_, _ = store.Upsert(latest)
	}

	if m, ok := finalModel.(tui.Model); ok && m.Detached() {
		fmt.Fprintln(os.Stderr, "[detached from session "+cfg.SessionName+"]")
	}
	if m, ok := finalModel.(tui.Model); ok && m.RestartRequested() {
		return &restartRequest{session: rec.Name}
	}

	return nil
}

// sessionRecordGuardInterval is how often a daemon re-checks that its on-disk
// session record still reflects reality (see startSessionRecordGuard).
const sessionRecordGuardInterval = 30 * time.Second

// startSessionRecordGuard keeps the daemon's session record truthful for the
// daemon's whole lifetime — the standing version of the boot-time Upsert.
// Every interval it re-reads the record and rewrites it when it no longer
// reflects this live daemon: file deleted, PID or NATS port clobbered (e.g.
// by an older rysh build sharing the registry, or a manual edit), or state
// flipped to "stopped" while the daemon is alive. Attach-managed fields
// (TUIPIDs, the running/detached flip) are preserved when the record is
// otherwise ours — see session.SelfHeal. The returned stop function ends the
// guard and waits for any in-flight check, so the shutdown path can mark the
// record stopped without being raced.
func startSessionRecordGuard(store *session.Store, self session.Record, interval time.Duration, logger *slog.Logger) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				existing, err := store.Get(self.Name)
				healed, changed := session.SelfHeal(existing, err == nil, self)
				if !changed {
					continue
				}
				if _, uerr := store.Upsert(healed); uerr != nil {
					logger.Warn(progname.Rewrite("rysh: session record heal failed"), "session", self.Name, "err", uerr)
				} else {
					logger.Info(progname.Rewrite("rysh: healed stale session record"),
						"session", self.Name, "state", healed.State, "pid", healed.PID)
				}
			}
		}
	}()
	return func() {
		close(done)
		wg.Wait()
	}
}

// daemonHandle tracks a daemon process spawned by spawnDaemon so waitForSession
// can tell "still booting" apart from "already dead". exited closes when the
// child process terminates; errLog is a temp file capturing whatever the child
// wrote to stderr before goHeadless() redirected its stdio to /dev/null.
//
// That capture matters because every startup refusal — an unparsable config, a
// NATS port already held — is printed on stderr and nowhere else. Without it a daemon that died in 20ms is
// indistinguishable from one that is merely slow, and the caller can only
// report a 10-second timeout.
type daemonHandle struct {
	exited <-chan struct{}
	errLog string
}

// cleanup removes the captured-stderr temp file. Callers defer it right after a
// successful spawnDaemon; it is safe to call on a zero handle.
func (h daemonHandle) cleanup() {
	if h.errLog != "" {
		_ = os.Remove(h.errLog)
	}
}

// startupError returns what the daemon printed on its way out, stripped of the
// "rysh: " prefix main() adds, or "" when it died silently.
func (h daemonHandle) startupError() string {
	if h.errLog == "" {
		return ""
	}
	data, err := os.ReadFile(h.errLog)
	if err != nil {
		return ""
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), progname.Rewrite("rysh: ")))
		if line != "" {
			lines = append(lines, line)
		}
	}
	// The daemon logs to a file, not stderr, so this is normally the single
	// fatal line. Keep the tail in case it managed to print more.
	if len(lines) > daemonStartupErrLines {
		lines = lines[len(lines)-daemonStartupErrLines:]
	}
	return strings.Join(lines, "\n  ")
}

// daemonStartupErrLines caps how much of a dead daemon's stderr is quoted back
// to the user.
const daemonStartupErrLines = 5

// daemonExitError reports that the daemon process exited during startup, with
// the reason it printed. It is distinct from a plain timeout so daemonStartError
// can skip the generic "fix the binary" advice when the daemon already said
// exactly what was wrong.
type daemonExitError struct {
	session string
	detail  string
}

func (e *daemonExitError) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("daemon for session %q exited during startup without printing a reason "+
			"(re-run with --log-level debug for the daemon log)", e.session)
	}
	return fmt.Sprintf("daemon for session %q exited during startup:\n  %s", e.session, e.detail)
}

// spawnDaemon starts a background daemon process for the named session.
// The daemon runs `rysh daemon <sessionName>` in a new process group,
// detached from the calling terminal. The global flags are propagated so the
// daemon process loads the same config and honors --shared: logLevel via
// --log-level, configPath via --config, and shared via --shared.
//
// The returned handle lets waitForSession surface the daemon's own startup
// error; callers should `defer h.cleanup()` to drop the captured stderr file.
func spawnDaemon(sessionName, logLevel, configPath string, shared bool) (daemonHandle, error) {
	exe, err := os.Executable()
	if err != nil {
		return daemonHandle{}, fmt.Errorf("resolve executable path: %w", err)
	}
	args := []string{"daemon", sessionName}
	// Propagate the log level to the daemon only when logging is actually
	// enabled. Logging is off by default, so "", "off" and "none" are skipped.
	if logLevel != "" && logLevel != "off" && logLevel != "none" {
		args = append(args, "--log-level", logLevel)
	}
	// Propagate the explicit config path (already absolute) so the daemon reads
	// the same file regardless of its working directory.
	if configPath != "" {
		args = append(args, "--config", configPath)
	}
	// Propagate --shared so the daemon auto-shares the first tab on bootstrap.
	if shared {
		args = append(args, "--shared")
	}
	cmd := exec.Command(exe, args...)
	setDaemonSysProcAttr(cmd)
	cmd.Dir = mustGetwd()
	// Don't inherit terminal stdio — daemon redirects to /dev/null via goHeadless().
	cmd.Stdin = nil
	cmd.Stdout = nil
	// …except stderr, which goes to a temp file until goHeadless() takes over,
	// so a refusal to start is recoverable instead of lost to /dev/null.
	var h daemonHandle
	if f, ferr := os.CreateTemp("", "rysh-daemon-*.err"); ferr == nil {
		h.errLog = f.Name()
		cmd.Stderr = f
		defer f.Close()
	}
	if err := cmd.Start(); err != nil {
		h.cleanup()
		return daemonHandle{}, fmt.Errorf("spawn daemon: %w", err)
	}
	// Reap the child rather than Release()ing it: an unwaited child that exits
	// early becomes a zombie, and kill(pid, 0) succeeds on zombies — so
	// ProcessAlive could not tell a booting daemon from a dead one. The daemon
	// is setsid'd with its own stdio, so it still outlives this process.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	h.exited = exited
	return h, nil
}

// Daemon start wait. A spawned daemon that dies is reported at once (h.exited),
// so the ceiling only bounds a live daemon that is still starting: a nested VM
// needs ~24 s, so the fixed 10 s every start path used failed `rysh create -d`
// while the daemon was still coming up (competitor-boat 2026-11-12).
const (
	daemonStartDefault = 60 * time.Second
	daemonStartFloor   = 10 * time.Second
	daemonStartCap     = 10 * time.Minute
)

// daemonStartNote receives the one "still starting" line after
// daemonStartNoteAfter (variables for the tests).
var (
	daemonStartNote      io.Writer = os.Stderr
	daemonStartNoteAfter           = 10 * time.Second
)

// daemonStartTimeout is how long a start path waits for the daemon to
// register: RYSH_DAEMON_START_TIMEOUT (a Go duration, e.g. 90s) between 10 s
// and 10 min, else 60 s.
func daemonStartTimeout() time.Duration {
	v := strings.TrimSpace(os.Getenv("RYSH_DAEMON_START_TIMEOUT"))
	if v == "" {
		return daemonStartDefault
	}
	d, err := time.ParseDuration(v)
	switch {
	case err != nil || d <= 0:
		return daemonStartDefault
	case d < daemonStartFloor:
		return daemonStartFloor
	case d > daemonStartCap:
		return daemonStartCap
	}
	return d
}

// waitForSession polls the session store until the daemon has written its
// NATSPort (meaning it's ready to accept connections), or until timeout. If the
// spawned daemon exits first it returns a *daemonExitError carrying the reason
// the daemon printed, instead of blocking for the full timeout. A daemon still
// starting after daemonStartNoteAfter gets one line on daemonStartNote.
func waitForSession(store *session.Store, name string, timeout time.Duration, h daemonHandle) (session.Record, error) {
	start := time.Now()
	deadline := start.Add(timeout)
	noted := false
	for {
		rec, err := store.Get(name)
		if err == nil && rec.NATSPort > 0 && rec.PID > 0 && session.ProcessAlive(rec.PID) {
			return rec, nil
		}
		// Checked after the registry so a daemon that registered and then died
		// is still reported by its own error rather than as a bare timeout.
		select {
		case <-h.exited:
			return session.Record{}, &daemonExitError{session: name, detail: h.startupError()}
		default:
		}
		if time.Now().After(deadline) {
			return session.Record{}, fmt.Errorf("timed out after %s waiting for session %q daemon to start (a slow host can set RYSH_DAEMON_START_TIMEOUT, e.g. 120s)",
				timeout.Round(time.Second), name)
		}
		if !noted && time.Since(start) >= daemonStartNoteAfter {
			noted = true
			fmt.Fprintf(daemonStartNote, "session %q daemon is still starting (waiting up to %s; RYSH_DAEMON_START_TIMEOUT sets the limit)\n",
				name, timeout.Round(time.Second))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// maybeReapOrphans runs the orphaned-daemon sweep (see Store.Reap) unless this
// invocation is the daemon itself or a command that doesn't touch the registry.
// It is best-effort: store/probe failures are logged, never fatal, so a reap
// problem can't block the command the user actually ran.
func maybeReapOrphans(cfg config.Config, logger *slog.Logger, args []string) {
	if len(args) > 0 {
		switch args[0] {
		case "daemon", "version", "--version", "-V", "help", "-h", "--help":
			return
		}
	}
	store, err := session.NewStore(cfg)
	if err != nil {
		return // the command path will surface any real store error
	}
	actions, err := store.Reap(session.ReapOptions{})
	if err != nil {
		logger.Debug("session reap failed", "err", err)
		return
	}
	for _, a := range actions {
		if a.Killed {
			logger.Info("reaped orphaned session daemon", "session", a.Name, "reason", a.Reason)
		} else {
			logger.Debug("session reap could not terminate daemon", "session", a.Name, "reason", a.Reason)
		}
	}
}

// stopSession gracefully stops the session's daemon: SIGTERM first (letting it
// flush KV and mark its record stopped), escalating to SIGKILL if it does not
// exit, so a wedged daemon never lingers as an orphan. It blocks until the
// daemon has actually exited.
func stopSession(store *session.Store, name string) error {
	rec, err := store.Get(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("session %q not found", name)
		}
		return err
	}
	if rec.PID <= 0 || !session.ProcessAlive(rec.PID) {
		rec.State = "stopped"
		rec.PID = 0
		_, _ = store.Upsert(rec)
		fmt.Printf("[session %q is already stopped]\n", name)
		return nil
	}
	fmt.Printf("[stopping session %q (PID %d)]\n", name, rec.PID)
	if err := session.TerminateDaemon(rec, 8*time.Second); err != nil {
		if !errors.Is(err, session.ErrNotOurDaemon) {
			return fmt.Errorf("stop session %q (PID %d): %w", name, rec.PID, err)
		}
		fmt.Printf("[session %q's daemon is gone: PID %d now belongs to another process, which was not signalled]\n", name, rec.PID)
	}
	// The daemon marks its own record stopped on a graceful (SIGTERM) shutdown,
	// but if it had to be SIGKILLed it never ran that handler — so record the
	// stopped state here too, keeping the registry self-consistent either way.
	rec.State = "stopped"
	rec.PID = 0
	rec.TUIPIDs = nil
	_, _ = store.Upsert(rec)
	fmt.Printf("[session %q stopped]\n", name)
	return nil
}

// ---------------------------------------------------------------------------
// Daemon version awareness & upgrade-on-attach
// ---------------------------------------------------------------------------

var (
	binIDOnce sync.Once
	binVer    string
	binHash   string
)

// binaryIdentity returns the identity of the currently-running rysh executable:
// its build version string (main.version) and a short content hash of the
// executable file. The hash is what makes upgrade detection work during active
// development: two "-dirty" dev builds at the same commit share a version string
// but differ in content, so the hash changes on every rebuild. Computed once and
// cached. Either value may be "" if it cannot be determined.
func binaryIdentity() (versionStr, hash string) {
	binIDOnce.Do(func() {
		binVer = version
		binHash = hashExecutable()
	})
	return binVer, binHash
}

// hashExecutable returns a short (12 hex char) sha256 of the running executable's
// file contents, or "" if it cannot be read.
func hashExecutable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	f, err := os.Open(exe)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// daemonOutdated reports whether the live daemon described by rec was launched
// from a different binary than the one now attaching. The content hash is
// authoritative when both sides have one; otherwise it falls back to the version
// string. A daemon with no recorded identity predates version tracking and is
// treated as outdated.
func daemonOutdated(rec session.Record, curVer, curHash string) bool {
	if rec.BinHash == "" && rec.Version == "" {
		return true // started by a pre-version-tracking daemon
	}
	if rec.BinHash != "" && curHash != "" {
		return rec.BinHash != curHash
	}
	return rec.Version != curVer
}

// describeBuild renders a binary identity for display, e.g. "v0.1.18 (ab12cd34ef01)".
func describeBuild(versionStr, hash string) string {
	switch {
	case versionStr != "" && hash != "":
		return fmt.Sprintf("%s (%s)", versionStr, hash)
	case hash != "":
		return hash
	case versionStr != "":
		return versionStr
	default:
		return "unknown build"
	}
}

// maybeUpgradeDaemon decides whether a live daemon should be restarted before
// attaching. forceUpgrade is the explicit --upgrade flag (always restarts).
// Otherwise the decision follows cfg.UpgradeOnAttach (off|warn|prompt|auto) and
// is only relevant when the daemon's binary differs from the current one. It
// prints any user-facing notice itself and returns whether to restart.
// A live heavy run in <rysh dir>/upgrade-hold holds every restart except
// --upgrade --force (UPG-HOLD, see upgrade_hold.go).
func maybeUpgradeDaemon(cfg config.Config, forceUpgrade, force bool, rec session.Record) (restart bool, err error) {
	if forceUpgrade {
		return force || !upgradeHeld(cfg.RyshDir, rec.Name), nil
	}
	curVer, curHash := binaryIdentity()
	if !daemonOutdated(rec, curVer, curHash) {
		return false, nil
	}
	oldDesc := describeBuild(rec.Version, rec.BinHash)
	newDesc := describeBuild(curVer, curHash)
	mode := cfg.UpgradeOnAttach
	if mode == "" {
		mode = "warn"
	}
	switch mode {
	case "off":
		return false, nil
	case "auto":
		if upgradeHeld(cfg.RyshDir, rec.Name) {
			return false, nil
		}
		fmt.Printf("[session %q daemon is an older build %s — upgrading to %s]\n", rec.Name, oldDesc, newDesc)
		return true, nil
	case "prompt":
		if upgradeHeld(cfg.RyshDir, rec.Name) {
			return false, nil
		}
		fmt.Printf("session %q daemon is running an older build %s; current binary is %s.\n", rec.Name, oldDesc, newDesc)
		return promptYesNo("restart the daemon to apply the new version? [y/N] "), nil
	default: // "warn"
		fmt.Printf("[note: session %q daemon is an older build %s; current binary is %s — re-run with --upgrade to apply it]\n", rec.Name, oldDesc, newDesc)
		return false, nil
	}
}

// promptYesNo reads a single line from stdin and reports whether it is an
// affirmative answer (y/yes). Defaults to no on EOF or any read error, so a
// non-interactive invocation never blocks indefinitely on a missing answer.
func promptYesNo(prompt string) bool {
	fmt.Print(prompt)
	reader := bufio.NewReader(os.Stdin)
	line, err := reader.ReadString('\n')
	if err != nil && line == "" {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

// upgradeDaemon stops a live daemon so a fresh one (built from the current
// binary) can replace it. It first warns about any other attached TUIs, which
// will lose their connection when the daemon exits (they do not auto-reconnect),
// then stops the daemon and waits for it to flush state to KV and exit.
func upgradeDaemon(store *session.Store, sessionName string, rec session.Record, force bool) error {
	// Before anything is stopped: a restart takes every pane's PTY with it.
	// Checked HERE rather than at the call sites because there are two of them —
	// `rysh <session>` and `rysh attach <session>` — and guarding only the first
	// is exactly the bug this catches (the explicit attach path, the one people
	// actually type, went straight through).
	if err := confirmUpgradeKills(sessionName, panesRunningPrograms(rec),
		force, isInteractiveTerminal()); err != nil {
		return err
	}
	if others := rec.AliveTUIPIDs(); len(others) > 0 {
		// Exclude this process if it somehow appears (it shouldn't pre-attach).
		me := os.Getpid()
		count := 0
		for _, pid := range others {
			if pid != me {
				count++
			}
		}
		if count > 0 {
			fmt.Printf("[warning: %d other TUI(s) attached to session %q will be disconnected by the upgrade and must reattach]\n", count, sessionName)
		}
	}
	snapshotBeforeStop(store, sessionName)
	fmt.Printf("[upgrading session %q: stopping daemon (PID %d)...]\n", sessionName, rec.PID)
	return stopDaemonAndWait(rec, 10*time.Second)
}

// daemonStartError wraps a waitForSession failure with guidance. State is safe in
// KV (the previous daemon flushed on shutdown), so a failed start — typically a
// broken new build — loses no persisted session state.
func daemonStartError(sessionName string, err error) error {
	// When the daemon printed why it refused to start, that reason IS the
	// message — appending "fix the binary and retry" would only point the user
	// away from the actual cause (e.g. a session owned by the desktop app).
	var exited *daemonExitError
	if errors.As(err, &exited) {
		return err
	}
	return fmt.Errorf("%w\n  the daemon failed to start — your session state is preserved in KV; "+
		progname.Rewrite("fix the binary and run \"rysh attach %s\" again (use --log-level debug to see daemon logs)"), err, sessionName)
}

// sessionOpenNote describes what will render differently when the given
// front-end opens session `name`, or "" when there is nothing to say.
//
// Both first-run commands — `rysh onboard` and `rysh assistant` — default to
// the session name "default", which is also the name the desktop app claims
// first. That used to dead-end the whole first run: the front-ends refused each
// other's sessions, so the spawned daemon hit the guard and exited and the
// caller saw only "timed out waiting for session ... daemon to start". The
// workaround was to silently rename the session to "default-cli".
//
// Now the terminal simply opens the app's session — same daemon, same layout —
// so there is no name to negotiate. What is left is telling the user which
// panes will look different, which is what this returns. Callers show it before
// asking for consent, so the consent covers the session actually being opened.
func sessionOpenNote(store *session.Store, name, source string) string {
	if store == nil {
		return ""
	}
	rec, err := store.Get(name)
	if err != nil {
		return ""
	}
	notes, cerr := session.EnsureCanOpen(rec, source)
	if cerr != nil {
		return cerr.Error()
	}
	return strings.TrimRight(session.DegradationSummary(rec, notes), "\n")
}

// printDegradations writes EnsureCanOpen's notes to stderr before a session is
// opened. stderr because stdout belongs to the TUI that is about to take over
// the screen, and because a script piping stdout should not have to parse them.
//
// This is the pre-attach heads-up only. The durable copies live where the user
// will actually look for them: `##session info` repeats the summary for as long
// as the session is open, and each degraded pane says so on its own face
// (internal/tui/model_input.go).
func printDegradations(rec session.Record, notes []string) {
	if summary := session.DegradationSummary(rec, notes); summary != "" {
		fmt.Fprintf(os.Stderr, "\n%s\n", summary)
	}
}

// stopDaemonAndWait stops a live session daemon and blocks until it has fully
// exited. It is used by --upgrade so that a fresh daemon built from the current
// binary can take the old one's place without a NATS port / data-dir collision.
// SIGTERM is sent first (within timeout) so the daemon flushes its actor state
// to JetStream KV on shutdown — the replacement daemon restores tabs, panes,
// output buffers and history from KV — and if it does not exit in time it is
// SIGKILLed so the upgrade cannot be blocked by a wedged daemon holding the port.
// Note: live PTY child processes (shells, vim, in-flight builds) do not survive
// the restart — only KV-persisted state is restored.
func stopDaemonAndWait(rec session.Record, timeout time.Duration) error {
	if rec.PID <= 0 || !session.ProcessAlive(rec.PID) {
		return nil // already dead — nothing to stop
	}
	if err := session.TerminateDaemon(rec, timeout); err != nil && !errors.Is(err, session.ErrNotOurDaemon) {
		return fmt.Errorf("stop daemon (PID %d): %w", rec.PID, err)
	}
	return nil
}

// selfStart is this process's start time for its session record (PIDStart),
// or 0 where the platform cannot read it.
func selfStart() int64 {
	v, _ := session.ProcessStart(os.Getpid())
	return v
}

// detachSession sends SIGUSR1 to all TUI processes attached to the session,
// causing them to detach gracefully (same as pressing ctrl+o d inside the TUI).
func detachSession(store *session.Store, name string) error {
	rec, err := store.Get(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("session %q not found", name)
		}
		return err
	}
	if rec.State != "running" {
		return fmt.Errorf("session %q is not running (state: %s)", name, rec.State)
	}

	// Clean stale PIDs first.
	rec.CleanStalePIDs()

	if len(rec.TUIPIDs) == 0 {
		// No live TUIs, just mark as detached.
		rec.State = "detached"
		_, _ = store.Upsert(rec)
		fmt.Printf("[session %q has no attached TUI processes; marked as detached]\n", name)
		return nil
	}

	// Send SIGUSR1 to ALL attached TUI processes.
	var detachErrors []string
	for _, pid := range rec.TUIPIDs {
		if err := sendDetachSignal(pid); err != nil {
			detachErrors = append(detachErrors, fmt.Sprintf("PID %d: %v", pid, err))
		} else {
			fmt.Printf("[detaching session %q TUI (PID %d)]\n", name, pid)
		}
	}

	if len(detachErrors) > 0 {
		return fmt.Errorf("some TUIs failed to detach: %s", strings.Join(detachErrors, "; "))
	}
	return nil
}

func listSessions(store *session.Store) error {
	records, err := store.List()
	if err != nil {
		return err
	}
	curVer, curHash := binaryIdentity()
	for _, record := range records {
		record.CleanStalePIDs()
		// Show the daemon's build for live sessions, flagging it when it differs
		// from the binary running this command (i.e. "rysh attach --upgrade" would
		// restart it).
		build := ""
		if record.PID > 0 && session.ProcessAlive(record.PID) {
			build = "\t" + describeBuild(record.Version, record.BinHash)
			if daemonOutdated(record, curVer, curHash) {
				build += " [outdated]"
			}
		}
		src := session.NormalizeSource(record.Source) // blank legacy records show as "cli"
		// The State field tracks TUI attachment only, so a healthy daemon reads
		// "detached" even while the desktop app is connected. Render the live
		// app connection (Record.AppClients, maintained by the daemon's web
		// hub) as an attachment instead.
		//
		// Keyed on AppClients alone, NOT on who created the session: the app
		// opens command-line sessions too, and requiring src == "app" here
		// would print "detached" for a session the app is visibly driving.
		state := record.State
		if record.AppClients > 0 && record.PID > 0 && session.ProcessAlive(record.PID) {
			state = "attached (app)"
		}
		tuiCount := len(record.TUIPIDs)
		if tuiCount > 0 {
			fmt.Printf("%s\t%s\t%s\t%d TUI(s)\t%s%s\n", record.Name, state, src, tuiCount, record.Path, build)
		} else {
			fmt.Printf("%s\t%s\t%s\t%s%s\n", record.Name, state, src, record.Path, build)
		}
	}
	return nil
}

func printUsage() {
	usageLine("usage: rysh [--config <path>] [--shared] [--log-level off|debug|info|warn|error]")
	usageLine("       rysh create <session-name> [--detached|-d]")
	usageLine("       rysh attach <session-name> [--upgrade]")
	usageLine("       rysh detach <session-name>")
	usageLine("       rysh stop <session-name>")
	usageLine("       rysh restart <session-name>   stop the daemon and start one from this binary")
	usageLine("                    (always --upgrade --force; ##rysh restart does it from inside)")
	usageLine("       rysh list-sessions")
	usageLine("       rysh delete-session <session-name>")
	usageLine("       rysh send <session-name> <input> [--pane <pane-id>] [--mode shell|prompt]")
	usageLine("       rysh run [--timeout <dur>] [--json] [--keep] \"<prompt>\"")
	usageLine("                    CI mode: boot a throwaway detached session, run the prompt")
	usageLine("                    agentically, stream output, then stop+delete the session.")
	usageLine("                    Fail-closed exits:")
	usageLine("                    0 done, 1 error, 2 partial, 3 gate-blocked, 4 budget, 5 timeout")
	usageLine("                    (gate-blocked: an approval with no human to give it; timeout")
	usageLine("                    default 10m). --keep leaves the session running; --json prints")
	usageLine("                    a final result line.")
	usageLine("       rysh web start <session-name> [--control] [--port <n>] [--host <h>] [--username <u> --password <p>]")
	usageLine("       rysh web stop <session-name>")
	usageLine("                    start/stop the session's web viewer and print its URL. The UI")
	usageLine("                    needs a login: pass one here to store it, or set it beforehand")
	usageLine("                    with `##rysh web auth username=<u> password=<p>`.")
	usageLine("       rysh install <@ns/name[@version]|dir|tarball|url> [--yes] [--force]")
	usageLine("       rysh search [query]        find packages in the registry index")
	usageLine("       rysh update [@ns/name]     reinstall packages the index has newer versions of")
	usageLine("       rysh list-packages         show installed packages (.rysh/rysh.lock)")
	usageLine("       rysh connect <server> <code> | --file <path> [--json] [--device <label>] [--vehicle desktop|terminal] [--dir <path>] [--no-open]")
	usageLine("                    bind this machine to an AI-native company with the connect code from")
	usageLine("                    the dashboard: writes ~/Rysh/<slug>/rysh.config.yaml (read-only key)")
	usageLine("                    and opens the session on the company view. --json prints the")
	usageLine("                    directory and session for the desktop app and does not open.")
	usageLine("       rysh company <status|orders|enquiries|activity|services|mcp> [--json] [--config <file>]")
	usageLine("       rysh mcp serve [--session <name>] [--allow-write]   stdio MCP server for this session (docs/mcp-serve.md)")
	usageLine("                    the company this directory is bound to (##config load <file> binds a")
	usageLine("                    running session); `mcp` serves the same data to agents over stdio")
	usageLine("       rysh setup   START HERE to talk to your agent from your phone (Telegram/Discord/Slack)")
	usageLine("       rysh onboard [--provider <name> --key-env <VAR> [--model <m>] [--no-validate]]")
	usageLine("                    guided first-run setup for using rysh AT the keyboard:")
	usageLine("                    provider + key (validated) and terminal prefs written to")
	usageLine("                    rysh.config.yaml, then opens your session (--no-launch skips).")
	usageLine("                    Interactive in a TTY; flag-driven otherwise. Project-local.")
	usageLine("       rysh assistant [--channel <name>] [--owner <id>] [--install-daemon]")
	usageLine("                    guided setup for driving this session AWAY from the keyboard:")
	usageLine("                    pairs Slack/Telegram/Discord/WhatsApp/Signal/iMessage to an")
	usageLine("                    assistant that can operate the session. Fail-closed by default.")
	usageLine("       rysh doctor  diagnostics: provider, channels, daemon/NATS, config checks,")
	usageLine("                    each PASS/WARN/FAIL with a one-line fix.")
	usageLine("       rysh import tmux [file] | zellij|warp|iterm2 <file> | mcp|claude [file] [--apply] [--json]")
	usageLine("                    preview a tmux / tmuxinator / tmuxp / Zellij / Warp / iTerm2")
	usageLine("                    setup as rysh tabs, lanes and panes, MCP servers (secrets")
	usageLine("                    by name only) or Claude Code permissions as stricter policy;")
	usageLine("                    --apply writes under .rysh/ behind a backup,")
	usageLine("                    and rysh import --undo restores it.")
	usageLine("       rysh policy check [--org] [--base FILE] FILE")
	usageLine("                    compare a PR's policy file with its base and list every")
	usageLine("                    command whose verdict changes; non-zero exit when FILE does")
	usageLine("                    not parse, or with --org when a change loosens the org policy.")
	usageLine("       rysh exec [--session <n>] [--tab-id <t>] [--pane-id <p>] [--json] -- '##<cmd>'")
	usageLine("       rysh remote-serve [--session <n>]   (run over ssh by ##remote add; framed JSON on stdio)")
	usageLine("       rysh notify test                    (send one needs-you test alert through notify.needs_you sinks)")
	usageLine("       rysh service install|uninstall|status [--session <name>] [--write]  (launchd/systemd unit for this session; prints unless --write)")
	usageLine("                    run any ## command against a running session and print its")
	usageLine("                    output. Exits non-zero when the command reports failure.")
	usageLine("       rysh ansa send <@name|pane-id> [--as <pane-id>] -- '<text>'")
	usageLine("                    route a message to another pane through the session router.")
	usageLine("                    Does not focus a pane or echo into one. An ambiguous @name is")
	usageLine("                    refused with the candidate ids, never guessed.")
	usageLine("                    `rysh ansa prompt <target> -- '<text>'` delivers it as a prompt.")
	usageLine("       rysh meeting — Meet/Zoom/Teams assistant via Recall.ai; host a rysh room (LiveKit)")
	usageLine("       rysh facetime [contacts|call|doctor] — local Mac contacts and FaceTime audio")
	usageLine("       rysh board post [--as <pane-id>] [--kind <k>] [--thread <id>] -- '<text>'")
	usageLine("                    post to the agents board without focusing a pane or echoing")
	usageLine("                    into one. --as defaults to $RYSH_PANE, so an agent inside a")
	usageLine("                    pane can just: rysh board post 'finished the codec wiring'.")
	usageLine("                    `rysh board reply <thread-id> -- '<text>'` replies in-thread.")
	usageLine("       rysh board tail [--since <unix-millis>] [--limit <threads>] [--json]")
	usageLine("                    READ the board: ask the session's recorder what the fleet has")
	usageLine("                    been saying. A recorder that does not answer is an error, not")
	usageLine("                    an empty board — the two are never conflated.")
	usageLine("       rysh board tail --board <id>   read ONE board; --fleet <name> is the same flag")
	usageLine("                    under the name a fleet operator reaches for. A board is scoped")
	usageLine("                    by its subject, so a fleet's stream is its own (design 028).")
	usageLine("       rysh fleet ls|show <name> [--json]")
	usageLine("                    the session's fleet registry: which fleets exist, who is in")
	usageLine("                    them, which board each one talks on. An unanswered query is an")
	usageLine("                    error, never an empty session.")
	usageLine("       rysh fleet register <name> [--board <id>] [--source <path>] [--roadmap <dir>]")
	usageLine("                    track a fleet. Registering opens NO panes — it is the cheap")
	usageLine("                    half; `rysh fleet state <name> up` is what costs. There is no")
	usageLine("                    cap on fleets up (R11 retired D-14); the token ceiling is the limit.")
	usageLine("       rysh fleet member add|rm <fleet> --pane <id> [--role <r>] [--label <l>]")
	usageLine("                    membership, reconciled against the panes that actually exist.")
	usageLine("       rysh mates ls|show <mates>|watch <mates> [--json]")
	usageLine("                    heymates from the terminal: your mates, avatars, live status,")
	usageLine("                    open tasks, and your mates' event stream (rysh-server /api/mates).")
	usageLine("       rysh mates chat <mates> <avatar> [--timeout 120s] [-- '<message>']")
	usageLine("                    talk to one avatar; the reply streams to stdout. Without a")
	usageLine("                    message: a line-mode chat (Ctrl-D exits). `rysh mates login`")
	usageLine("                    signs in; --server and --token-env <NAME> override.")
	usageLine("                    `rysh family …` and `rysh heymates …` are older names and still work.")
	usageLine("       rysh prompt [--session <n>] [--pane-id <p>] [--timeout <d>] [--json] -- '<text>'")
	usageLine("                    send a prompt to a RUNNING session's pane and block until the")
	usageLine("                    agentic turn ends. Same exit codes as `rysh run` (0 done,")
	usageLine("                    1 error, 2 partial, 3 gate-blocked, 4 budget, 5 timeout).")
	usageLine("                    Unlike `rysh send` (fire-and-forget) it waits; unlike")
	usageLine("                    `rysh run` it drives the session you already have.")
	usageLine("       rysh wait [--session <n>] --pane-id <p> --until idle|needs-you|exited|any")
	usageLine("       rysh undo [--session <n>] [--pane-id <p>] [--to <n> | --list]")
	usageLine("       rysh hook emit --rysh-dir <dir>   (run by claude's hooks when claude_bridge is on)")
	usageLine("                 [--timeout <d>] [--interval <d>] [--json]")
	usageLine("                    block until a pane (id, title or given-name) reaches a state;")
	usageLine("                    works on claude/codex panes too. Read-only: it never answers")
	usageLine("                    or approves. Exit 0 reached, 1 error/pane gone, 5 timeout.")
	usageLine("       rysh screen [--session <n>] --pane-id <p> [--json]")
	usageLine("                    print a pane's current screen rows.")
	usageLine("       rysh keys [--session <n>] --pane-id <p> --b64 <base64 bytes>")
	usageLine("                    write raw bytes to a pane's terminal, as typing would.")
	usageLine("       rysh chats search <query> [--session <n>|--all-sessions] [--pane <id>] [--regex] [--json]")
	usageLine("                    search pane output, claude/codex transcripts and shell history (= ##search);")
	usageLine("                    secrets are redacted before matching.")
	usageLine("       rysh script <file.rysh> [--print|--check] [--session <n>] [args...]")
	usageLine("       rysh schedule add <name> \"<cron>\" <input...> | list | logs <name>   (= ##cron)")
	usageLine("       rysh trigger add <name> <@agent prompt> | listen | list | logs <name>   (= ##trigger)")
	usageLine("       rysh prompts [list] | show <name>[@v] | use <name>[@v] [k=v ...]   (= ##prompts; not rysh prompt)")
	usageLine("                    run a bash script whose ##-prefixed lines are rysh commands.")
	usageLine("                    The same file also runs under plain bash, where those lines")
	usageLine("                    are comments. --print shows the transpiled bash; --check")
	usageLine("                    verifies both halves of that contract.")
	fmt.Println()
	usageLine("global flags:")
	usageLine("  --config <path>      Load configuration from <path> instead of searching")
	usageLine("                       ./rysh.config.yaml then ./.rysh/rysh.config.yaml.")
	usageLine("                       There is no global location: config and state are")
	usageLine("                       project-local, relative to the working directory.")
	usageLine("  --shared             Auto-share the first tab to the upstream workspace")
	usageLine("                       once the initial tabs/panes are created. Requires an")
	usageLine("                       enabled [upstream] block in the config.")
	usageLine("  --upgrade            On attach, stop a session's running daemon and start a")
	usageLine("                       fresh one from the current binary (restoring state from")
	usageLine("                       KV). Use after rebuilding rysh so the new version takes")
	usageLine("                       effect. Live PTY processes (shells, vim, builds) are lost.")
	usageLine("                       Without this flag, attach auto-detects a binary mismatch")
	usageLine("                       and follows [session] upgrade_on_attach (RYSH_UPGRADE_ON_ATTACH):")
	usageLine("                       off|warn (default)|prompt|auto. \"rysh list-sessions\" flags")
	usageLine("                       a live daemon built from an older binary as [outdated].")
	usageLine("  --log-level <level>  Set log level: off, debug, info, warn, error (default: off)")
	usageLine("                       Logging is disabled by default; pass a level here or set")
	usageLine("                       log_level in rysh.config.yaml to enable it.")
	usageLine("                       When debug, logs are saved to /tmp/rysh/logs/")
	fmt.Println()
	usageLine("entity management (requires a running session):")
	usageLine("       rysh tab <session-name> list")
	usageLine("       rysh tab <session-name> create")
	usageLine("       rysh tab <session-name> delete <tab-id>")
	fmt.Println()
	usageLine("       rysh lane <session-name> <tab-id> list")
	usageLine("       rysh lane <session-name> <tab-id> create")
	usageLine("       rysh lane <session-name> <tab-id> delete <lane-id>")
	fmt.Println()
	usageLine("       rysh pane <session-name> <tab-id> <lane-id> list")
	usageLine("       rysh pane <session-name> <tab-id> <lane-id> create [--pane-group <group-id>]")
	usageLine("       rysh pane <session-name> <tab-id> <lane-id> delete <pane-id>")
	fmt.Println()
	usageLine("       rysh pane-group list [--session <name>] [--tab <tab-id>] [--lane <lane-id>]")
	usageLine("       rysh pane-group create [--session <name>] [--tab <tab-id>] [--lane <lane-id>]")
	usageLine("       rysh pane-group delete --id <group-id> [--session <name>] [--tab <tab-id>] [--lane <lane-id>]")
	fmt.Println()
	usageLine("       rysh stacked-pane list [--session <name>] [--pane-group <group-id>]")
	usageLine("       rysh stacked-pane create [--session <name>] [--tab <tab-id>] [--lane <lane-id>] [--pane-group <group-id>]")
	fmt.Println()
	usageLine("       rysh pipeline list [--session <name>]")
	usageLine("       rysh pipeline enable [--session <name>] [--tab <tab-id>]")
	usageLine("       rysh pipeline disable [--session <name>] [--tab <tab-id>]")
	fmt.Println()
	usageLine("## system commands (CLI equivalents, requires a running session):")
	usageLine("       rysh --<command> [--session <name>] [--tab-id <id>] [--pane-id <id>] [args...]")
	usageLine("       runs \"##<command> args...\" on the target pane and prints its output.")
	usageLine("       targeting: --pane-id wins; else --tab-id's active pane; else active pane.")
	fmt.Println()
	usageLine("       rysh --tab        list | list-panes [--tab <id>] | name <name> | delete <id>")
	usageLine("                         | pipeline enable|disable")
	usageLine("       rysh --pane       info | list [--tab <id>] | name <name> | listen <id> | unlisten")
	usageLine("                         | delete <id> | share start|stop|status | approval-pane <names>|clear|list")
	usageLine("       rysh --lane       list | info | name <name> | delete <id>")
	usageLine("       rysh --pg|--panegroup  info | list | layout | delete <id>")
	usageLine("       rysh --new        tab | lane [tab] | pane [tab] [lane] | grid <RxC>")
	usageLine("       rysh --cmd        <pane|pg|lane|tab|ws> [selectors] <bash command>")
	usageLine("       rysh --public     pane print")
	usageLine("       rysh --private    pane print")
	usageLine("       rysh --snap       [private|public]")
	usageLine("       rysh --history")
	usageLine("       rysh --hop        <pane-name> | resume | status | clear")
	usageLine("       rysh --share      pane|panegroup|lane|tab [view|control] | list | status")
	usageLine("                         | control <user-id>|back [--share <id>]   (one person in control of a control share)")
	usageLine("       rysh --unshare    pane|panegroup|lane|tab")
	usageLine("       rysh --upstream   status | my-shares | list-remote")
	usageLine("                         | follow on|off [--share <id>]   (move your own view with the sharer's focus)")
	usageLine("                         | subscribe <shareID> [view|control] | unsubscribe [shareID] | send <text>")
	usageLine("       rysh --ws|--workspace  list | create <name> <api_key>")
	usageLine("       rysh --pipe|--pipeline  help|list|load|unload|show|build|run|status|clear|name|placeholder")
	usageLine("       rysh --auto       web|task|agent|humanoid|code  run|resume|continue|list|show|save|delete|results")
	usageLine("       rysh --agent      spawn | spawn-all <dir> | list | show <name> | delete <name> | activate | deactivate")
	usageLine("                         | register-output | unregister-output")
	usageLine("       rysh --humanoid   spawn | spawn-all <dir> | stop <name> | list [all|instances|artefacts] | show <name>")
	usageLine("                         | activate | deactivate")
	usageLine("                         | channels | channel start|stop | register-output | unregister-output")
	usageLine("       rysh --rysh       new ... | tab name <n> | lane name <n> | web start|stop|status")
	fmt.Println()
	usageLine("       every ## command is also reachable generically, including the ones with")
	usageLine("       no --flag form (##secret, ##var, ##mode, ##policy, ##worktree, ...):")
	usageLine("         rysh exec -- '##secret list'")
	fmt.Println()
	usageLine("       examples:")
	usageLine("         rysh --cmd --tab-id <t> --pane-id <p> \"echo hailo\"  (== ##cmd echo hailo)")
	usageLine("         rysh --pane --pane-id <p> info                       (== ##pane info)")
	usageLine("         rysh --tab list                                      (== ##tab list)")
	usageLine("         rysh --share --pane-id <p> pane view                 (== ##share pane view)")
	usageLine("         rysh --unshare --pane-id <p> pane                    (== ##unshare pane)")
	usageLine("         rysh --upstream subscribe <shareID> control          (== ##upstream subscribe ...)")
}

// ---------------------------------------------------------------------------
// CLI command routing helpers
// ---------------------------------------------------------------------------

// extractLogLevel pulls --log-level <value> from args and returns the remaining
// args plus the log level value. If --log-level is not found, level is "".
func extractLogLevel(args []string) (remaining []string, level string) {
	return extractStringFlag(args, "--log-level")
}

// extractStringFlag pulls "<name> <value>" from args and returns the remaining
// args plus the value. If name is not found (or has no following value), value
// is "" and args are returned unchanged.
func extractStringFlag(args []string, name string) (remaining []string, value string) {
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			value = args[i+1]
			remaining = append(remaining, args[:i]...)
			remaining = append(remaining, args[i+2:]...)
			return remaining, value
		}
	}
	return args, ""
}

// extractBoolFlag removes any occurrence of the given boolean flag names from
// args, returning the remaining args and whether the flag was present.
func extractBoolFlag(args []string, names ...string) (remaining []string, found bool) {
	for _, a := range args {
		isFlag := false
		for _, n := range names {
			if a == n {
				isFlag = true
				found = true
				break
			}
		}
		if !isFlag {
			remaining = append(remaining, a)
		}
	}
	return remaining, found
}

// flagVal extracts the value of a named flag from args (e.g. --session foo).
func flagVal(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// hasFlag reports whether any of the given flag names appears in args
// (e.g. hasFlag(args, "--detached", "-d")).
func hasFlag(args []string, names ...string) bool {
	for _, a := range args {
		for _, n := range names {
			if a == n {
				return true
			}
		}
	}
	return false
}

// positionalArgs returns the args that are not flags (i.e. do not start with "-").
func positionalArgs(args []string) []string {
	var out []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		out = append(out, a)
	}
	return out
}

// ---------------------------------------------------------------------------
// Rysh "##" command flags
// ---------------------------------------------------------------------------

// ryshFlagExclusions lists command words that must NOT get a "--<name>" form,
// with the reason. Both are still reachable through `rysh exec`.
//
//   - help: "--help" has to keep printing the rysh usage text.
//   - session: "--session <name>" is the targeting flag every rysh-command
//     invocation uses to pick a session. Making it a command selector too
//     would mean `rysh --session --session s list` — and parseRyshArgs, which
//     strips every occurrence of the selector, could not tell the two apart.
var ryshFlagExclusions = map[string]string{
	"help":    "--help prints the rysh usage text",
	"session": "--session is the session targeting flag",
	// ##prompt is a `rysh script` builtin that compiles to `rysh prompt`; a
	// --prompt selector would shadow both that verb and `rysh run --prompt`.
	"prompt": "`rysh prompt` is the real verb; --prompt would shadow it",
}

// ryshCmdNames is the set of "##" command words that have a command-line
// equivalent flag, mapping "rysh --<name> ..." to "##<name> ...".
//
// It is DERIVED from the dispatch table (actors.RyshCommandWords), not written
// out by hand. The hand-written version listed 31 words while the table
// answered to 52, so ##secret, ##var, ##mode, ##image, ##cost, ##policy,
// ##proxy, ##replay, ##worktree, ##mcp, ##forge, ##integration, ##native and
// ##webai had no CLI form at all — invisible drift that grew every time a
// command was added. Deriving it means the two cannot disagree again.
var ryshCmdNames = buildRyshCmdNames()

func buildRyshCmdNames() map[string]bool {
	names := make(map[string]bool)
	for _, w := range actors.RyshCommandWords() {
		if _, excluded := ryshFlagExclusions[w]; excluded {
			continue
		}
		names[w] = true
	}
	return names
}

// detectRyshCmd scans args for the first rysh-command flag (e.g. --cmd, --pane)
// and returns its bare name (without the leading "--") and whether one was
// found.
// detectRyshCmd reports whether the invocation selects a rysh "##" command
// (e.g. --pane, --cmd, --tab). Only the FIRST argument is examined: a rysh-command
// invocation always leads with its --<command> selector (after global flags are
// stripped), e.g. `rysh --pane --pane-id <p> info`. The bare-word subcommands
// (send, attach, stop, …) and their own options must not be mistaken for it.
//
// Previously this scanned ALL args, so `rysh send <sess> <input> --pane <id>` was
// hijacked as the `--pane` (##pane) command: parseRyshArgs found no --session, the
// session defaulted to cfg.SessionName, and the send failed with
// "session \"default\" not found". Restricting to args[0] keeps the rysh-command
// forms working while letting subcommands own their --pane/--mode flags.
func detectRyshCmd(args []string) (string, bool) {
	if len(args) == 0 {
		return "", false
	}
	a := args[0]
	if !strings.HasPrefix(a, "--") {
		return "", false
	}
	name := strings.TrimPrefix(a, "--")
	if ryshCmdNames[name] {
		return name, true
	}
	return "", false
}

// parseRyshArgs extracts the session/tab/pane targeting flags and the command
// body for a rysh-command invocation. The command selector flag (--<name>) and
// the targeting flags (--session/--tab-id/--pane-id, first occurrence each) may
// appear anywhere; everything else, in order, forms the command body. Targeting
// flags can therefore precede or follow the body, e.g. both of these work:
//
//	rysh --cmd --tab-id t --pane-id p "echo hailo"
//	rysh --tab list --session mysession
func parseRyshArgs(args []string, name string) (sess, tabID, paneID, body string) {
	cmdFlag := "--" + name
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == cmdFlag:
			// command selector flag; not part of the body
		case a == "--session" && i+1 < len(args) && sess == "":
			sess = args[i+1]
			i++
		case a == "--tab-id" && i+1 < len(args) && tabID == "":
			tabID = args[i+1]
			i++
		case a == "--pane-id" && i+1 < len(args) && paneID == "":
			paneID = args[i+1]
			i++
		default:
			parts = append(parts, a)
		}
	}
	body = strings.Join(parts, " ")
	return sess, tabID, paneID, body
}

func runTabCommand(store *session.Store, args []string) error {
	// args = [<session-name>, <subcommand>, ...]
	if len(args) < 2 {
		return errors.New(progname.Rewrite("usage: rysh tab <session-name> <list|create|delete> [<tab-id>]"))
	}
	sess := args[0]
	switch args[1] {
	case "list":
		return cli.TabList(store, sess)
	case "create":
		return cli.TabCreate(store, sess)
	case "delete":
		if len(args) < 3 {
			return errors.New(progname.Rewrite("usage: rysh tab <session-name> delete <tab-id>"))
		}
		return cli.TabDelete(store, sess, args[2])
	default:
		return fmt.Errorf("unknown tab subcommand: %s", args[1])
	}
}

func runLaneCommand(store *session.Store, args []string) error {
	// args = [<session-name>, <tab-id>, <subcommand>, ...]
	if len(args) < 3 {
		return errors.New(progname.Rewrite("usage: rysh lane <session-name> <tab-id> <list|create|delete> [<lane-id>]"))
	}
	sess := args[0]
	tabID := args[1]
	switch args[2] {
	case "list":
		return cli.LaneList(store, sess, tabID)
	case "create":
		return cli.LaneCreate(store, sess, tabID)
	case "delete":
		if len(args) < 4 {
			return errors.New(progname.Rewrite("usage: rysh lane <session-name> <tab-id> delete <lane-id>"))
		}
		return cli.LaneDelete(store, sess, tabID, args[3])
	default:
		return fmt.Errorf("unknown lane subcommand: %s", args[2])
	}
}

func runPaneGroupCommand(store *session.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("pane-group requires a subcommand: list, create, delete")
	}
	sess := flagVal(args, "--session")
	tabID := flagVal(args, "--tab")
	laneID := flagVal(args, "--lane")
	switch args[0] {
	case "list":
		return cli.PaneGroupList(store, sess, tabID, laneID)
	case "create":
		return cli.PaneGroupCreate(store, sess, tabID, laneID)
	case "delete":
		id := flagVal(args, "--id")
		if id == "" {
			return errors.New("pane-group delete requires --id <group-id>")
		}
		return cli.PaneGroupDelete(store, sess, tabID, laneID, id)
	default:
		return fmt.Errorf("unknown pane-group subcommand: %s", args[0])
	}
}

func runPaneCommand(store *session.Store, args []string) error {
	// args = [<session-name>, <tab-id>, <lane-id>, <subcommand>, ...]
	if len(args) < 4 {
		return errors.New(progname.Rewrite("usage: rysh pane <session-name> <tab-id> <lane-id> <list|create|delete> [...]"))
	}
	sess := args[0]
	tabID := args[1]
	laneID := args[2]
	subArgs := args[3:] // subcommand + remaining args
	switch subArgs[0] {
	case "list":
		return cli.PaneList(store, sess, tabID, laneID)
	case "create":
		paneGroupID := flagVal(subArgs, "--pane-group")
		return cli.PaneCreate(store, sess, tabID, laneID, paneGroupID)
	case "delete":
		if len(subArgs) < 2 {
			return errors.New(progname.Rewrite("usage: rysh pane <session-name> <tab-id> <lane-id> delete <pane-id>"))
		}
		return cli.PaneDelete(store, sess, subArgs[1])
	default:
		return fmt.Errorf("unknown pane subcommand: %s", subArgs[0])
	}
}

func runStackedPaneCommand(store *session.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("stacked-pane requires a subcommand: list, create")
	}
	sess := flagVal(args, "--session")
	tabID := flagVal(args, "--tab")
	laneID := flagVal(args, "--lane")
	pgID := flagVal(args, "--pane-group")
	switch args[0] {
	case "list":
		return cli.StackedPaneList(store, sess, pgID)
	case "create":
		return cli.StackedPaneCreate(store, sess, tabID, laneID, pgID)
	default:
		return fmt.Errorf("unknown stacked-pane subcommand: %s", args[0])
	}
}

func runPipelineCommand(store *session.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("pipeline requires a subcommand: list, enable, disable")
	}
	sess := flagVal(args, "--session")
	tabID := flagVal(args, "--tab")
	switch args[0] {
	case "list":
		return cli.PipelineList(store, sess)
	case "enable":
		return cli.PipelineEnable(store, sess, tabID)
	case "disable":
		return cli.PipelineDisable(store, sess, tabID)
	default:
		return fmt.Errorf("unknown pipeline subcommand: %s", args[0])
	}
}

// mustGetwd is the absolute, symlink-resolved working directory. It is what
// the session record's Path is stamped from (and the daemon's own cwd), so it
// must name the directory itself rather than the route taken to it: os.Getwd
// hands back $PWD verbatim when $PWD stats to the same place as ".", which
// makes a project entered through a symlink register under the symlink's name.
// The registry is keyed by session name but READ as "which project is this",
// so two spellings of one directory produce two sessions over one .rysh — see
// config.getwd, which resolves the same aliasing for the rysh dir itself.
func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	if resolved, err := filepath.EvalSymlinks(wd); err == nil {
		wd = resolved
	}
	if abs, err := filepath.Abs(wd); err == nil {
		return abs
	}
	return wd
}

// daemonWorkDir resolves the working directory the daemon anchors per-workdir
// state under (.rysh/browser-instances etc.): cfg.WorkingDirectory when set,
// else the process cwd. Mirrors WorkspaceActor.browserWorkDir.
func daemonWorkDir(cfg config.Config) string {
	if wd := strings.TrimSpace(cfg.WorkingDirectory); wd != "" {
		return wd
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return "."
}
