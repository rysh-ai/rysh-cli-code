// SPDX-License-Identifier: Apache-2.0

package actors

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/asynkron/protoactor-go/actor"

	"github.com/rysh-ai/rysh-cli-code/internal/progname"
)

// ---------------------------------------------------------------------------
// The ## command table
//
// handleRyshCommand used to be a 1074-line switch over 42 cases, with the help
// text written out separately by hand in ryshHelp. Nothing tied the two
// together, so a command could be added, renamed or aliased without its help
// changing — and the reverse. The aliases were the clearest symptom: ##model,
// ##pg, ##stack, ##rst, ##var and friends dispatched correctly but appeared in
// the help only as prose inside another command's description, if at all.
//
// This table is the single declaration of what a ## command is: its canonical
// name, its aliases, its help, and what runs it. handleRyshCommand looks a
// command up here; ryshHelp renders this; the unknown-command message is built
// from this. Adding a command without help, or documenting one that does not
// dispatch, is now a compile-time or test-time error rather than a slow drift.
// ---------------------------------------------------------------------------

// ryshCmd is the invocation being dispatched. Handlers historically took
// whichever subset of these they needed — most take (out, paneID, args), some
// also need the actor context, ##h needs the pane's input mode, and ##cron
// needs the raw untokenised text because its schedule is a quoted multi-field
// cron spec that strings.Fields would shred. Carrying all of it in one struct
// is what lets every table entry share a single signature.
type ryshCmd struct {
	ctx       actor.Context
	out       *strings.Builder
	paneID    string
	inputMode string
	// word is the command word as typed, so an entry with aliases knows which
	// name was used (##sandbox routes ##boat and ##hosted by it).
	word string
	// args is everything after the command word, so args[0] is the subcommand.
	args []string
	// rawText is the full command line including the ## prefix.
	rawText string
	// err is the failure the handler reported. Nil means success. Migrated
	// handlers return an error and their table entry records it here
	// (run: func(...) { c.err = w.handleX(...) }); the message is for the
	// caller's stderr / exit path, and a handler that also wants it on screen
	// still writes to out.
	//
	// Every handler used to communicate purely by writing prose into out, so a
	// caller — the CLI, and now `rysh script` — could not tell "worked" from
	// "refused". Handlers that have been audited for their failure modes set
	// this instead of (or as well as) writing an error line, and their table
	// entry sets statusAware so a script can trust the resulting exit code.
	err error
}

// firstArgOr returns the first argument, or def when there is none.
func (c *ryshCmd) firstArgOr(def string) string {
	if len(c.args) > 0 && c.args[0] != "" {
		return c.args[0]
	}
	return def
}

// ryshCommand is one entry in the table.
type ryshCommand struct {
	// name is the canonical spelling — the one the help lists.
	name string
	// aliases dispatch to the same handler. Declaring them here is what makes
	// them visible to the help and to the unknown-command message.
	aliases []string
	// help is the block of lines this command contributes to ##help, copied
	// verbatim from the hand-written original.
	help []string
	// helpRewrite marks a help line that must go through progname.Rewrite
	// because it names the binary.
	helpRewrite []bool
	// statusAware records that this command's handler has been audited for its
	// failure modes and reports every one of them into c.err, so a non-zero exit
	// code from it means something.
	//
	// The 41 handlers predate any notion of an exit status: they report trouble
	// by writing prose into out and returning normally. Migrating them is
	// mechanical but must be done per-command, and a script silently trusting a
	// 0 from an unmigrated command is worse than one that knows it cannot. This
	// flag is what `rysh exec --json` reports as "status_aware", so the
	// difference is visible rather than assumed.
	statusAware bool
	// run dispatches the command.
	run func(w *WorkspaceActor, c *ryshCmd)
}

// ryshCommands is ordered: the help renders in this order, which is the order
// the hand-written help used.
//
// Populated in init() rather than as a var initialiser. The entries close over
// handlers, and ##cron can fire an input that routes back through this table,
// so a direct initialiser is an initialisation cycle the compiler rejects.
var ryshCommands []ryshCommand

// ryshCommandIndex maps every name and alias to its entry. A duplicate name is
// a programming error and panics at startup rather than silently shadowing a
// command.
var ryshCommandIndex map[string]*ryshCommand

