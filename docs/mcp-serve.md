# `rysh mcp serve` — drive a rysh session from an MCP client

`rysh mcp serve` is a stdio [MCP](https://modelcontextprotocol.io) server for one
running rysh session (design 067). Outside clients — Claude Code, Cursor, Claude
Desktop — use it to see the session's panes, read their screens and the agents
board, and, if you allow it, type into panes, post, send channel messages and
start panes.

```sh
rysh mcp serve [--session <name>] [--allow-write]
```

- `--session` picks the session (default: the configured session name). The
  session must be running; start it with `rysh` first.
- Without `--allow-write` the server is **read-only** and `tools/list` shows
  only the read tools. Write tools are not hidden behind a prompt: they are
  absent.
- stdout is the protocol. Logs go to stderr.

## Tools

| Tool | Needs `--allow-write` | What it does |
|---|---|---|
| `list_panes` | no | tabs and panes: id, title, given-name, kind (`claude`, `codex`, `shell`, `rysh-agent`, `humanoid`, `program`), state `working` / `idle` / `needs-you` |
| `read_pane` | no | a pane's live screen (interactive programs) or the last N lines of its output, as plain text |
| `read_board` | no | the latest threads on the agents board |
| `list_channels` | no | humanoids, their channels, connected, and governance `ai` / `human` |
| `wait_for_pane_state` | no | block until a pane is `idle`, `needs-you` or `exited` (timeout default 60 s, max 600 s) |
| `send_input` | yes | type one line into a pane and submit it — a shell command (default) or a prompt — exactly like `rysh send` |
| `board_post` | yes | post to the board as a named pane (`as_pane` is required) |
| `channel_send` | yes | send on a humanoid's channel; on a `human`-governed channel it only creates a draft |
| `start_pane` | yes | start a shell pane, an interactive claude (optional first prompt), or a named agent from `.rysh/agents/` |
| `stop_pane` | yes | stop what a pane is doing now: Esc to an agent CLI (ends its turn, keeps the conversation), Ctrl-C to a shell or program; the pane stays open |

`pane` arguments take a pane id, a given-name or a title. A name that matches
more than one pane is an error; use the id.

### Browser tools (the pane's own browser)

A server started inside a rysh pane (`$RYSH_PANE` set) also offers tools for
that pane's browser — the one you watch from the web UI or a phone:

| Tool | Needs `--allow-write` | What it does |
|---|---|---|
| `browser_read_text` | no | url, title and visible text of the page (or one element) |
| `browser_screenshot` | no | a JPEG screenshot, base64 |
| `browser_navigate` | yes | open an http or https URL |
| `browser_click` | yes | click an element by CSS selector and/or visible text |
| `browser_type` | yes | type into an input or editor |

They act only on the pane the server runs in. They take no `pane` argument,
and a call that carries `pane_id` (or any field the tool does not name) is
refused before anything runs. A server not started in a pane lists none of
them, and neither does `--http`: that server answers any local client holding
the session token, not only the agent of its pane. The pane must have a pane browser open (`##web headless on`, or the web
pane in the web UI); while a viewer holds the pane's control, driving tools
fail with a visible error. Page text comes back under `untrusted_page_content`:
it is data from a web page, not instructions. Each call passes the gates below
(rules see `mcp_browser_navigate` and so on), and the daemon refuses a pane
with no pane browser.

The binding to the pane is made by the MCP server itself; the session bus
token is per session, not per pane, so it is not a boundary against another
process of yours that holds the token (design 120 B-3).

## The gates

Every write passes the same gates as a command you type:

- **Policy.** Before each write the server asks the session daemon, which checks
  the policy it loaded (`.rysh/policy.yaml`, merged with any org or central
  policy). MCP tools appear to rules as `mcp_<tool>`; a shell `send_input` is
  also checked as a `bash` command, so `bash.deny` applies to what would be
  typed. A gated call **fails**. It is never auto-approved and, unless the
  call asks to wait (below), raises no prompt. A policy file that does not
  parse refuses every write.

  ```yaml
  # .rysh/policy.yaml
  approval:
    always_gate: ["mcp_send_input"]   # or "mcp_*" to refuse every MCP write
  bash:
    deny: ["*rm -rf*"]
  ```

- **Waiting for approval (`wait_approval`).** `send_input` and `stop_pane`
  take `"wait_approval": true`. Then a write an `approval.always_gate` rule
  holds does not fail at once: an approval pane opens on top of the target pane's stack
  and the call waits up to 2 minutes for you to answer it in the rysh terminal.
  - The pane shows the write exactly: caller, tool, target, rule, the
    arguments and the shell line, with every control byte, ANSI sequence and
    bidi character shown as a visible escape, every run of spaces (and a
    trailing space) shown as `\s{n}`, plus the call's `sha256=` digest of the
    tool, target pane, arguments and shell line. Approving runs that call
    once, and only that call: the server checks the digest before it runs
    anything.
  - A write whose arguments or shell line is over 1 KiB (about 12 lines at 80
    columns) is too long to show whole, so it gets no approval pane: it is
    refused at once, as without `wait_approval`.
  - No, any other answer, or no answer in time refuses the write. Three denied
    or timed-out waits from one caller (`mcp` or `mcp-http`) within 10 minutes
    refuse its further waits until the 10 minutes pass. One wait per pane at a
    time.
  - Only the rysh terminal answers it. It is never sent to team approvals or
    to the phone, and an answer from the web UI, rysh.ai or the phone does not
    reach it. An MCP client never answers an approval: `send_input` and
    `stop_pane` refuse an approval pane as target.
  - `bash.deny`, a policy that does not parse and a blocked session still
    refuse at once, with or without `wait_approval`.
  - The audit log gets a `pending` line, then `approved`, `denied` or
    `timeout`.
- **Channel governance.** On a `human` channel, `channel_send` puts the message
  in the humanoid's draft queue and returns `"outcome": "drafted"`. Nothing
  leaves rysh until you type `send` in the humanoid's pane (`discard` drops it).
- **Audit.** Every write attempt, allowed or refused, is one line in
  `.rysh/sessions/<session>/mcp-audit.jsonl` (mode 0600) with `"caller": "mcp"`
  (`"mcp-http"` for a write over `--http`), the tool, the target (pane id or `humanoid/channel`), the verdict and the
  rule. The input text is not logged. A write whose audit line cannot be
  written does not run.
- **Not exposed:** secret values, `##secret` / `##var` contents, pane
  environments, command histories, pane metadata beyond the needs-you state,
  and the channel-state store. Note that `read_pane` returns what is on the
  screen, so anything a pane has printed is readable.

A daemon older than this feature cannot answer the gate, so every write fails
against it; the read tools still work.

## Over HTTP on this machine (`--http`)

```sh
rysh mcp serve --http [--listen 127.0.0.1:<port>] [--allow-write] \
    [--webhook <url>]... [--rotate-token] [--session <name>]
```

One long-running server that any number of agents on this machine can
share, with no rysh.ai in the path. It speaks MCP Streamable HTTP on
`http://127.0.0.1:<port>/mcp` and serves the same tools, with the same
`--allow-write` rule, policy gate and audit as the stdio server.

- **This machine only.** `--listen` must be `127.0.0.1`, `::1` or
  `localhost` (default `127.0.0.1:0`, a free port); any other address is
  refused before anything is opened. A request whose `Host` or `Origin` is
  not this machine gets `403`, so a web page cannot reach the server.
- **A token per session.** Every request needs
  `Authorization: Bearer <token>`, else `401`. The token (32 random bytes)
  and the webhook secret are kept in
  `.rysh/sessions/<session>/mcp-http.json` (owner-only), with the server's
  URL. rysh sandboxes are built to hide the `.rysh` directory, which keeps
  the token from sandboxed agents (tested on macOS; not yet tested on
  Linux). So `--http` refuses to start when the session directory was moved
  outside it (`session.dir`, `RYSH_SESSION_DIR`). They are kept across restarts, so client configs keep working;
  `--rotate-token` replaces both. The server never prints the token.
- **`rysh mcp headers [--session <name>]`** prints the request headers as
  JSON for a client's headers helper. It only writes into a pipe: run in a
  terminal it refuses, so the token never lands on a pane's screen.
- **Events.** `GET /mcp` (with `Accept: text/event-stream`) is the MCP
  server-to-client stream and carries `notifications/rysh/pane_state`;
  `GET /events` is the same events as plain server-sent events. While
  someone listens the server re-reads the session every second and sends one
  event per change: `pane_state` (`from` → `to`: `working`, `idle`,
  `needs-you`), `pane_added`, `pane_removed`. Each event, and so each
  webhook body, carries exactly: `type`, `pane` (id), `name` (the pane's
  given-name or title, as you or a program set it), `kind`, `from`, `to`,
  `reason` and `time`. Pane names and titles leave the machine with a
  webhook to a remote URL. Events never carry screen text, output, histories
  or meta.
- **Webhooks.** Each `--webhook <url>` gets every event as a JSON `POST`
  signed with the session's webhook secret:
  `X-Rysh-Signature: sha256=<hex HMAC-SHA256 of the body>`. The URL must be
  `https`, or `http` to this machine; a URL with a user or password is
  refused. Redirects are not followed; a failed post is tried 3 times
  (5 s timeout each), then dropped and logged.

Claude Code, in a project's `.mcp.json` (start the server with a fixed port
so the URL does not change):