func init() {
	ryshCommands = []ryshCommand{
		{
			name: "help",
			help: []string{
				"  ##help                       show this help\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.ryshHelp(c.out) },
		},
		{
			name: "commands",
			help: []string{
				"  ##commands [list]            your own commands: scripts in .rysh/commands/<session>/, run as #<name>\n",
				"  ##commands path              where user commands are looked up (session dir, then shared)\n",
				"  ##commands show <name>       print a user command's script\n",
				"  ##commands new <name>        create a starter script for #<name> in this session's dir\n",
				"  ##commands new <n> --shared  create it in .rysh/commands/, for every session\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleUserCommandsCommand(c.out, c.args) },
		},
		{
			name:    "h",
			aliases: []string{"history"},
			help: []string{
				"  ##h, ##history               shell or AI prompt history (based on current mode)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleHistoryCommand(c.out, c.paneID, c.inputMode, c.args) },
		},
		{
			name: "native",
			help: []string{
				"  ##native [on|off]            native pass-through shell: bash owns the terminal (Esc Esc exits)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleNativeCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "new",
			help: []string{
				"  ##new tab                    create a new tab (also: ##rysh new tab)\n",
				"  ##new lane [tab]             create a new lane (default: active tab)\n",
				"  ##new pane [tab] [lane]      create a pane at the bottom of a lane (default: active tab+lane)\n",
				"  ##new grid <N>               stack N panes vertically in the active lane (e.g. ##new grid 4)\n",
				"  ##new grid <L>x<P>           build an L x P grid in the active tab (e.g. ##new grid 3x4)\n",
				"  ##new grid <T>x<L>x<P>       create T tabs x L lanes x P panes (e.g. ##new grid 2x3x4)\n",
				"  ##new stack <N>              add N stacked panes to the active pane group (aliases: ##new pg|panegroup <N>)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleNewInstance(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name:    "move",
			aliases: []string{"mv"},
			help: []string{
				"  ##move pane [<p>] to-lane <lane> [--tab <t>]   move a live pane into a lane, as its own stack\n",
				"  ##move pane [<p>] to-stacked-pane <pane>       join the stack that pane is in (also: to-stack <id>)\n",
				"  ##move pane [<p>] to-tab|to-new-lane|to-new-tab|here|out   other destinations\n",
				"  ##move pane [<p>] up|down|left|right           reorder in its stack / cross to the next lane\n",
				"  ##move stack [<s>] to-lane|to-tab|... | up|down|left|right  move a whole stack as one\n",
				"  ##move lane [<l>] to-tab <t> | to-new-tab | left|right      move a whole lane\n",
				"  ##move tab [<t>] left|right                    reorder the tab bar (alias: ##mv)\n",
				"                               position: --first|--last|--index <n>|--before <r>|--after <r>\n",
				"                               nothing restarts: the pane keeps its shell, scrollback and agent\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleMoveCommand(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name: "cmd",
			help: []string{
				"  ##cmd <scope> [sel] <cmd>    run a bash cmd in every pane of a scope (pane|pg/stack|lane|tab|ws)\n",
				"                               selectors: --ws/--tab/--lane/--pg/--pane <id|name|index>; e.g. ##cmd stack pwd\n",
				"                               --running <program|shell> targets only panes running that program\n",
				"                               --capture writes each pane's output to a file and prints where;\n",
				"                               it implies --running shell unless --running says otherwise\n",
				"  ##cmd capture [<pane>]       read captures back in the daemon — list them, or print one\n",
				"                               (shared panes and panes in a pipeline tab are excluded)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleCmdBroadcast(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name: "limit",
			help: []string{
				"  ##limit [list]               panes where claude/codex stopped at a usage limit, and when it resets\n",
				"  ##limit resume on|off <pane> [--text T]  type T (default: continue) into that pane once, after the reset\n",
				"  ##limit rotate <pane> <kind[:model]>[,...] [--context screen|none] | off  at a limit, continue on another provider's agent (claude <-> codex)\n",
				"  ##limit back <pane> [--now]  return a rotated pane to its own agent and conversation\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleLimit(c.out, c.args) },
		},
		{
			name: "prompt",
			help: []string{
				"  ##prompt <text>              (rysh script only) send a prompt and WAIT for the turn\n",
				"                               to finish; result in $RYSH_OUT, status in $RYSH_STATUS\n",
				"                               at the keyboard use prompt mode; from a shell: rysh prompt\n",
			},
			helpRewrite: []bool{false, false, true},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handlePromptCommandInfo(c.out) },
		},
		{
			name:    "llm",
			aliases: []string{"model"},
			help: []string{
				"  ##llm [list]                 list LLM providers/models from .rysh/llms (session default marked)\n",
				"                               (##model is an alias for ##llm)\n",
				"  ##llm add <p>/<name> [id]    declare a new model in .rysh/llms\n",
				"  ##llm use <provider>/<name>  set the session default LLM model (persists to .rysh/llms)\n",
				"  ##llm enable|disable <p>/<n> allow / refuse activation of a model (stays listed)\n",
				"  ##llm info <provider>/<name> show a model's properties\n",
				"  ##llm status                 show the model currently in effect\n",
				"  ##llm scopes                 show the model hierarchy and which level wins\n",
				"  ##<scope> model [<p>/<name>] bind an LLM model at any level of the hierarchy:\n",
				"                               session > workspace > tab > lane > stack > pane\n",
				"                               a narrower binding always wins; \\\"default\\\" clears one level\n",
				"                               e.g. ##lane model anthropic/fable5, ##pane model openai/gpt-4o\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleLLMCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "session",
			help: []string{
				"  ##session                    show current session details (alias: ##session info)\n",
				"  ##session list               list all known sessions (current marked with >)\n",
				"  ##session switch <name>      start another session's daemon + how to attach\n",
				"  ##session reload             flush this session's state to KV and refresh its record\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleSessionSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name:    "ws",
			aliases: []string{"workspace"},
			help: []string{
				"  ##ws, ##workspace            list workspaces (default: list)\n",
				"  ##ws create <name> <api_key> create a workspace (working_directory ~/, upstream key) + persist it\n",
				"  ##ws trust                   show what this workspace's config files ask for and trust them here\n",
				"  ##ws trust status            is this workspace's config trusted on this machine\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleWorkspaceCommand(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name: "tab",
			help: []string{
				"  ##tab                        list all tabs (default: list)\n",
				"  ##tab  list                  list all tabs\n",
				"  ##tab  list-panes [--tab <tab-id>]  list panes of a tab (default: active tab)\n",
				"  ##tab  name <tab-name>       rename the active tab (also: ##rysh tab name, ctrl+t r)\n",
				"  ##tab  name <tab-id> <name>  rename the tab with that id (see ##tab list)\n",
				"  ##tab  delete <tab-id>       close that tab and everything in it (refuses the last tab)\n",
				"  ##tab  orientation [horizontal|vertical|toggle]  tab bar as a top strip or a left column (also: ctrl+t v)\n",
				"  ##tab  pipeline enable       enable pipeline mode for the active tab\n",
				"  ##tab  pipeline disable      disable pipeline mode for the active tab\n",
				"  ##tab  delete <tab-id>       delete the tab with that id (see ##tab list)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleTabCommand(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name: "pane",
			help: []string{
				"  ##pane                       show active pane details (default: info)\n",
				"  ##pane info                  show active pane details\n",
				"  ##pane info <pane>           show that pane (id, title or given-name)\n",
				"  ##pane info [<pane>] --json  the same as one JSON object (for scripts and the SDKs)\n",
				"  ##pane new [--worktree [branch]]  new pane; --worktree runs it in its own git worktree\n",
				"                               (branch pane/<alias>; removed on close if clean, KEPT if dirty)\n",
				"  ##pane new --json ...        report the new pane as JSON (alias, tab_id, …); --json goes first\n",
				"  ##pane new --claude [prompt] new pane running an interactive claude, session id recorded\n",
				"                               in ##pane meta (claude.session_id); the prompt is passed at launch\n",
				"  ##pane meta [--pane <ref>] list|get <k>|set <k> <v>|delete <k>   per-pane notes for whoever\n",
				"                               is driving it (rysh stores them, never reads them)\n",
				"  ##pane sync [on|off] [--pane <ref>]  pause/resume a pane's live repaint in web clients\n",
				"                               (off: the pane keeps running, browsers hold its last screen)\n",
				"  ##pane sync off --all [--except <ref>]...  pause every pane but this one and agents boards\n",
				"                               (also --tab <tab>; `on --all` resumes; `list` shows paused)\n",
				"  ##pane list [--tab <tab-id>] list panes of a tab (default: active tab)\n",
				"  ##pane list --all            list panes of every tab; --json prints {\"panes\":[...]}\n",
				"  ##pane name <name>           set a given-name for the active pane (unique per lane)\n",
				"  ##pane name <pane-id> <name> set a given-name for the pane with that id (see ##pane list)\n",
				"  ##pane listen <id|alias> [--allow-sh] listen to another pane's shared output; --allow-sh lets its sh:softdev events run here (a listener restored after a restart comes back without it)\n",
				"  ##pane unlisten              stop listening\n",
				"  ##pane provider [name [model]] show or override the active pane's LLM provider (persisted; \\\"default\\\" clears)\n",
				"  ##pane model [<p>/<name>]     show or switch the active pane's model via .rysh/llms (also: list, scopes, default)\n",
				"  ##pane delete <pane-id>      delete the pane with that id (see ##pane list)\n",
				"  ##pane share start           start sharing pane to remote upstream\n",
				"  ##pane share stop            stop sharing pane\n",
				"  ##pane share status          show sharing status\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePaneCommand(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name: "share",
			help: []string{
				"  ##share pane [view|control]   share the active pane to upstream\n",
				"  ##share panegroup [view|ctrl] share the active pane group\n",
				"  ##share lane [view|control]   share the active lane\n",
				"  ##share tab [view|control]    share the active tab\n",
				"  ##share list                  list all active shares\n",
				"  ##share status                show share status for active pane\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleShareCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "unshare",
			help: []string{
				"  ##unshare pane                stop sharing the active pane\n",
				"  ##unshare panegroup           stop sharing the active pane group\n",
				"  ##unshare lane                stop sharing the active lane\n",
				"  ##unshare tab                 stop sharing the active tab\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleUnshareCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "upstream",
			help: []string{
				"  ##upstream connect <url> <api-key>  connect to a rysh server (resolves the workspace id, writes the config)\n",
				"  ##upstream status             show upstream configuration and status\n",
				"  ##upstream my-shares          list shares published from this session\n",
				"  ##upstream list-remote        list all shares in the workspace (from server)\n",
				"  ##upstream subscribe <id>     subscribe to a remote share\n",
				"  ##upstream unsubscribe        stop subscribing to remote share\n",
				"  ##upstream follow on|off      move your own view with the sharer's focus\n",
				"  ##upstream send <text>        send command to active remote share\n",
				"  ####<command>                 run ##<command> on the shared source pane (control subscriber)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleUpstreamCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "remote",
			help: []string{
				"  ##remote add <ssh-alias> [--session <name>] [--dir <ws>]  show a remote rysh session's tabs here, over your own ssh\n",
				"  ##remote list                 remote hosts, their state and tab count\n",
				"  ##remote remove <ssh-alias>   drop a host's tabs (its panes keep running remotely)\n",
				"  ##remote reconnect <ssh-alias>  retry a disconnected host now\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleRemoteCommand(c.out, c.args) },
		},
		{
			name: "task",
			help: []string{
				"  ##task add|list|show|claim|release|handoff|done  the session's task board (atomic claim, @mention hand-off)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleTaskCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "swarm",
			help: []string{
				"  ##swarm <n 2..8> [--review <who>] <prompt>  split a goal into n parts, one task + worktree + pane each; a merger task starts when all are done\n",
				"  ##swarm status                 the session's swarms (starts a ready merger)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleSwarmCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "onboard",
			help: []string{
				"  ##onboard templates | template <name>  start from a template: review-my-pr, fix-a-bug (own worktree), nightly-report (07:00 schedule)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleOnboardCommand(c.out, c.paneID, c.args) },
		},
		{
			// RN-5 / SEP-4 (founder 2026-12-15): one command for sandboxes, with
			// the old names as full aliases (no deprecation text) that behave
			// exactly as before. See sandboxCommandRoute.
			name:    "sandbox",
			aliases: []string{"boat", "hosted"},
			help: []string{
				"  ##sandbox                     aliases ##boat, ##hosted (the same command)\n",
				"  ##sandbox [--llm anthropic|gemini|openai[/model]] [--name N]  start a run on rysh.ai's hosted runner and attach (uses upstream: from rysh.config.yaml); with --llm your model key is passed into the run, where programs in it can read it\n",
				"  ##sandbox list                your hosted runs\n",
				"  ##sandbox attach [run-id]     show a running hosted run's tabs here\n",
				"  ##sandbox stop [run-id]       end a run and delete its key from this machine\n",
				"  ##sandbox fork [run-id] [-n N] [--llm …]  start N runs from a running run's current state (only where the server enables it)\n",
				"  ##sandbox snapshot [run-id] --name N  keep a run's files under a name; ##sandbox snapshots lists, ##sandbox up --from <id> starts from one\n",
				"  ##sandbox status              is the connection and are the model keys in place\n",
				"  ##sandbox move [<pane>] [--yes]  move an agent pane's repo + session into a sandbox (shows what leaves first)\n",
				"  ##sandbox back [<pane>]      bring a moved pane's work back from its sandbox\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				if sandboxCommandRoute(c.word, c.args) == "boat" {
					c.err = w.handleBoatCommand(c.out, c.paneID, c.args)
					return
				}
				c.err = w.handleHostedCommand(c.out, c.args)
			},
		},
		{
			name: "company",
			help: []string{
				"  ##company                     the AI-native company this session is bound to (design 037)\n",
				"  ##company orders|enquiries|activity   list them as text\n",
				"  ##company refresh             ask the follower to fetch now\n",
				"  ##company open                open the company view in this pane\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleCompanyCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "config",
			help: []string{
				"  ##config load [file]          bind this session to the company in a downloaded rysh.config.yaml\n",
				"                                (no file: the newest *.rysh.config.yaml in the session dir, ~/Downloads,\n",
				"                                ~/Desktop; opens the company view; agents and ##claude get company_* tools)\n",
				"  ##config show                 what this session is bound to\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleConfigCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "lane",
			help: []string{
				"  ##lane list                  list lanes in the active tab\n",
				"  ##lane info                  show active lane details\n",
				"  ##lane name <lane-name>      rename the active lane (also: ##rysh lane name)\n",
				"  ##lane delete <lane-id>      delete the lane with that id (see ##lane list)\n",
				"  ##lane collapse [<lane>]     fold a lane to a strip (id, index or name; default: active)\n",
				"  ##lane expand [<lane>|all]   open a folded lane again\n",
				"  ##lane toggle [<lane>]       collapse or expand\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleLaneCommand(c.out, c.paneID, c.args) },
		},
		{
			name:    "panegroup",
			aliases: []string{"pg", "stack"},
			help: []string{
				"  ##panegroup, ##pg            show active pane group details (default: info)\n",
				"  ##panegroup info             show active pane group details\n",
				"  ##panegroup list             list pane groups in the active tab\n",
				"  ##panegroup layout           show lane layout overview\n",
				"  ##panegroup delete <group-id> delete the pane group with that id (see ##panegroup list)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePaneGroupCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "public",
			help: []string{
				"  ##public pane print          print public output of the active pane (as shown, not filtered)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePublicCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "private",
			help: []string{
				"  ##private pane print         print raw (private) output of the active pane\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePrivateCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "snap",
			help: []string{
				"  ##snap                       copy private buffer to clipboard (default)\n",
				"  ##snap private               copy private buffer to clipboard\n",
				"  ##snap public                copy public output buffer to clipboard (as shown, not filtered)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.cmdSnap(c.out, c.paneID, c.firstArgOr("private")) },
		},
		{
			name:    "pipe",
			aliases: []string{"pipeline"},
			help: []string{
				"  ##pipe, ##pipeline           pipeline commands (default: help)\n",
				"  ##pipe list                  list loaded pipelines\n",
				"  ##pipe load <file>           load a pipeline from .rysh/pipelines/<file>\n",
				"  ##pipe unload <name>         remove a loaded pipeline\n",
				"  ##pipe run [name]            run a pipeline (default: first loaded)\n",
				"  ##pipe status                show pipeline execution status\n",
				"  ##pipe clear                 clear pipeline output\n",
				"  ##pipe name <name>           set the pipeline name label\n",
				"  ##pipe placeholder add       add a new pipeline placeholder (lane)\n",
				"  ##pipe placeholder list      list current placeholders\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePipelineCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "rysh",
			help: []string{
				"  ##rysh restart               restart the session on the rebuilt rysh binary (--upgrade --force; snapshots first)\n",
				"  ##rysh snapshot              save names, pane meta, claude sessions, cron + layout to a file\n",
				"  ##rysh restore [latest|<file>] [--dry-run] [--force]  put a snapshot back onto this session\n",
				"  ##rysh meeting …             alias of ##meeting … (e.g. ##rysh meeting new --title Standup)\n",
				"  ##rysh web start [--bind <addr>] [--port <n>] [--username <u> --password <p>] [--ngrok]  start the web UI server (parameters are saved and reused on restart)\n",
				"  ##rysh web stop              stop the web UI server\n",
				"  ##rysh web status            show bind address, port, login, public URL + what a restart will serve\n",
				"  ##rysh web ngrok [start|stop|status]  publish this session at a public HTTPS URL\n",
				"  ##rysh web auth username=<u> password=<p>  set the web UI login (30-day token)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleRyshSelfCommand(c.ctx, c.out, c.paneID, c.args) },
		},
		{
			name: "email",
			help: []string{
				"  ##email [status]              show the selected email provider and missing configuration\n",
				"  ##email use imap-smtp        keep an existing mailbox via IMAP + SMTP\n",
				"  ##email use mailgun          use Mailgun API + signed inbound webhooks\n",
				"  ##email threads [<address>]  list e-mail conversations, newest first\n",
				"  ##email thread <id>          show one conversation (headers only)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleEmailCommand(c.out, c.args) },
		},
		{
			name: "mode",
			help: []string{
				"  ##mode list                  list enabled + available input modes for the active pane\n",
				"  ##mode new <mode>            enable a mode (shell|prompt(ai)|rysh|chat|external|web)\n",
				"  ##mode new web [--profile N] [url]  enable web mode bound to a browser profile\n",
				"  ##mode delete <mode>         disable a mode (shell cannot be disabled)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleModeSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name: "webai",
			help: []string{
				"  ##webai [--pane <id|name>] <prompt>  prompt a pane's web AI (default: this pane; --pane targets another)\n",
				"  ##webai [--pane <id|name>] history [print] [N]  print a pane's last N Ask Rysh turns (default 5)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.sendWebAIPrompt(c.out, c.paneID, strings.Join(c.args, " ")) },
		},
		{
			name: "preview",
			help: []string{
				"  ##preview [port]             open this pane's dev server (a loopback port it listens on) in its browser\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePreview(c.out, c.paneID, c.args) },
		},
		{
			name: "auto",
			help: []string{
				"  ##auto web|task|agent|humanoid|code save|run|list|show|delete  reusable prompt automations (web recipes, plain tasks, named agents/humanoids, project code)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleAutoCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "web",
			help: []string{
				"  ##web headless on|off|status|login    CLI-owned headless Chromium (runs without the desktop app)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleWebCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "hop",
			help: []string{
				"  ##hop <pane-name|pane-id>    hop output + agent memory to another pane (session fork)\n",
				"  ##hop resume                 resume the AI with the hopped session\n",
				"  ##hop status                 show hop state for active pane\n",
				"  ##hop clear                  clear hopped content\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleHopCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "grounding",
			help: []string{
				"  ##grounding                  show grounding state for active pane\n",
				"  ##grounding off|prompt|enforced  override grounding mode (persisted per pane)\n",
				"  ##grounding reset            clear the override, revert to default\n",
				"  ##grounding report           show the last grounding report\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleGroundingCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "cron",
			help: []string{
				"  ##cron add|list|edit|run|rm|logs  schedule rysh inputs (##auto web, @agent, prompts) in-daemon\n",
				"  ##>...                       event pass-through (forwarded to NATS as-is)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleCronCommand(c.ctx, c.out, c.paneID, c.rawText) },
		},
		{
			name: "trigger",
			help: []string{
				"  ##trigger add|list|logs|rotate|rm  signed webhooks (127.0.0.1) that start an @agent or prompt\n",
				"  ##trigger listen|stop|status       the loopback listener (default port 23320)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleTriggerCommand(c.out, c.rawText) },
		},
		{
			name: "crew",
			help: []string{
				"  ##crew sync [name]           schedule crews added with rysh crew add now (and start <name>)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleCrewCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "agent",
			help: []string{
				"  ##agent spawn <name>          load .rysh/agents/<name>/SKILL.md\n",
				"  ##agent spawn <name> <prompt> spawn agent inline\n",
				"  ##agent spawn-all [dir]       spawn all (default: .rysh/agents)\n",
				"  ##agent list                  list all autonomous agents\n",
				"  ##agent show <name>           print an agent's recipe (its skill file)\n",
				"  ##agent delete <name>         delete an agent\n",
				"  ##agent register-output       route agent output to pane chat\n",
				"  ##agent unregister-output      stop routing output to pane\n",
				"  ##agent reload-prompts        reload rysh-cli-agent-prompts/ + override dir (effective next prompt)\n",
				"  ##agent metrics               dump per-tool / LLM / compaction metrics\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleAgentSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name: "humanoid",
			help: []string{
				"  ##humanoid spawn <name>       load .rysh/humanoids/<name>/SKILL.md (agent + external channels)\n",
				"  ##humanoid spawn-all [dir]    spawn all (default: .rysh/humanoids)\n",
				"  ##humanoid stop <name>        stop a running humanoid (its skill file is kept)\n",
				"  ##humanoid list               running + paused + stopped humanoids, with channel status\n",
				"  ##humanoid show <name>        print a humanoid's recipe (its skill file)\n",
				"  ##humanoid channels <name>    show a humanoid's configured channels\n",
				"  ##humanoid channel start|stop <name> <channel>  connect/disconnect one channel\n",
				"  ##humanoid governance <name> ai|human  autonomous, or draft-and-confirm before each reply\n",
				"  ##humanoid pair list|approve  review and approve inbound contact pairing requests\n",
				"  ##humanoid activate|deactivate <name>  bench or revive a humanoid\n",
				"  ##humanoid register-output|unregister-output  route humanoid output to pane chat\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleHumanoidSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name: "image",
			help: []string{
				"  ##image <path>                attach an image to the next prompt in this pane\n",
				"  ##image clear                 clear any pending image\n",
				"  @agent-name <prompt>          send prompt to autonomous agent or humanoid\n",
				"  @@agent-name stop             stop autonomous agent or humanoid\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleImageCommand(c.out, c.paneID, c.args) },
		},
		{
			name:    "secret",
			aliases: []string{"secrets"},
			help: []string{
				"  ##secret new <NAME> <VALUE> [--no-persist] [--tab <tab>]  workspace secret (--tab for a tab); persisted to .rysh/secrets/<scope>/<NAME> by default\n",
				"  ##secret list [--tab <tab>]   list the workspace's (or a tab's) secrets\n",
				"  ##secret get <NAME> [--tab <tab>]   resolve a secret as a skill here would (tab→workspace→env)\n",
				"  ##secret demo <NAME> [--tab <tab>]  print a hash and a fake same-shaped value instead of the secret (screen-safe)\n",
				"  ##secret delete <NAME> [--tab <tab>]  remove a session + persisted secret (alias: ##secrets)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleSecretSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name:    "variable",
			aliases: []string{"variables", "var"},
			help: []string{
				"  ##variable new <NAME> <VALUE> [--no-persist] [--tab <tab>]  env variable (.rysh/variables); like ##secret but visible to the LLM (aliases: ##var, ##variables)\n",
				"  ##variable list|get|delete [--tab <tab>]   list/resolve/remove workspace (or tab) variables\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleVariableSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name:    "snat",
			aliases: []string{"rst"},
			help: []string{
				"  ##snat status|on|off|reset|mode|list  SecretNAT/ReSet: reversible secret translation — the LLM provider\n",
				"                                never sees real secrets; tools still get real values (alias: ##rst)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleSnatSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name: "proxy",
			help: []string{
				"  ##proxy [status]              governance proxy: route wrapped agent CLIs through rysh\n",
				"  ##proxy on|off                enable/disable the proxy for this session (default: off)\n",
				"  ##proxy switch [<account>]    list claude accounts, or move every proxied claude to <account> (no restart)\n",
				"  ##proxy audit                 show the proxied-request audit log\n",
				"  ##proxy check <cli>           run a CLI once and report whether its traffic was governed\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleProxyCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "cost",
			help: []string{
				"  ##cost                        token + dollar spend for this session\n",
				"  ##cost week|7d                spend over the last 7 days\n",
				"  ##cost budget <n>             set a spend ceiling (e.g. ##cost budget 500k)\n",
				"  ##cost csv [week]             cost per pane, agent and task as CSV in <rysh dir>/reports\n",
				"  ##cost history [7|30|90] [by model|workspace|day] [csv]\n" +
					"                                this machine's Claude Code / Codex usage (list-price equivalent)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleCostCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "report",
			help: []string{
				"  ##report daily                when the daily report is written (notify.daily_report), and the last one\n",
				"  ##report daily --now          write a report of the last 24 hours to <rysh dir>/reports now\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleReportCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "memory",
			help: []string{
				"  ##memory [list]               what agents remember across sessions in this workspace (+ policy state)\n",
				"  ##memory show <id>            one memory (credential-shaped entries are withheld, never shown)\n",
				"  ##memory add [--kind fact|preference|note] <text>  remember something (secrets are refused)\n",
				"  ##memory forget <id>|--all    delete memories; agents stop seeing them on the next prompt\n",
				"  ##memory path                 the folder (.rysh/memory/entries, one file per memory; edit by hand)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleMemoryCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "search",
			help: []string{
				"  ##search <query>              search what was said: pane output, claude/codex transcripts, shell history\n",
				"                               (this session; --all-sessions or --session <name> for others; --pane <id>;\n",
				"                               --regex for RE2; --json). Secrets are redacted before matching.\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleSearchCommand(c.out, c.args) },
		},
		{
			name: "policy",
			help: []string{
				"  ##policy                      show the resolved policy (.rysh/policy.yaml + org policy; fail-closed)\n",
				"  ##policy reload               re-read the policy file(s)\n",
				"  ##policy test <file> [--since 7d]  dry-run a candidate policy against last week's claude shell calls\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handlePolicyCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "replay",
			help: []string{
				"  ##replay status               session capture state (opt-in per session)\n",
				"  ##replay export [--pane <id>] [-o <file>]  export captured output as asciicast v2\n",
				"  ##replay play [--pane <id>] [--from <dur|ts>] [--speed <n|max>]  replay into a dedicated read-only pane\n",
				"                                (focused replay pane: space pause, ←/→ seek ∓10s, +/- speed, q close)\n",
				"  ##replay play --here          v1 behavior: replay into this pane instead\n",
				"  ##replay stop                 cancel an in-progress replay\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleReplayCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "worktree",
			help: []string{
				"  ##worktree new <branch>       create a git worktree for isolated agent work\n",
				"  ##worktree list|status        list worktrees / show the active one\n",
				"  ##worktree cwd <branch>       run this pane group in the worktree (new panes start there)\n",
				"  ##worktree merge <branch> [--confirm]  gated merge back (shows a diff first)\n",
				"  ##worktree remove <branch>    remove a worktree (dirty trees are preserved)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleWorktreeCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "review",
			help: []string{
				"  ##review diff [--pane P] [--base REF]   what an agent pane's worktree changed against its base\n",
				"  ##review file <path> [--cursor N]       one changed file's hunks, a page at a time\n",
				"  ##review comment --pane P <file>:<line> <text>  attach a review comment (sent only by ##review send)\n",
				"  ##review comments [--pane P] [--all]    read a pane's review comments\n",
				"  ##review resolve|reopen|delete --pane P <id>  change a comment\n",
				"  ##review send --pane P [<id>…]          send the open comments to the pane's agent (inbox, never typed)\n",
				"  ##review approve --pane P <title>       show the approve plan; with --plan-token T commit exactly it, push, open the PR\n",
				"  ##review status [--pane P]              the pane's last approve and its PR\n",
				"  ##review pr <n> [claude flags]          review pull request n here: a read-only claude in its own worktree\n",
				"  ##review pr <n> post [<head sha>]       post that reviewer's findings as one COMMENT review\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				w.handleReviewCommand(c.out, c.paneID, c.args)
			},
		},
		{
			name: "checkpoint",
			help: []string{
				"  ##checkpoint [list]           this pane's file checkpoints (1 = newest)\n",
				"  ##checkpoint save [label]     snapshot the pane's git work tree now\n",
				"  ##checkpoint diff [n]         what changed since checkpoint n\n",
				"  ##checkpoint restore <n>      put checkpoint n back (current files saved first)\n",
				"  ##checkpoint undo             undo the last agent turn's edits (also: rysh undo)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleCheckpointCommand(c.out, c.paneID, c.args)
			},
		},
		{
			name: "artifact",
			help: []string{
				"  ##artifact [list] [--json]    HTML artifacts this pane's agent wrote in .rysh/artifacts/\n",
				"  ##artifact open <name>.html   open one in the panel beside the pane (desktop and web)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleArtifactCommand(c.out, c.paneID, c.args)
			},
		},
		{
			name: "hooks",
			help: []string{
				"  ##hooks [list]                lifecycle hooks from .rysh/hooks.yaml (pre-tool gates)\n",
				"  ##hooks reload                re-read .rysh/hooks.yaml\n",
				"  ##hooks approve               show every run: line and approve them on this machine\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleHooksCommand(c.out, c.args) },
		},
		{
			name: "peer",
			help: []string{
				"  ##peer connect <url> --key-secret <name>  connect to a workspace peer board\n",
				"  ##peer status|disconnect       inspect or leave the peer board\n",
				"  ##peer init|join|register      register a leader or worker endpoint\n",
				"  ##peer project|enroll|listen   configure local delegated execution\n",
				"  ##peer task|leader|send        coordinate addressed tasks and results\n",
				"  ##peer board open             open roster, task and listener view\n",
				"  ##peer help                   full coordination command reference\n",
				"  ##peer post <text>             share an explicit message with peers\n",
				"  ##peer reply <root-id> <text>   reply to a peer thread\n",
				"  ##peer tail [--after <seq>] [--json]  read peer messages\n",
				"  rysh peer watch               follow messages in a terminal\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handlePeerCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "board",
			help: []string{
				"  ##board open                  open the agents board pane\n",
				"  ##board attach <pane>         show the board in an idle shell pane (ends its shell; never a busy pane)\n",
				"  ##board post <text>           post a milestone to the agents board\n",
				"  ##board reply <thread> <text> reply under an existing thread\n",
				"  ##board copy [worker] [N]     copy agent messages to the clipboard, unwrapped\n",
				"  ##board output [worker] [N] html|pdf  write them to an HTML page or PDF and open it\n",
				"                                (board pane keys: y newest, Y visible, o visible as HTML)\n",
				"  (agents post silently instead: rysh board post --as <pane-id> <text>)\n",
			},
			helpRewrite: []bool{false, false, false, false, false, false, false, true},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleBoardCommand(c.out, c.paneID, c.args) },
		},
		{
			name:        "meeting",
			help:        meetingHelp,
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleMeetingCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "fleet",
			help: []string{
				"  ##fleet list                  the fleets this session knows about\n",
				"  ##fleet show <name>           one fleet, its board and its members\n",
				"  ##fleet register <name>       track a fleet (opens no panes)\n",
				"  ##fleet state <name> up|down  where it is in its lifecycle\n",
				"  ##fleet forget <name>         drop it from the registry (panes keep running)\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleFleetCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "ansa",
			help: []string{
				"  ##ansa send <@name|id> <text> deliver a shell line to another pane (agent nervous system)\n",
				"  ##ansa prompt <@name|id> <t>  deliver a prompt to another pane\n",
				"  ##ansa who [--meta k[=v]]     list addressable panes + ids (duplicate names flagged);\n",
				"                                --meta fleet.role lists only panes in a fleet\n",
				"  ##ansa interrupt <@name|id>   cancel the turn in that pane (ESC, never a signal)\n",
				"  ##ansa interrupt --fleet <n>  cancel the turn in every pane of THAT fleet\n",
				"  ##ansa interrupt --all-fleets same, for every fleet in the session\n",
				"  ##ansa keys <@name|id> <key>.. press named keys in ONE pane: esc, esc*2, up, ctrl+u, …\n",
				"                                (enter, tab, ctrl+c and other submit/signal keys need --force)\n",
				"  ##ansa keys --claude-session <id> <key>..  same, addressed by claude.session_id\n",
				"  (agents route silently instead: rysh ansa send|keys <@name|id> -- <text|keys>)\n",
			},
			helpRewrite: []bool{false, false, false, false, false, false, false, false, false, false, true},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleAnsaCommand(c.out, c.paneID, c.args) },
		},
		{
			name:        "skills",
			help:        skillsHelp,
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { c.err = w.handleSkillsCommand(c.out, c.paneID, c.args) },
		},
		{
			name: "claude",
			help: []string{
				"  ##claude [args]              run claude in THIS pane, resumed automatically after a\n",
				"                               session stop/start (session id pinned to the pane id)\n",
				"  ##claude new [args]          same, but start a fresh conversation under a NEW id\n",
				"  ##claude --fresh-session     start over KEEPING the pane id; the old transcript is\n",
				"                               renamed beside itself, not deleted\n",
				"  ##claude --resume-dir <dir>  --fresh-session, first prompt <dir>/<pane id>.resume.md;\n",
				"                               a relative <dir> is under .rysh/resumes/ (e.g. wayto/1);\n",
				"                               refuses (changing nothing) if it is missing or empty\n",
				"  ##claude --prompt-file <f>   start with <f> as the first prompt — one-shot: unlike a\n",
				"                               quoted prompt arg it is never replayed on restore\n",
				"  ##claude --cwd <dir>         start it in <dir> (absolute, plain characters): the launch\n",
				"                               line cd's there first and agent.cwd records it — for a\n",
				"                               pane whose shell you did not cd yourself, e.g. another one:\n",
				"                               rysh exec --pane-id <p> -- '##claude --cwd <d> --prompt-file <f>'\n",
				"                               --session-id/--resume/--continue are rysh's (the pane\n",
				"                               id) and refused; use new or --fresh-session\n",
				"                               runs autonomously (--dangerously-skip-permissions);\n",
				"                               pass --permission-mode manual to be asked instead\n",
				"  ##claude account             list subscription accounts (workspace secrets\n",
				"                               CLAUDE_<NAME>_OAUTH_TOKEN) and the active one\n",
				"  ##claude account use <name>  every claude rysh starts uses that account (per-user:\n",
				"                               all sessions on this machine); --restart restarts idle\n",
				"                               ones now (resumed), --restart --now busy ones too\n",
				"  ##claude account off         back to each claude's own login (same flags)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentClaude, c.args)
			},
		},
		{
			name: "codex",
			help: []string{
				"  ##codex [args]               run codex in THIS pane, resumed automatically after a\n",
				"                               session stop/start (session id read back from codex)\n",
				"  ##codex new [args]           same, but start a fresh conversation in this pane\n",
				"  ##codex --fresh-session      same as new — codex issues its own ids, so a fresh one\n",
				"                               cannot be pinned to the pane id\n",
				"                               runs autonomously (approvals and sandbox bypassed);\n",
				"                               pass -a on-request to be asked instead\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentCodex, c.args)
			},
		},
		{
			name: "opencode",
			help: []string{
				"  ##opencode [new] [args]      run OpenCode in THIS pane, started again in its\n",
				"                               directory after a session stop/start (SC-E1)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentOpenCode, c.args)
			},
		},
		{
			name: "cursor",
			help: []string{
				"  ##cursor [new] [args]        run Cursor's agent (cursor-agent) in THIS pane,\n",
				"                               continued after a session stop/start; runs with\n",
				"                               --force unless you pass --mode / --plan / -f\n",
				"                               (the rysh proxy cannot govern it: rysh agents)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentCursor, c.args)
			},
		},
		{
			name: "grok",
			help: []string{
				"  ##grok [new] [args]          run Grok Build (grok) in THIS pane, continued after a\n",
				"                               session stop/start; grok asks before its tools run\n",
				"                               (rysh adds no --always-approve; the rysh proxy cannot\n",
				"                               govern it yet: rysh agents) (T3-1)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentGrok, c.args)
			},
		},
		{
			name: "kiro",
			help: []string{
				"  ##kiro [new] [args]          run Kiro CLI (kiro-cli) in THIS pane, resumed after a\n",
				"                               session stop/start; kiro asks before its tools run\n",
				"                               (rysh adds no --trust-all-tools; the rysh proxy cannot\n",
				"                               govern it: rysh agents) (T3-1)\n",
				"  ##kiro --sandbox <profile> [args]\n",
				"                               the same in a macOS rysh sandbox, where every shell\n",
				"                               command passes the rysh policy first (KIRO-GOV)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentKiro, c.args)
			},
		},
		{
			name: "antigravity",
			help: []string{
				"  ##antigravity [new] [args]   run the Antigravity CLI (agy) in THIS pane, continued\n",
				"                               after a session stop/start; agy asks before its tools\n",
				"                               run (not governed by the rysh proxy: rysh agents)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentAntigravity, c.args)
			},
		},
		{
			name: "pi",
			help: []string{
				"  ##pi [new] [args]            run Pi (pi) in THIS pane, continued after a session\n",
				"                               stop/start; pi has NO approval step and no sandbox: it\n",
				"                               runs its tools as you without asking (to confine it,\n",
				"                               use a rysh Sandbox); the rysh proxy cannot govern it:\n",
				"                               rysh agents (T3-1b)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentPi, c.args)
			},
		},
		{
			name: "muse",
			help: []string{
				"  ##muse [new] [args]          run Meta's Muse Code (muse) in THIS pane, started again\n",
				"                               in its directory after a session stop/start; muse asks\n",
				"                               by its own permission profile (rysh adds no --yolo; the\n",
				"                               rysh proxy cannot govern it: rysh agents) (T3-1b)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentMuse, c.args)
			},
		},
		{
			name: "fx",
			help: []string{
				"  ##fx [new] [args]            run fx (fx.sh) in THIS pane, continued after a session\n",
				"                               stop/start; fx uses its own permission mode (rysh adds\n",
				"                               no --full-access; the rysh proxy cannot govern it: rysh\n",
				"                               agents) (T3-1b)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentFx, c.args)
			},
		},
		{
			name: "acp",
			help: []string{
				"  ##acp <command> [args]       run any ACP agent in THIS pane through rysh's own ACP\n",
				"                               client, e.g. ##acp kiro-cli acp, ##acp agy acp,\n",
				"                               ##acp grok agent stdio; every tool permission is asked\n",
				"                               here (Enter = reject); rysh grants no file or terminal\n",
				"                               access of its own, but the agent runs as you and its\n",
				"                               tools can still touch files: it is NOT sandboxed (to\n",
				"                               confine it, use a rysh Sandbox: rysh sandbox create);\n",
				"                               no shell keys pass (##pane secret-env) (T3-1)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleNativeAgentCommand(c.out, c.paneID, nativeAgentACP, c.args)
			},
		},
		{
			name: "agents",
			help: []string{
				"  ##agents [tree]              every agent pane: kind, running or not, the pane that\n",
				"                               started it (as reported by the caller), fleet role\n",
				"  ##agents stop-all            hard-stop EVERY agent pane in this session, verified\n",
				"                               by process state (the issuing pane last); limits:\n",
				"                               agents: max_agent_panes / max_children in the config\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleAgentsCommand(c.out, c.paneID, c.args)
			},
		},
		{
			name: "action",
			help: []string{
				"  ##action <name> [@pane|id]   send a repository action prompt to an agent pane:\n",
				"                               review | create-pr | fix-errors | resolve-conflicts\n",
				"  ##action list | path <name>  the prompt files (.rysh/actions/<name>.md; edit them)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handleActionCommand(c.out, c.paneID, c.args)
			},
		},
		{
			name: "prompts",
			help: []string{
				"  ##prompts list [--json]      the prompt library: repo .rysh/prompts, ~/.rysh/prompts, built-ins\n",
				"  ##prompts show <name>[@v]    one prompt, header and body\n",
				"  ##prompts use <name>[@v] [k=v ...] [--pane <ref>]  type it into this pane (or <ref>)\n",
			},
			statusAware: true,
			run: func(w *WorkspaceActor, c *ryshCmd) {
				c.err = w.handlePromptsCommand(c.out, c.paneID, c.args)
			},
		},
		{
			name: "mcp",
			help: []string{
				"  ##mcp add <name> http <url>   connect an MCP server (tools→agents)\n",
				"  ##mcp add <name> stdio <cmd>  spawn a stdio MCP server\n",
				"  ##mcp list                    list MCP servers + status\n",
				"  ##mcp tools <name>            list a server's tools\n",
				"  ##mcp remove <name>           disconnect + forget a server\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleMCPSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name: "forge",
			help: []string{
				"  ##forge add <name> <spec>     ingest an API spec + generate artifacts\n",
				"  ##forge list                  list configured integrations\n",
				"  ##forge diff <name> <spec>    operation changes vs the stored spec\n",
				"  ##forge targets               list available generator targets\n",
			},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleForgeSubcommand(c.out, c.paneID, c.args) },
		},
		{
			name:    "integration",
			aliases: []string{"int"},
			help: []string{
				"  ##integration list            list Forge API integrations (alias: ##int)\n",
				"  ##integration enable <name>   register a generated integration's tools\n",
				"  ##integration tools <name>    list an integration's tools\n",
				"  (forge artifacts also build from the shell: rysh forge add <name> <spec-file>)\n",
			},
			helpRewrite: []bool{false, false, false, true},
			statusAware: true,
			run:         func(w *WorkspaceActor, c *ryshCmd) { w.handleIntegrationSubcommand(c.out, c.paneID, c.args) },
		},
	}

	ryshCommandIndex = make(map[string]*ryshCommand, len(ryshCommands)*2)
	for i := range ryshCommands {
		c := &ryshCommands[i]
		for _, n := range append([]string{c.name}, c.aliases...) {
			if prev, dup := ryshCommandIndex[n]; dup {
				panic(fmt.Sprintf("rysh command %q declared by both %q and %q", n, prev.name, c.name))
			}
			ryshCommandIndex[n] = c
		}
	}
}

// lookupRyshCommand resolves a command word, following aliases.
func lookupRyshCommand(name string) (*ryshCommand, bool) {
	c, ok := ryshCommandIndex[name]
	return c, ok
}

// RyshCommandWords returns every dispatchable ## command word — canonical names
// and aliases alike — sorted.
//
// It exists so cmd/rysh can stop hand-maintaining its own list. The CLI's
// "rysh --<name> ..." forms were gated on a literal map that had drifted to 31
// of these 52 words, leaving ##secret, ##var, ##mode, ##policy, ##worktree and
// eleven others reachable only by typing them into a pane. A list derived from
// the table cannot drift.
func RyshCommandWords() []string {
	words := make([]string, 0, len(ryshCommandIndex))
	for w := range ryshCommandIndex {
		words = append(words, w)
	}
	sort.Strings(words)
	return words
}

// RyshCommandIsStatusAware reports whether a command word's handler has been
// audited to report failure (see ryshCommand.statusAware). Unknown words report
// false.
//
// The word carries its prefix, because the prefix selects the vocabulary. A
// leading "#" means a user command (design 032), which reports true when the
// script exists: its status is bash's exit code, more reliable than most of the
// audited handlers, and the CLI path waits for it. Anything else is looked up in
// the table.
//
// The user-command lookup runs against the CALLER's .rysh, which may not be the
// daemon's. The disagreement is harmless both ways: if only the caller can see
// the script the daemon answers "unknown user command" and the response is red
// regardless, and if only the daemon can this under-reports, which is the
// conservative half.
//
// session is the session the command is being sent to, because the lookup is
// scoped to it (see userCommandDirs). Passing the wrong one — or "" — costs at
// most the same under-report: the shared directory is still searched, so a
// project-wide command still reports true.
func RyshCommandIsStatusAware(session, word string) bool {
	if strings.HasPrefix(word, "#") && !strings.HasPrefix(word, "##") {
		_, ok := findUserCommandIn(ryshBaseDirs(), session, strings.TrimPrefix(word, "#"))
		return ok
	}
	c, ok := ryshCommandIndex[word]
	return ok && c.statusAware
}

// ryshHelp renders the ## command help from the table.
func (w *WorkspaceActor) ryshHelp(out *strings.Builder) {
	fmt.Fprintf(out, "\navailable ## commands:\n")
	for i := range ryshCommands {
		c := &ryshCommands[i]
		for j, line := range c.help {
			if j < len(c.helpRewrite) && c.helpRewrite[j] {
				fmt.Fprint(out, progname.Rewrite(line))
				continue
			}
			fmt.Fprint(out, line)
		}
		if c.name == "acp" {
			fmt.Fprint(out, w.acpProfileHelp())
		}
	}
	fmt.Fprintf(out, "\n")
}

// ryshUnknownCommand reports a "##" word that is not in the table. It offers
// the closest matches by prefix before falling back to the full help, so a typo
// does not bury the user in 180 lines.
//
// When a user command of that name exists, the message says so and names the
// one-hash form. `##` and `#` being different vocabularies is the design, but
// "##deploy does nothing while #deploy works" is exactly the kind of thing a
// user hits once and needs answered in place rather than in the docs.
func (w *WorkspaceActor) ryshUnknownCommand(out *strings.Builder, cmd string) {
	fmt.Fprintf(out, "\n[rysh] unknown command: %q\n", cmd)
	w.failRysh("unknown command: %q", cmd)
	if _, ok := w.findUserCommand(cmd); ok {
		fmt.Fprintf(out, "  #%s is a user command — one hash, not two\n", cmd)
		fmt.Fprintf(out, "  (##help lists every built-in command; ##commands lists yours)\n\n")
		return
	}
	if near := nearestRyshCommands(cmd); len(near) > 0 {
		fmt.Fprintf(out, "  did you mean: %s\n", strings.Join(near, ", "))
		fmt.Fprintf(out, "  (##help lists every command)\n\n")
		return
	}
	if validUserCommandName(cmd) {
		fmt.Fprintf(out, "  a script at %s would run as #%s (##commands new %s)\n",
			filepath.Join(userCommandsWriteDir(w.sessionName), cmd), cmd, cmd)
		fmt.Fprintf(out, "  (##help lists every built-in command)\n\n")
		return
	}
	w.ryshHelp(out)
}

// unknownUserCommand reports a "#" word with no script behind it.
//
// It is only reachable from a non-interactive caller: routeInput checks that
// the word resolves before it claims the line at all, so an interactive
// "#nope" is left to the shell as the comment it has always been. A CLI caller
// has no shell to fall through to, and a silent success there is the scripting
// bug the whole exit-status contract exists to prevent.
func (w *WorkspaceActor) unknownUserCommand(out *strings.Builder, cmd string) {
	o := ryshWriter(out)
	o.Header("unknown user command: %q", cmd)
	if _, builtin := lookupRyshCommand(cmd); builtin {
		// Not a collision — #pane and ##pane are different words — but almost
		// always the mistake behind a "#pane" with no file.
		o.Row("  ##%s is a built-in — two hashes, not one", cmd)
		o.Row("  (or put a script at %s to make #%s yours)",
			filepath.Join(userCommandsWriteDir(w.sessionName), cmd), cmd)
		return
	}
	o.Row("  a script at %s would run as #%s (##commands new %s)",
		filepath.Join(userCommandsWriteDir(w.sessionName), cmd), cmd, cmd)
	o.Row("  (##commands lists the ones you have)")
}

// nearestRyshCommands returns names and aliases that share a prefix with the
// typed word, in either direction, so both "##pan" and "##panex" suggest
// "##pane". Empty when nothing is close enough to be worth guessing.
func nearestRyshCommands(cmd string) []string {
	if cmd == "" {
		return nil
	}
	var near []string
	for name := range ryshCommandIndex {
		if strings.HasPrefix(name, cmd) || strings.HasPrefix(cmd, name) {
			near = append(near, "##"+name)
		}
	}
	sort.Strings(near)
	return near
}