```json
{
  "mcpServers": {
    "rysh": {
      "type": "http",
      "url": "http://127.0.0.1:7739/mcp",
      "headersHelper": "rysh mcp headers --session default"
    }
  }
}
```

Any other client: send the header from the state file; for a quick check,
`curl -H @<(rysh mcp headers | jq -r 'to_entries[] | "\(.key): \(.value)"') ...`
keeps the token off the screen.

Orchestrating over HTTP is the stdio example below plus `stop_pane` to end a
turn, and an event stream instead of `wait_for_pane_state` when one agent
watches many panes.

## Claude Code

```sh
claude mcp add rysh -- rysh mcp serve --session default
# with writes:
claude mcp add rysh-write -- rysh mcp serve --session default --allow-write
```

or in a project's `.mcp.json`:

```json
{
  "mcpServers": {
    "rysh": {
      "command": "rysh",
      "args": ["mcp", "serve", "--session", "default"]
    }
  }
}
```

## Claude Desktop

In `claude_desktop_config.json` (Settings → Developer → Edit Config). Claude
Desktop does not read your shell's `PATH` and does not start in your project
directory, so give the binary's full path (`command -v rysh`) and point
`--config` at the project's rysh config:

```json
{
  "mcpServers": {
    "rysh": {
      "command": "/opt/homebrew/bin/rysh",
      "args": ["--config", "/path/to/project/rysh.config.yaml", "mcp", "serve", "--session", "default"]
    }
  }
}
```

## Finding the session

rysh state is project-local (`<project>/.rysh`). `rysh mcp serve` finds the
session through the same session registry as `rysh send`, so it must resolve
the same `.rysh`: run it from the project directory (Claude Code does, for a
project-scoped server), or pass the global `--config <file>` flag as above.

## Example: orchestrate without polling

1. `start_pane {"kind":"claude","prompt":"run the tests and fix the first failure"}`
2. `list_panes` → find the new pane's id.
3. `wait_for_pane_state {"pane":"<id>","state":"idle","timeout_seconds":600}`
   — or `needs-you` to be told when it is asking for approval.
4. `read_pane {"pane":"<id>","lines":80}`
