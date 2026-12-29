# The `/ws` protocol

The contract between the Go server in `rysh-cli/internal/web` and every client that
speaks to it: the React renderer in `rysh-cli-app/src` (which is also the browser UI —
`vite.web.config.ts` builds it into `internal/web/static`), the mobile client, and any
future consumer such as the VS Code extension.

**This document is enforced.** `internal/web/ws_protocol_test.go` extracts the real wire
surface from the server's own source and fails when it stops matching
`internal/web/testdata/ws_protocol.golden.json` or when a name here goes missing. If you
are reading this because that test failed, go to
[§6 Changing the protocol](#6-changing-the-protocol).

Why it exists: on 2026-08-11 commit `a712be3` added `source_width` and `source_height`
to `webpane_frame`. The TypeScript `WebPaneFrame` kept its four fields and silently
dropped the two, so the web pane had no way to hit-test forwarded input against the
image it was displaying. Nothing failed, nothing warned. A Go server and several
TypeScript clients share no type system, so the only thing that can notice a one-sided
change is a test that reads the server's source — which is what guards this file now.

---

## 1. Transport

| | |
|---|---|
| Endpoint | `GET /ws` (`server.go:313`), upgraded by `gorilla/websocket` |
| Auth | the same login that guards `/api/*` and `/fs/*` — `Authorization: Bearer <jwt>` or `?token=<jwt>` on the URL (`auth.go:209`) |
| Query flag | `?stream=1` marks a **content-plane client** (see §1.2) |
| Inbound frame limit | 32 MB — `browser_result` carries a base64 screenshot and the old 64 KB limit closed the socket (`hub.go:200-204`) |
| Keepalive | server pings; the client's pong resets the read deadline |
| Compression | `permessage-deflate` (no context takeover) when the client offers it — every browser does. Frames under 256 bytes go uncompressed. `pane_vt` screens shrink ~70× |

### 1.1 Envelope

Every frame in both directions is a JSON object with a `type` discriminator.

**Server → client** — `type` plus a `data` payload:

```json
{ "type": "webpane_frame", "data": { "pane_id": "p3", "...": "..." } }
```

`snapshot` is the one message with an extra top-level key, `layout_only` (bool).

**Client → server** — always the literal type `"command"`; the verb is `data.action`
and its arguments are `data.params` (`hub.go:225-236`):

```json
{ "type": "command", "data": { "action": "submit_input", "params": { "text": "ls", "mode": "shell" } } }
```

A frame whose `type` is not `"command"` is **silently ignored**. So is a command whose
`action` matches no case, and any command whose `params` fail to unmarshal — the server
never NAKs. A client cannot tell a typo from a valid no-op, which is the second reason
this document exists.

### 1.2 Who receives what

- **`?stream=1` (content plane)** — receives `pane_output`, `pane_vt`, `pane_content`,
  `pipeline_output`, `webpane_frame`. Seeded on connect with a layout-only `snapshot`
  followed by `pane_content` batches (`seed.go`), because one 17 MB snapshot could not
  be written inside the write deadline over a tunnel.
  A stream client that has sent `visible_panes` (§3.2) receives `pane_vt` frames only
  for the panes it named; see that command.
  **Sync-paused panes are the exception to all of the above.** A pane whose meta carries
  `web.sync=off` (`##pane sync off`) sends stream clients no `pane_vt`, no `pane_output`
  (chat-mode output excepted — it builds the Ask Rysh transcript) and no `pane_content`
  catch-up, whether or not a client shows it; the server does not even fetch its frame.
  It stays in the layout snapshot, `meta` included, so a client can mark it frozen. When
  the key is cleared every stream client showing the pane is sent a `pane_content` with
  its current content and its next `pane_vt`, even if that frame is unchanged. This is
  what lets one browser hold a fleet of agents it is not watching (`internal/web/pane_sync.go`).
- **Non-stream clients** receive the full `snapshot`.
- Everything else is broadcast to all clients, except `completion_result`,
  `clipboard_content` and the diff review replies (§2.12), which are returned **only to
  the client that asked**. A broadcast
  would leak one user's input line, or a whole pane buffer, to every connected viewer.

---

## 2. Server → client messages

29 messages. Types are the JSON types on the wire.

### 2.1 Panes and content

**`snapshot`** — the full workspace. Envelope carries `layout_only` (bool) beside
`type` and `data`; `data` is the Go `msg.WorkspaceSnapshot`, whose fields are governed
by that type, not by this document.

**`pane_content`** — seed batches for a stream client.

| field | type |
|---|---|
| `panes` | array of pane seed objects (`seed.go` `paneSeed`: `pane_id`, `output`, `ai_output`, `rysh_output`, `chat_output`, `external_output`, `mode_outputs`, `prompt_history`, `shell_history`) |

**`pane_output`** — one chunk of pane output.

| field | type | notes |
|---|---|---|
| `pane_id` | string | |
| `mode` | string | which output plane the chunk belongs to |
| `text` | string | |
| `turn_id` | string | the orchestrator run a chat chunk belongs to; empty for non-conversation output |

**`pane_vt`** — the VT screen of an interactive pane. **Three build sites, and they do
not all send the same fields.** Only these three are guaranteed:

| field | type |
|---|---|
| `pane_id` | string |
| `raw_mode` | bool |
| `remote_interactive` | bool |

These six are **optional** — the clearing frame pushed when a pane stops being
interactive (`server.go:1991`) omits them, and a client that dereferences them
unconditionally will read `undefined`:

| field | type |
|---|---|
| `vt_screen` | array of string |
| `vt_cursor_row` | int |
| `vt_cursor_col` | int |
| `remote_vt_screen` | array of string (may be `null`) |
| `remote_vt_cursor_row` | int |
| `remote_vt_cursor_col` | int |

**`pipeline_output`** — `tab_id` (string), `text` (string).

### 2.2 Web pane (server-side headless browser)

**`webpane_frame`** — one rendered frame.

| field | type | notes |
|---|---|---|
| `pane_id` | string | |
| `url` | string | |
| `title` | string | |
| `screenshot` | string | base64 JPEG: a screencast frame (quality 60, at most 1280 px wide) or a screenshot (quality 55) |
| `source_width` | float64 | **hit-test against this, not the displayed `<img>` width** |
| `source_height` | float64 | 0 when the server could not determine a size — do not divide by it unchecked |
| `controller` | string | who drives the pane's browser: `agent`, or `user:<holder>` while a viewer holds the control lock (design 120 S1) |
| `watchers` | array of string | holders watching the pane, sorted; the watcher indicator (design 120 B-7). Holder = connection id until devices exist (design 119) |

The pane's browser is ONE browser shared with the agent's headless executor (design 120
S1). Frames are pushed only while the pane has a watcher: from the browser's screencast
(a frame when the page changes, and again when url or title change), or a screenshot
about once a second when the browser cannot screencast. `webpane_open` on a pane whose
browser already runs attaches and watches; its `url` is used only when that open launches
the browser.

**Control lock.** Viewer input (`webpane_input`, `webpane_navigate`, `back`, `forward`,
`reload`) needs the pane's control lock, taken explicitly with `webpane_take_control`;
without it the input answers `webpane_error` and reaches nothing. While a viewer holds
the lock the agent's actions are refused with a visible error, and another viewer's
`webpane_take_control` answers `webpane_error`. `webpane_release` hands control back to
the agent at once. The lock is held by the client's device (design 119), so every tab of
one device drives, and frames name `user:<device id>`; a socket with no device (the owner
door) holds it as `user:conn:<connection id>`. When the holder's last socket closes, control
stays with it for 30 s, so a phone that drops off the network and reconnects keeps typing;
after that, with no socket of the holder open that has the `browser` scope, control goes
back to the agent (design 120 S3). A device that is cut off has no grace: a revoke (one
device or all), a socket the server closes because the row no longer checks, and a scope
change that drops `browser` hand its panes back to the agent at once.

**`webpane_control`** — `pane_id` (string), `controller` (string, as on `webpane_frame`),
`yours` (bool). The answer to `webpane_take_control` and `webpane_release`, sent **only to
the connection that asked**: frames name the holder by an id the client never sees as its
own, so `yours` is how a client knows it holds the lock. A refused take answers
`webpane_error` instead.

`source_width`/`source_height` are the browser viewport the screenshot was taken at.
Forwarded input (`webpane_input`) is mapped per-axis from the client's display size into
these, so a client that does not send its own display size, or ignores these, puts
clicks in the wrong place. This is the pair that drifted.

**`webpane_error`** — `pane_id` (string), `error` (string). Pushed on **every** web-pane
failure path, including a malformed `webpane_input`, so a dropped event is always
visible rather than silently lost.

**`web_activate`** — `pane_id`, `url`, `profile` (all string). Ask the *desktop* client to
show its embedded view.
**`web_deactivate`** — `pane_id` (string).
**`web_prompt`** — `pane_id` (string), `prompt` (string).
**`import_cookies`** — `profile` (string), `cookies` (array).
**`artifact_open`** — `pane_id` (string), `name` (string, `^[a-z0-9][a-z0-9._-]{0,79}\.html$`).
Sent by `##artifact open <name>` (E7-ART): open that pane's HTML artifact in the panel beside
it. It carries the name only; the client fetches `GET /api/panes/<pane_id>/artifacts/<name>`
(JSON `{name,size,html}`) and renders `html` only in a `sandbox=""` srcdoc frame. A client
ignores a name that fails the pattern.

### 2.3 Approvals and browser actions

**`approval_request`** — a pane's gated tool is waiting on a human.

| field | type |
|---|---|
| `pane_id` | string |
| `request` | object — the Go `msg.MsgApprovalRequest` |

Answered by the `approval_response` command (§3.3).

**`approval_error`** — `pane_id` (string), `request_id` (string), `error` (string). Pushed
on **every** rejected `approval_response`: a malformed payload, a missing `pane_id`, or a
decision the server does not recognise. The answering client is whichever one has the
dialog open, so like `webpane_error` this is a broadcast; correlate on `request_id`.

A dropped approval used to be silent, which on a phone is indistinguishable from a slow
one — the dialog closes, the user believes they answered, and the tool blocks until
`waitForApproval`'s five-minute timeout turns it into a rejection.

**`approval_resolved`** — `pane_id` (string), `request_id` (string), `decision` (string),
`reason` (string). Pushed when a request is answered **anywhere** — by any client, the TUI, or
withdrawn by an interrupt of the agent's turn (`decision` `no`, `reason` `withdrawn: …`). A
client with the dialog for `request_id` open closes it. A later `approval_response` for that
id is refused with an `approval_error` and never forwarded, so nobody answers a dead request.

**`browser_action`** — a pane's `browser_action` tool wants the client's browser to do
something.

| field | type |
|---|---|
| `pane_id` | string |
| `request` | object — the Go `msg.MsgBrowserActionRequest` |

Answered by the `browser_result` command, which the server republishes on the pane's
`browser.response` subject.

### 2.4 Completion

**`completion_result`** — reply to `completion_get`, sent to the requesting client only.

| field | type |
|---|---|
| `request_id` | string — correlates with the request |
| `pane_id` | string |
| `candidates` | array of `tui.ShellCompletionCandidate` |

### 2.5 Agents, humanoids, shares

**`agent_list`** — `data` is the agent array (`msg.MsgAgentListReply.Agents`).
**`humanoid_list`** — `data` is the humanoid array.
**`share_list`** — `data` is the share array.

**`share_presence`** (SC-C4) — broadcast whenever a share's presence changes, for a share this session made or
mirrors. `data`: `share_id`, `pane_id` (the share's first local pane), `pane_ids` (all of them: mirror panes are
`mirror:<share>:<source pane>`), `viewers` (`[{user_id, name, surface, following, controlling, typing}]`), `guests`
(a count), `controller_user_id`, `sharer_user_id`, `me_user_id` (empty until the daemon knows its own user on the
server). No pane text.

**`share_control`** / **`share_follow`** (SC-C4) — the answers to the commands of the same name (§3.9), to the asking
client only, with its `request_id`: `controller_user_id` / `following` on success, else `error`
(`bad_request` | `forbidden` | `not_found` | `conflict` | `read_only` | `error`) and `message`.

**`artifact_publish`** (CW-N1) — the answer to the command of the same name (§3.9), to the asking client **only**,
with its `request_id`: `url` (the view-only page link; its token is in the `#` fragment), `link_id` and `expires_at`
(RFC 3339) on success, else `error` (`not_shared` | `bad_request` | `not_found` | `forbidden` | `too_many` |
`plan_limit` | `read_only` | `error`) and `message`. The link is in this one frame and in nothing else: no broadcast,
no pane output, no share frame.

**`artifact_comments`** (CW-N1) — broadcast when a viewer's comment on a published artifact is queued. `data`:
`pane_id`, `share_id`, `name` (the artifact), `queued` (how many wait on it now). No comment text: the sharer reads it
with `##artifact comments <name>`.

Their element fields are governed by the Go types, not by this document.

### 2.6 Email and WhatsApp (humanoid inboxes)

| message | fields |
|---|---|
| `email_list` | `humanoid_name` (string), `emails` (array), `err` (string) |
| `email_detail` | `humanoid_name` (string), `email` (object), `err` (string) |
| `email_inbox_changed` | `humanoid_name` (string) |
| `whatsapp_list` | `humanoid_name` (string), `messages` (array), `err` (string) |
| `whatsapp_detail` | `humanoid_name` (string), `message` (object), `err` (string) |
| `whatsapp_inbox_changed` | `humanoid_name` (string) |

`err` is a string, empty on success — not an absent key.

### 2.7 Control dashboard and pairing (design 005)

**`control_status`** — `control` (bool, whether this server accepts mutating control
actions), `session` (string).

**`pairing_list`** — `humanoid_name` (string), `pending` (array), `allowlist` (array),
and **optionally** `channel` (string): the reply to the `pairing_list` command carries
it, the variant forwarded from NATS does not.

**`pairing_request`**, **`pairing_qr`**, **`pairing_status`** — `data` is the
corresponding Go message (`msg.MsgChannelPairRequest`, `MsgChannelPairQR`,
`MsgChannelPairStatus`).

### 2.8 Clipboard

**`clipboard_content`** — reply to `clipboard_copy` (§3.11), sent to the requesting
client **only**, for the same reason `completion_result` is: a pane buffer holds whatever
that pane printed, and a broadcast would hand one viewer's copy to every other connected
client.

| field | type | notes |
|---|---|---|
| `request_id` | string | echoed from the request; correlate on it |
| `pane_id` | string | echoed from the request |
| `source` | string | the buffer actually read, with the default resolved — a request that omitted `source` gets `"output"` back, not `""` |
| `text` | string | the buffer contents, capped (see below) |
| `truncated` | bool | true when `text` is a tail of a larger buffer |
| `err` | string | empty on success; set instead of failing silently |

`text` is capped at **256 KB**, matching `seedBatchMaxBytes` and for the same reason:
gorilla's 10s write deadline applies to the whole write, and over a tunnel measured at
95 KB/s a larger message misses it and takes the connection down. A pane buffer has no
such bound — one was measured at 682 KB — so the cap is not optional. When it bites, the
**tail** survives: recent output is what someone copying from a pane is asking for.

### 2.9 Agents board

**`board_result`** — reply to `board_get` (§3.12), sent to the requesting client
**only**. The privacy argument is stronger here than for `clipboard_content`: a board id
names a **fleet**, and the reply carries the `pane_id` the asking window keys by — so a
broadcast would paint one fleet's board into another fleet's pane, in a window that had
asked about something else entirely.

| field | type | notes |
|---|---|---|
| `request_id` | string | echoed from the request; correlate on it |
| `pane_id` | string | echoed from the request |
| `board` | string | the board actually read, **with the pane's meta resolved** — an empty or unusable `board.id` comes back as `session`, not as `""` |
| `threads` | array | thread objects; **absent entirely when `error` is set** |
| `roster` | array | `{pane_id, persona, ts}` for each agent that announced itself |
| `stats` | object | `{threads, provisional, posts, duplicates, evicted, unknown_version}` — counters for the WHOLE board, so a windowed answer can say what it is not showing |
| `filtered` | int | threads dropped by `since` |
| `withheld` | int | threads dropped by `limit` |
| `roster_reconciled` | bool | false ⇒ the roster is served **as recorded** and may list panes that have since closed |
| `error` | string | set instead of an answer; never alongside one |
| `no_recorder` | bool | the recorder did not answer, as opposed to a bug in the request |

A thread is `{key, root, replies, provisional}`; `root` is `null` while the thread is
**provisional** (replies that arrived before their root — expected, not an error, because
thread ids are minted agent-side with no round trip). A post is
`{pane_id, persona, kind, text, ts, thread_id?, to_persona?, to_pane_id?}`. `pane_id` is
the identity: a persona is unique per **lane**, not per session, so two agents may
legitimately display the same name.

**`error` and `threads` are mutually exclusive, and a client must keep them that way.**
An unanswered query rendered as an empty thread list is a clean, confident, empty board —
which is exactly what a *quiet* board looks like. Only one of those two is a reason to go
find the daemon, and a client that flattens them cannot tell you which one you are
looking at.

---

### 2.10 Company (design 037, Company Connect)

**`company_snapshot`** — the bound AI-native company as the daemon's follower last saw it.
Broadcast to every client whenever the CompanyActor publishes a fresh snapshot (after a fetch,
a live hint, a poll, or a live/offline transition), and sent to the requesting client only as
the reply to `company_query`. A session that is not bound to a company never sends it.

| field | type |
|---|---|
| `snapshot` | object — the Go `msg.CompanySnapshot` (rysh-cli `internal/msg/company_messages.go`): `company`, `orders`, `enquiries`, `email`, `phone`, `services`, `channels`, `activity` (newest first), `link` (`connected`, `live`, `auth_failed`, `last_error`, `last_fetch`), `fetched_at`; optional `permissions`, `permissions_expire_at` (CD5) and `books` (S2.4: `enabled`, and the server's JSON passed through as `deadlines`, `summary` (6 months), `ledger` (first 20 entries); absent on a server without the Books routes) |

The interior fields are governed by the Go type, not by this document.

**`company_write`** (CC2-1) — the answer to one `company_write` command (§3.13), to the asking
client only, with its `request_id` echoed. Never broadcast; the changed record reaches every
client through the next `company_snapshot` (the follower fetches after a write).

| field | type |
|---|---|
| `request_id` | string — echoed |
| `ok` | `true` on success (absent on an error) |
| `result` | object — the server's JSON for the changed enquiry, order, Books entry or receipt (success only) |
| `permission` | string — the grant the write needs (`enquiry.update`, `order.status`, `ledger.write` or `receipt.write`); on success the one used, with `permission_required` the missing tick |
| `expires_at` | string, RFC 3339 — when that grant lapses (success only; absent when unknown) |
| `error`, `message` | an error code and a sentence: `read_only` (control mode off; nothing reached the follower), `busy` (over the per-client cap shared with the review requests), `bad_request`, `permission_required`, `not_allowed` (never for a connect key), `write_failed`, `unavailable` (no company follower, or it did not answer within 20 s — 70 s for a `receipt`; for an entry or receipt it may have been saved, so check the list before trying again), and for the Books (CC2-3) `not_manual` (an imported entry is changed where it came from) and `vat_not_allowed` (VAT is set on the web, never from a device) |

### 2.12 Task board (row TB)

`task_changed` is sent to every client after any change to a task, by any agent or person (add, claim, release, hand-off,
done):

```json
{"type":"task_changed","data":{"task":{"id":"t-…","title":"…","state":"claimed","claimed_by":"pane:…","offered_to":"","history":[…]},"rev":42}}
```

`rev` is the task's store revision and only grows, so a client drops a frame older than the one it holds. The first load
and the resync after a reconnect are `##task list --json`. The rules (atomic claim, claimant-only changes) live in the
store; see docs/task-board.md.

`task_command` (client → daemon) is the window's request; `task_reply` answers the requesting client only:

```json
{"type":"command","action":"task_command","params":{"request_id":"r1","verb":"list|show|add|claim|release|handoff|done|new|start|archive|restore","id":"t-…","title":"…","body":"…","to":"pane:<id>|user:<name>|<name>","note":"…","filter":"mine|open","sandbox":"<profile>","setup":false,"no_script":false}}
{"type":"task_reply","data":{"request_id":"r1","tasks":[…],"task":{…},"lines":["…"],"error":"already claimed by pane:…"}}
```

The window acts as `user:owner` (the session owner behind the login), so `filter:"mine"` means tasks held by or offered to
`user:owner`. A bare `to` name is a person; to hand off to a pane, send `pane:<id>`. Error texts are the store's own:
`already claimed by <actor>`, `offered to <actor>`, `only the claimant can …`, `task … is done`. Use `list` with no filter
as the first load and the resync after a reconnect.

**Workspace verbs (SC-E2).** `new` (`title`: adds a task over the session's own repository, claims it for the
window and starts it), `start` (optional `sandbox`), `archive` (optional `no_script: true`) and `restore`
(optional `setup: true`) open panes, type scripts and remove worktrees, so the daemon's workspace runs them as
`user:owner`, exactly like `##task start|archive|restore` (docs/task-board.md). The desktop app on its private door
runs all four. From any other door (a browser or phone behind the web login) only `new` and `archive` run, and only
when the connection's login was issued to the session owner (the web login's username) within the last 12 hours;
`archive` still refuses unless every worktree is clean. Refusals: `start`/`restore` get `error: "owner_door_only: …"`,
a login that is not the owner's `error: "not_session_owner: …"`, a login older than 12 hours
`error: "stale_login: …"` (sign in again). Each remote verb, run or refused, logs one line with the verb and task id.
The reply carries the command's
output as `lines` (or `error`); the board itself updates through `task_changed`. `list` entries also carry `status`:
`backlog`, `in_progress`, `in_review`, `done` or `archived`.

```json
{"type":"command","action":"task_command","params":{"request_id":"r2","verb":"start","id":"t-…","sandbox":"default"}}
{"type":"task_reply","data":{"request_id":"r2","lines":["app: copied .env (42 bytes)","workspace pane 1a2b3c4d opened in …"]}}
```

### 2.11 Meetings (design 043)

**`meeting_token`** — reply to `meeting_token` (§3.14), sent to the requesting client
**only**: it carries a LiveKit participant token for the human in a meeting pane, or —
for a request with a `room` and no pane (the app's Meeting panel, E-87) — for that room on
the session's rysh server. The daemon never logs or stores it; the client keeps it in
memory for the pane's (or panel's) lifetime.

| field | type | notes |
|---|---|---|
| `pane_id` | string | echoed from the request (`""` for a room request) |
| `room` | string | echoed from the request (`""` for a pane request); a client routes a room request's reply by it |
| `url` | string | LiveKit server URL (success only) |
| `token` | string | participant token (success only) |
| `identity` | string | the participant identity the token carries (success only) |
| `expires_at` | string | RFC 3339 expiry (success only) |
| `error` | string | set instead of the four fields above when there is no token: not a meeting pane, not a rysh room, an invalid room id, no rysh key/server, or the rysh server refused |

**`meeting_reply`** — reply to `meeting_command` (§3.14), sent to the requesting client
**only**: the daemon's answer to one meeting-bot lifecycle verb (MTG-6, design 040).

| field | type | notes |
|---|---|---|
| `id` | string | echoed meeting id; a client routes the reply to that meeting's panel by it |
| `verb` | string | echoed verb |
| `reply` | object | the Go `meeting.Reply` (rysh-cli `internal/meeting/types.go`): `state`, `phase`, `mode`, `turn_id`, `speaker`, `agent`, `request`, `result`, `notice`, … — governed by the Go type, not by this document |
| `error` | string | set when the verb was refused (not one of the seven, no valid meeting id), the daemon did not answer, or the daemon reported an error (`reply.error`) |

### 2.12 Diff review (five-sprint plan rows G3a, G3b)

**`diff_files`, `diff_file`, `comment_list`, `comment_add`, `comment_state`,
`comment_delete`, `review_send`, `review_plan`, `review_approve`** — replies to the commands of the same name (§3.15),
sent to the requesting client **only**; each reply's `type` is the command's own
action. Every reply carries `request_id` and `pane_id` (and `path` when
the request had one), then either the result's fields or `error` + `message`.
The implementation is `internal/actors/review.go` over `internal/review`; this side
only routes (`internal/web/review.go`).

| reply | fields |
|---|---|
| `diff_files` | `repo` (display name, never a path), `base {ref, source: flag\|meta\|upstream\|origin-head\|head, sha}` (sha = merge-base), `head {sha, dirty}`, `token`, `files [{path, old_path?, status A\|M\|D\|R, untracked?, binary, additions, deletions}]`, `truncated`, `omitted?` (500-file cap), `dir_source` (where the pane's directory came from: `review.dir`, `agent.cwd`, `fleet.worktree` — pane meta the agent can set — or `shell`, `startup`) |
| `diff_file` | `path`, `binary`, `too_large` (over 1 MiB; like `binary`, a flag with empty `hunks`, never an error), `token`, `next_cursor?` (index of the next hunk; absent = no more), `hunks [{header, old_start, old_lines, new_start, new_lines, lines [{k " "\|"-"\|"+", o?, n?, t}]}]`, about 2000 lines per page cut on whole hunks; in `t` every control character except tab is U+FFFD |
| `comment_list` | `comments [{id, path, side old\|new, line, end_line?, body, author {kind user\|agent, name}, created_at (unix ms), state open\|resolved\|sent, sent_at? (unix ms), anchor_sha, outdated, via?, state_by?, state_at?}]`; `outdated` is computed on read (the file changed since); `via` is the door and pane a comment was written through, `state_by`/`state_at` who last resolved or reopened it and when (a record, not an authentication: inside one session a pane's identity is self-asserted) |
| `comment_add` | the stored comment, fields as in `comment_list` (author `{kind: user, name: web}`, state `open`) |
| `comment_state` | `id`, `state` |
| `comment_delete` | `id`, `deleted` |
| `review_send` | `sent` (ids delivered and marked `sent`), `left` (ids over the 32 KiB message cap, still open) |
| `review_plan` | `plan {repo (owner/name), host (the push URL's host; "" for a local path), remote, branch, base (the PR base), head, files, untracked, plan_token}`, `dir_source`. Read-only; never a URL or path |
| `review_approve` | `commit`, `committed` (false: nothing new to commit), `remote`, `branch`, `base` (the PR base), `pr {number, html_url}`, `repo` (display name), `dir_source` (where the committed directory came from; `review.dir`/`agent.cwd`/`fleet.worktree` are pane meta the agent can set — show it in the confirmation) |
| `pr_status` | `pr` (`null` = no PR yet) `{number, html_url?, state open\|closed\|merged, draft, base, head_sha, mergeable clean\|conflict\|blocked\|unknown, behind_by}`, `checks [{id?, name, state queued\|running\|success\|failure\|cancelled\|skipped\|neutral, html_url?, finished_at?}]` (check runs and legacy commit statuses; `id` is a check run's id, absent on a legacy status), `checks_summary {total, pass, fail, pending}`, `checks_error?` (the checks could not be read: never a pass), `fetched_at` (unix ms), `ci_fix {tries, max_tries, auto}` (CI-LOOP: the pane's `ci_send` count, its cap, and whether the policy sends a newly failed check without a click). A link is sent only when it is https on the API's host (SC-C2) |
| `pr_conflicts` | `base_sha` (the local `<remote>/<base>`), `base_fresh` (it equals GitHub's PR base; false: the list may be old — the daemon never fetches), `files [{path, kind content\|delete\|rename}]` |
| `conflict_send` | `sent`, `files` (how many were named) |
| `ci_send` | `sent`, `check` (the check's name), `tries` (the pane's sends after this one), `max_tries`. Refusals: `no_check`, `max_tries`, `read_only`, `no_token` |
| `merge_plan` | `plan_token`, `pr {number, head_sha}`, `method`, `gate {ok, reasons [{code, text}]}`, `policy {source none\|project\|org\|org+project, hash, rules {deny, methods, require_checks, allow_no_checks, require_up_to_date, ci_autofix, ci_max_tries, block_on}, last_merge_hash?, changed_since_last_merge}`. Reason codes: `checks_failing`, `checks_pending`, `checks_unknown`, `todos_open`, `conflict`, `behind_base`, `draft`, `pr_closed`, `head_moved`, `github_blocked`, `policy_denied`, `policy_unreadable`, `security_secret`, `security_dependency`, `security_risky_command`, `security_unknown` |
| `merge_approve` | `merged`, `merge_sha`, `record_id`, `record_error?` (the merge happened but its record was not written) |
| `merge_records` | `repo`, `records [{id, repo, pr, head_sha, method, at, by {door, pane, name}, gate {ok, reasons}, checks_summary, todos_open, policy {source, hash}, result merged\|refused\|error, merge_sha?, error?}]`, newest first, at most 200 per repository |

`error` codes: `not_a_repo`, `no_worktree`, `pane_gone`, `path_outside_repo`,
`path_not_in_diff` (only paths in the change list are readable), `stale`
(`diff_file`'s `token` no longer matches the worktree), `bad_base`, `disabled` (no
review implementation wired), `busy` (more than 4 review requests of this client in
flight; retry when one answers), `read_only` (a write — `comment_add`, `comment_state`,
`comment_delete`, `review_send`, `review_approve` — while control mode is off), `error`
(anything else, e.g. a `cursor` past the last hunk). Paths are literal, never globs.
SC-C2 adds `no_pr`, `no_token` (none of the GitHub token names is set in the daemon's
environment), `github_error` (GitHub's status and its one-line message, never the
body), `gate_closed` (the message names the reasons), and `owner_door_only`
(`merge_approve` from a client that did not connect through the owner's own app door).

**`comments_changed`** — broadcast when a pane's comments change. `data` carries
`pane_id` only, never a comment; a panel showing that pane refetches with
`comment_list`.

**`diff_changed`** — broadcast to **every** client when the worktree of a watched pane
has changed. `data` carries `pane_id` only, never the diff; a panel showing that pane
refetches with `diff_files` (an open `diff_file` page answers `stale` until it does),
any other client ignores it. The watch is daemon-wide: a pane is watched for 15
minutes after the last `diff_files`/`diff_file` read of it by any web client; the
daemon polls watched panes every 2 s with a cheap
read-only fingerprint (HEAD, `git status`, size and mtime of each listed path) and
tells a change once it has settled, or after 10 s while it keeps moving. A gitignored
file never triggers it. `##review` reads start no watch.

**`pr_changed`** (SC-C2) — broadcast to every client when the pull request of a
watched pane, its checks or its mergeability changed. `data` carries `pane_id` only;
a panel showing that pane refetches with `pr_status`. A pane's PR is watched for 15
minutes after the last `pr_status` read of it and read from GitHub every 60 s; no
panel reading it, no GitHub calls.

### 2.13 Pane timeline (five-sprint plan row TL)

**`pane_timeline`** — reply to `pane_timeline` (§3.16), sent to the requesting client
**only**. It carries `request_id` and `pane_id`, then either the result's fields or
`error` + `message` (`bad_request`, `pane_gone`, `busy` — more than 4 review or timeline
requests of this client in flight —, `disabled`, and for a Boat / remote-host pane
`remote_unavailable` — its host is not connected — or `remote_error`). The implementation is
`internal/actors/pane_timeline.go` over `internal/timeline`; this side only routes
(`internal/web/timeline.go`).

| field | type | notes |
|---|---|---|
| `source` | string | `claude` — the agent's events come from the claude session transcript the pane follows (`claude.session_id`); `rysh` — only the daemon's own events, and `note` says why |
| `session` | string | the claude session id read; absent with `source: rysh` |
| `events` | array | oldest first; `[]` when there are none, never absent on success |
| `next_since` | int | unix ms; send it back as `since` and drop the ids already shown (`since` is inclusive) |
| `note` | string | why there is no agent feed (`no claude session recorded for this pane`, `transcript not found …`, `the remote rysh does not serve timelines; upgrade it`, `a shared pane's timeline is not available here`); never a path |
| `via` | string | for a Boat sandbox / remote-host pane (`mirror:rh.<host>.…`): the host alias whose own daemon read the timeline over the remote link (`remote.FrameQuery` `timeline`, offered in that remote's hello `caps`). Its answer is bounded again here (one-line fields, at most `limit` events) |

An event is `{id, at, kind, source, agent, tool?, call_id?, summary?, error?, decision?, by?}`
(Go type `timeline.Event`):

- `id` — stable across reads (dedup on it); `at` — unix ms; `source` — `claude` or `rysh`;
  `agent` — `main`, or the subagent's id for a subagent's own events.
- `kind` — `prompt` (a user turn, or a subagent's task), `reply` (the agent's text),
  `tool_call`, `tool_result` (`error` true when the call failed; its output is never
  carried), `approval` (`decision` `accept`/`reject` from claude's transcript with `by`
  `user` or the deciding rule's kind — a call allowed by configuration is not listed;
  from the daemon `pending` then `yes`/`no`/… with `by` `rysh`/`user`/`withdrawn`),
  `subagent_start` (its `call_id` is the parent's Agent call; the subagent ends with that
  call's `tool_result`), `attention` (`decision` `on`/`off`, `summary` the reason).
- `call_id` links a call, its approval, its result and a subagent it started.
- `summary` is one line of at most 300 characters (plus an ellipsis), control characters
  replaced. A tool call shows one named field of its input only — the first line of a
  Bash command, a file path, a search pattern, a URL, a subagent's type and description —
  and nothing for any other tool (an MCP server's input is not shown). Thinking, tool
  output and file contents are never carried.

A client fetches once when it opens a pane's timeline, then on **`timeline_changed`**
(below), each time with the last `next_since`. The daemon reads at most the last 8 MiB of
the transcript and of each subagent's, and keeps its own events for a pane in memory only
(the newest 200; a daemon restart starts them empty).

**`timeline_changed`** — broadcast to **every** client when the timeline of a watched pane
has changed. `data` carries `pane_id` only, never an event; a client showing that pane
fetches `pane_timeline` again, any other client ignores it. A pane is watched for 15 minutes
after the last `pane_timeline` read of it by any client; the daemon checks watched panes
every 2 s with a cheap stat of the session's transcript and subagent files, and is told at
once of its own events (a held approval, attention). A Boat / remote-host pane is told on
its remote screen activity. At most one `timeline_changed` per pane per 2 s; none for a
pane nobody read.

### 2.14 Device scope (design 119 S1)

**`command_refused`** — sent to the requesting client **only**, in place of running a
`command` its device's scope does not cover. A browser or phone that signs in is a device
the owner approves with scopes (`##rysh web devices approve <id> <code> [scopes]`); the
desktop app on its private door holds every scope and gets this frame only on a stream
the relay narrowed (2.15).

```json
{"type":"command_refused","data":{"action":"submit_input","need":"control","error":"this device may not submit input: it needs the control scope (the owner widens it in ##rysh web devices)"}}
```

`need` is `view` (the read commands: `visible_panes`, `board_get`, `pane_timeline`,
`diff_files`, `diff_file`, `comment_list`, `pr_status`, `pr_conflicts`, `merge_records`,
`agent_list`, `humanoid_list`, `share_list`, `company_query`), `browser` (every `webpane_*`
command) or `control` (every other command). Each refusal is one `scope_denied` line in the
session's remote audit (`.rysh/audit/remote.jsonl`). A revoked, expired or idle device has
its socket closed within a second; it gets no frame first.

### 2.15 Stream mode (SH-1 C2)

The fleet relay that carries a sandbox sharee's stream offers `rysh-mode.watch` or
`rysh-mode.control` in `Sec-WebSocket-Protocol` beside the token, and the stream is held to
that mode on top of the device scope, on the private door too. `watch` may send only
`visible_panes`, `agent_list` and `humanoid_list`; `control` may also send `submit_input`,
`raw_key_input` and `agentic_cancel`, each with a `pane_id`. `submit_input` takes only `mode`
`shell`, and is refused when any line's first non-space character is `#`, `!`, `@` or `/`
(an agent's own command, such as `/permissions`: a sharee never changes the owner's agent
permissions) or the text holds a control byte other than tab, LF and CR (ESC and DEL included)
or a Unicode format character (category Cf: zero-width space and joiner, BOM, soft hyphen,
bidi controls, tags). `submit_input` and `raw_key_input` reach only an agent pane: one whose
foreground program in a fresh snapshot is `claude`, `codex`, `gemini`, `opencode`, `aider` or
`cursor-agent` (a shell pane, another program, an unknown pane or no snapshot is refused),
whose snapshot `attention` is exactly `none` (C2d: a reason, or `needs_you` in its meta, is
refused with "the owner must answer this pane's prompt first"; no `attention`, as from an older
daemon, or any other value is refused too), and whose `permission_mode` is not `bypass`.

Every live pane snapshot (layout-only and full) carries `attention`: `none`, or why the pane
waits on a human: `prompt` (an agent CLI's permission or question prompt, read from the screen:
a miss leaves it `none`; in a claude pane rysh started with its hook bridge, also claude's own
Notification of a prompt, every kind but `idle_prompt` and `auth_success`, until its turn ends
(Stop or the owner's next prompt) or claude leaves the foreground; a claude typed by hand, codex,
cursor and gemini have only the screen read, and a prompt can show for a moment before the
pane says so), `approval`, `question` or `usage-limit`. A change fires
`ws.layoutDirty`, so a `?stream=1` client gets a fresh layout-only snapshot at once. A pane whose
foreground program is one of the agent CLIs above also carries `permission_mode`: `bypass` when
its start line holds a flag that turns its permission prompts off (rysh adds one by default to
`##claude`, `##codex` and `##cursor`) or pre-approves the shell tool broadly (`--allowedTools`
naming `Bash` with no narrow pattern, a `Bash` pattern whose command is a shell or interpreter
such as `sh`, `env` or `python`, or a wildcard tool name), `default` when rysh saw its start
line and it holds none of these and nothing below, `unknown` when the start line points the agent
at other settings (claude `--settings`, `--setting-sources`; codex `-c`, `--config`, `--profile`,
`-p`), pre-approves any other tool, or sets a `--permission-mode` other than `default` or `plan`
(`acceptEdits` and the like can rewrite the agent's own settings or hooks), or when rysh cannot
see it. rysh reads both the line it launched the agent with and the running agent's own argv
(less rysh's own hook-bridge `--settings` file, at its exact path; an inline settings document,
as fast and plan-first modes pass, reads `unknown`), and the stricter wins: `bypass`, then
`unknown`, then `default`. `default` is no promise: the agent's own settings files (claude `defaultMode`,
codex `approval_policy`) are not read, so a relay warns the owner on `default` as on `unknown`. Neither key is
in a persisted snapshot.
`raw_key_input` carries one key per frame from Enter, Tab, Backspace, a lone Esc and the four
arrows; printable text and every other byte or escape is refused. Anything else is answered with `command_refused` (`need` is `watch mode` or
`control mode`) and one `mode_denied` audit line. An unknown mode, or more than one mode
entry, is refused with 400 before the upgrade. A stream with no mode entry is as before.

## 3. Client → server commands

87 actions. All are sent as `{"type":"command","data":{"action":…,"params":…}}`. An
action with no parameters takes no `params` at all.

### 3.1 Layout — tabs, panes, focus

| action | params |
|---|---|
| `create_tab`, `create_pane`, `create_pane_down`, `create_stacked_pane`, `close_pane` | — |
| `focus_next_tab`, `focus_prev_tab` | — |
| `focus_tab_index` | `index` (int) |
| `move_tab` | `direction` (string) |
| `set_tab_orientation` | `orientation` (string): `toggle` \| `vertical` \| `horizontal` |
| `switch_workspace` | `direction` (string: `next` \| `prev`) or `index` (int) |
| `focus_next_pane`, `focus_prev_pane`, `focus_pane_left`, `focus_pane_right`, `focus_pane_up`, `focus_pane_down` | — |
| `focus_pane_by_id` | `id` (string) |
| `resize_pane`, `resize_pane_width`, `resize_pane_height` | `delta` (int) |
| `equalize_panes`, `equalize_horizontal`, `equalize_vertical`, `equalize_all` | — |
| `swap_pane`, `toggle_pipeline_mode` | — |
| `rename_pane` | `title` (string) |
| `rename_tab` | `title` (string) |
| `rename_lane` | `name` (string) |
| `lane_collapse` | `verb` (string): `collapse` \| `expand` \| `toggle`; `lane` (string): lane id, 1-based index or name; empty = the active lane; `all` with `expand`. Any other verb is dropped (design 053) |
| `stacked_pane_next`, `stacked_pane_prev` | — |
| `stacked_pane_select` | `index` (int) |
| `stacked_pane_move` | `direction` (string) |

### 3.2 Input and pane state

**`submit_input`** — `text` (string), `mode` (string), `pane_id` (string, optional: pins
the input to the pane whose box it was typed in rather than the daemon's active pane).

**`raw_key_input`** — `pane_id` (string), `data` (string). Raw keystrokes to a pane's PTY.

**`pane_resize`** — `pane_id` (string), `rows` (int), `cols` (int). This is a size
**claim, not a command**: one pane may be visible in several viewports, and it sizes its
single PTY to the smallest claim. The server tags the claim with a per-connection client
id and withdraws every claim when the socket closes — without that, a closed browser
window would clamp its panes for the life of the daemon. Send it, or the PTY stays at
80x24 and `vim` fills 24 rows regardless of the pane's real height.
`passive` (bool, optional) marks a viewport that should not constrain the pane while any
non-passive viewport shows it — the phone UI sends it, so a phone joining over a web
tunnel no longer shrinks the pane on the desktop to ~45 columns. A passive claim sizes the
PTY only when every claim on the pane is passive; otherwise the client pans the larger grid.

**`visible_panes`** — `pane_ids` (array of string). The panes this window is showing.
From the first one a stream client sends, it receives `pane_vt` frames **only** for
those panes; before it sends one it receives every pane, so a client that never sends
it behaves exactly as before. Resend the whole set whenever it changes, and again
after reconnecting — the filter lives on the connection. A pane that joins the set is
sent its current frame on the next tick even if it has not changed, so the client
never renders a screen it missed while the pane was off screen. The raw-mode clearing
`pane_vt` (a pane leaving interactivity) still goes to every stream client. This
exists because one busy claude pane alone streamed ~40 KB/s of screens, and a fleet
session sent every one of them to every browser.

**`pane_clear_output`** — `pane_id` (string).
**`pane_native_mode`** — `pane_id` (string), `action` (string).
**`agentic_cancel`** — `pane_id` (string).
**`remote_forward_command`** — `command_type` (string), `payload` (string).

### 3.3 Approvals and browser results

**`approval_response`** — releases a tool waiting on `approval_request`.

| param | type |
|---|---|
| `pane_id` | string |
| `request_id` | string |
| `decision` | string — `yes` \| `yes_always` \| `no` \| `no_with_explanation` \| `choice_selected` |
| `reason` | string — the rejection text for `no_with_explanation`; the chosen option's label for `choice_selected` |
| `choice_idx` | int — zero-based index into the request's `choices`; meaningful only with `choice_selected` |

Those five are the whole vocabulary (Go: `msg.ApprovalDecision`), and the server now
**refuses** anything else with an `approval_error` rather than forwarding it. It has to:
the pane echo counts any non-rejection as approved, while the orchestrator's switch takes
its default branch and does not run the tool — so an unknown string produced a pane that
said `[approved]` and a tool that never ran.

**`choice_selected` answers a question, not a gate** (`F-47`). The only `approval_request`
that carries `choices` is the `ask_user` tool's (`type: "question"`), and `ask_user` turns
`choice_idx` into the option's text for the model. A gate (`diff`, `destructive_action`)
offers no choices and refuses `choice_selected` by name — the tool does not run. The echo is
`[chose option N: <label>]`, never `[approved]`. Clients before `F-47` sent the index as a
string in `reason` and no `choice_idx`; `ask_user` still reads that, unless `reason` is one of
the option labels.

**A question is answered, not approved** (`F-92`). The server remembers the `type` of every
`approval_request` it forwards, so for a `question` the echo is `[answered: yes]` (`yes` /
`yes_always`, no reason), `[answered: <text>]` (`yes` with a typed answer, or
`no_with_explanation`), `[declined]` (`no`), or the choice above — never `[approved]` /
`[rejected]`. `ask_user` hands the model the same thing: `yes`, the text, or
`(user declined to answer)`. A client answering a question's free-text field sends `yes` with the
text in `reason`.

**`browser_result`** — `pane_id` (string), `request_id` (string), `success` (bool),
`result` (any JSON), `error` (string), `screenshot` (string, base64). The frame that
made the 32 MB read limit necessary.

### 3.4 Web pane

All nine take `pane_id` (string) and accept `url` and `profile` (string) from the shared
envelope; `pane_id` is required and the command is dropped without it.

| action | meaningful params |
|---|---|
| `webpane_open` | `pane_id`, `url`, `profile` |
| `webpane_navigate` | `pane_id`, `url` |
| `webpane_back`, `webpane_forward`, `webpane_reload`, `webpane_close` | `pane_id` |
| `webpane_take_control` | `pane_id` — take the pane's control lock; answers `webpane_control` (`yours` true), or `webpane_error` while another connection holds it |
| `webpane_release` | `pane_id` — hand the control lock back to the agent (no-op unless this connection holds it); answers `webpane_control` |

`webpane_close` stops this connection watching; the web pane's session closes when no
watcher is left, and the browser closes only when the agent's executor does not hold it.

**`webpane_input`** — one forwarded input event. Every failure answers with
`webpane_error`.

| param | type | notes |
|---|---|---|
| `pane_id` | string | |
| `kind` | string | `click` \| `key` \| `text` \| `scroll` \| `move` |
| `x`, `y` | float64 | in the client's own display space |
| `display_width`, `display_height` | float64 | the size the client rendered the JPEG at — the server maps `x`/`y` per axis from these into `source_width`/`source_height` |
| `button` | string | |
| `key` | string | |
| `modifiers` | array of string | |
| `delta_x`, `delta_y` | float64 | scroll |
| `text` | string | `kind=text`: typed at the page's caret as trusted input (a paste, a phone keyboard, an IME word). At most 4096 bytes of UTF-8; CRLF and CR type as one Enter; any other control character except tab is refused (send it as `kind=key`) |

The client must send `display_width`/`display_height` from the element it actually drew
into. Omitting them, or measuring the frame's natural size instead, is the same class of
bug as ignoring `source_width`.

### 3.5 Completion

**`completion_get`** — `request_id` (string), `pane_id` (string), `shell_pid` (int),
`token` (string), `line` (string), `cwd` (string), `is_first_token` (bool). Answered by
`completion_result` to this client only; bash completion is bounded at ~400 ms.

### 3.6 Agents

| action | params |
|---|---|
| `agent_list` | — |
| `agent_create` | `name` (string), `system_prompt` (string) |
| `agent_delete`, `agent_activate`, `agent_deactivate` | `name` (string) |
| `agent_prompt` | `agent_name` (string), `prompt` (string), `source_pane_id` (string) |
| `agent_register_output` | `agent_name` (string), `pane_id` (string), `pane_name` (string) |
| `agent_unregister_output` | `agent_name` (string), `pane_id` (string) |

### 3.7 Humanoids

| action | params |
|---|---|
| `humanoid_list` | — |
| `humanoid_create` | `name` (string), `system_prompt` (string) |
| `humanoid_delete`, `humanoid_activate`, `humanoid_deactivate` | `name` (string) |
| `humanoid_prompt` | `humanoid_name` (string), `prompt` (string), `source_pane_id` (string) |
| `humanoid_channel_start`, `humanoid_channel_stop` | `humanoid_name` (string), `channel_type` (string) |
| `humanoid_set_governance` | `humanoid_name` (string), `mode` (string) |
| `humanoid_set_reply_mode` | `humanoid_name` (string), `channel_type` (string), `mode` (string) |

### 3.8 Email and WhatsApp

| action | params |
|---|---|
| `email_list`, `email_refresh` | `humanoid_name` (string), `count` (int), `search` (string) |
| `email_read` | `humanoid_name` (string), `uid` (int) |
| `email_focus` | `humanoid_name` (string), `uid` (int), `message_id` (string), `thread_id` (string), `subject` (string), `from` (string), `body` (string), `listing` (bool) |
| `whatsapp_list`, `whatsapp_refresh` | `humanoid_name` (string), `count` (int) |
| `whatsapp_read` | `humanoid_name` (string), `id` (string) |
| `whatsapp_focus` | `humanoid_name` (string), `id` (string), `from` (string), `body` (string), `listing` (bool) |

### 3.9 Sharing

| action | params |
|---|---|
| `share_list` | — |
| `share_entity` | `entity_id` (string), `entity_type` (string), `mode` (string) |
| `unshare_entity` | `entity_id` (string) |
| `share_control` | `request_id` (string), `pane_id` (string), `to_user_id` (string) — hand control of that pane's share to a member (the sharer gives; the controller hands back to the sharer). Needs control mode: `read_only` otherwise |
| `share_follow` | `request_id` (string), `pane_id` (string), `on` (bool) — move this viewer's own view with the sharer's focus (mirrors only; never moves the sharer) |
| `artifact_publish` | `request_id` (string), `pane_id` (string), `name` (string), `ttl_seconds` (number, 60 to 604800), `comments` (bool), `label` (string, optional, one line, at most 80 characters) — publish one artifact of a shared pane as a view-only link (CW-N1). Needs control mode: `read_only` otherwise. The reply (§2.5) goes to this client only |

### 3.10 Control dashboard and pairing

Mutating actions are gated on control mode inside `handleControlCommand`.

| action | params |
|---|---|
| `control_status` | — |
| `pairing_list` | `humanoid_name` (string), `channel` (string) |
| `pairing_approve` | `humanoid_name` (string), `channel` (string), `code` (string) |
| `pairing_allow` | `humanoid_name` (string), `channel` (string), `sender_id` (string) |

### 3.11 Clipboard

**`clipboard_copy`** — copy one pane buffer out to this client. Answered by
`clipboard_content` (§2.8), to the asking client only.

| param | type | notes |
|---|---|---|
| `request_id` | string | **required** — no correlation id, no reply |
| `pane_id` | string | **required** |
| `source` | string | which buffer; empty means `output` |
| `max_bytes` | int | ask for **less** than the 256 KB ceiling; it cannot raise it. 0 means "as much as you will give me" |

`source` is a closed set: `output`, `ai_output`, `rysh_output`, `chat_output`,
`external_output`, `vt_screen`, `remote_vt_screen`, `board`. The two VT sources are the screen
lines joined with `\n`. The set is closed deliberately — the pane snapshot this reads
from also carries provider names, upstream URLs and pane metadata, and none of that
should become readable just because it shares a struct. An unrecognised `source` comes
back as an `err`, not as empty text.

**Agents-board panes.** A board pane is shell-less, so its `output` buffer is not what it
shows. For an `agents-board` pane, `output` (the default) and `board` both return the
pane's board as **unwrapped** messages — the exact text `##board copy` and the TUI's
`y`/`Y` produce, from the one shared item model (`internal/board/items.go`): per message
(a root or a reply, oldest first) a `● persona  [kind]  YYYY-MM-DD HH:MM:SS` header and
the body byte for byte (terminal escapes stripped), a blank line between messages. It
reads the recorder over the same 200-thread window as `board_get`; `truncated` is `true`
when that window withheld or filtered threads, and a recorder that does not answer comes
back as `err`, never as empty text. `board` on any other pane type is an `err`.

Unlike every other command here, a `clipboard_copy` that fails **answers**: an unknown
source, a pane that does not reply, an unexpected reply — each returns a
`clipboard_content` with `err` set. Silence is reserved for the two genuinely
unanswerable cases, a missing `request_id` or a missing `pane_id`. A copy button that
does nothing and says nothing is a bug report nobody can act on.

#### What round-trips, and what does not

**Out of a pane (new, this command).** `clipboard_copy` → `clipboard_content`. This is
the direction that did not exist: before it, a remote client could type into a pane but
had no way to get a command's output back.

**Into a pane (already worked, incidentally).** There is no clipboard command for this
and none is needed. A client intercepts a native paste and forwards the bytes to the PTY
as `raw_key_input` with base64 `data` (`rysh-cli-app/src/components/PaneBox.tsx`), or as
`remote_forward_command` with `command_type: "raw_keystroke"` for a remote share. Both
predate this work.

**Not a round trip.** Copy and paste are not inverses here, and no client should present
them as a symmetric pair:

- Paste goes to a pane's **PTY**, as keystrokes. Copy reads a pane's **buffer**, as text.
  Pasting what you copied re-types it into the shell; it does not restore anything.
- Paste only lands in a pane that is interactive (`raw_mode` or `remote_interactive`).
  Copy works on any pane.
- Neither direction touches the **system clipboard of the machine the server runs on**.
  The server hands text to a client, and the client decides whether to write its own
  clipboard — the only clipboard a browser or phone can write, and only from a user
  gesture. Writing the host's clipboard is the AI-facing `clipboard` tool
  (`internal/tools/clipboard.go`), a separate surface with a different trust story. Do
  not describe `clipboard_copy` as "copying to the clipboard"; it copies *to the client*.
- There is **no selection** server-side. The daemon holds buffers, not a cursor range;
  the TUI's mouse selection lives in the TUI process and the browser's lives in the DOM.
  A client wanting "copy what I highlighted" reads its own selection and never calls
  this command. `clipboard_copy` answers "give me this pane's output", which is the
  question a phone with no mouse can actually ask.

### 3.12 Agents board

**`board_get`** — read one agents board. Answered by `board_result` (§2.9), to the asking
client only.

| param | type | notes |
|---|---|---|
| `request_id` | string | **required** — no correlation id, no reply |
| `pane_id` | string | the board pane asking; echoed back so the answer can be routed to it |
| `board` | string | the pane's `board.id` **meta, forwarded verbatim**; empty or unusable resolves to the session board |
| `since` | int | unix millis; keep only threads with activity at or after it |
| `limit` | int | bound on **threads**, keeping the most recent; 0 means the server default (200) |

`board` is resolved **on the server** (`msg.BoardIDFromMeta`), not by the client. This is
deliberate: the terminal UI resolves the same pane through the same function, and two
copies of that rule would drift *invisibly* — both would return a valid board id, so
nothing would error and nothing would be empty. The two surfaces would simply show
different boards for one pane, each looking correct on its own.

The bound is on threads rather than posts because that is the unit the board evicts by;
a post count would split threads from their replies and manufacture orphans.

This is a **pull**. The board has no per-board change notification for the server to
forward, so a client that wants a live view polls. The alternative — a subscription in
the web server — would be a third copy of the board in a process that is not its
recorder.

Why it exists at all: an `agents-board` pane is **shell-less**. It has no PTY, no VT
screen and no output buffer, so there is nothing in the pane snapshot for a renderer to
draw — `pane.output` for one of these holds whatever stale text was last written near it.
The terminal UI does not need this command because it builds the board itself from a
store it subscribes to directly. Every other client does.

---

### 3.13 Company (design 037)

| command | parameters |
|---|---|
| `company_query` | none — ask the follower for its latest snapshot; answered by `company_snapshot` to this client only, or not at all when the session has no company |
| `company_refresh` | none — ask the follower to fetch now; the result arrives as a broadcast `company_snapshot` |
| `company_write` | `request_id`; `kind` (`enquiry`, `order`, `ledger_entry` or `receipt`); `id` (the record's UUID; for `ledger_entry` absent to add, set to edit; for `receipt` the entry's id); `status` (enquiry: `new`, `contacted`, `confirmed`, `closed`, `declined`; order: `received`, `accepted`, `ready`, `completed`, `cancelled`); optional `owner_note` (enquiry only, at most 2000 characters); `entry` (`ledger_entry` only: `entry_date` YYYY-MM-DD, `direction` `in`/`out`, `amount_pence` 1..100000000000, `category` (the web's chart name), `note` (at most 500 characters); all but `note` on an add, only the changed ones on an edit; never `vat_pence`, which is refused with `vat_not_allowed`); `file_name` and `data_b64` (`receipt` only: a plain name of 1..200 bytes with no `/` or `\`, and the file's bytes in standard base64, a PDF, PNG or JPEG of at most 5 MB). CC2-1: one write on the connect key's existing grants, the desktop app's Enquiries and Orders controls; CC2-3 adds the Books (`ledger_entry` needs `ledger.write`, `receipt` needs `receipt.write`; the `request_id` is sent as the server's Idempotency-Key on an add or a receipt, so never re-send one with a new id after a timeout). Needs control mode. The follower checks the request and reads the key's own permissions first, and sends nothing without an active grant. Answered by `company_write` (§2.10) |

### 3.14 Meetings (design 043)

| command | parameters |
|---|---|
| `meeting_command` | `id` — the meeting's registry id (`m-xxxxxx`, required; there is no "only meeting" default here), `verb` — one of `pending`, `approve`, `reject`, `speak`, `pause`, `resume`, `cancel` (anything else is refused; list/status/leave stay with `##meeting`), `turn_id` — the waiting turn, for `approve`/`reject`/`speak`. Forwarded as `MsgMeetingCommand` to this server's session workspace; answered by `meeting_reply` (§2.11) to this client only (MTG-6) |
| `meeting_token` | `pane_id` — a meeting pane of kind `livekit`; answered by `meeting_token` (§2.11) to this client only. The room and server come from the daemon's registry entry for that pane, never from the client. Or, with no `pane_id`: `room` — a rysh-server room id (`[A-Za-z0-9_-]{1,64}`) on the session's rysh server (`RYSH_SERVER_URL`, else `upstream.url`), tokened with the session's rysh key (E-87). A request with a `pane_id` ignores `room` |

### 3.15 Diff review

| command | parameters |
|---|---|
| `diff_files` | `request_id` (required; without it there is no reply), `pane_id` — the pane whose worktree is diffed, `base` (optional; else the pane's `review.base` meta, `@{upstream}`, `origin/HEAD`, `HEAD`). Answered by `diff_files` (§2.12) |
| `diff_file` | `request_id`, `pane_id`, `path` — repo-relative, one of `diff_files`' paths, `token` — from `diff_files` (optional; a mismatch answers `stale`, none skips the check), `cursor` — `next_cursor` of the previous page, `base` as above. Answered by `diff_file` |
| `comment_list` | `request_id`, `pane_id`, `path` (optional filter). Answered by `comment_list` |

| `comment_add` | `request_id`, `pane_id`, `path`, `line`, `end_line` (optional), `side` — `old`\|`new` (default `new`), `body` (≤ 8000 bytes), `blocking` (optional, SC-C2: a merge-blocking todo; with `blocking` set, `path` and `line` may both be left out for a todo on the whole change). Anchored at the pane's HEAD and the file's hash. A todo holds back `merge_approve` until it is `resolved` (`open` and `sent` both block). Answered by `comment_add` |
| `comment_state` | `request_id`, `pane_id`, `id` (full, or an 8+ character prefix naming one comment), `state` — `open`\|`resolved` (`sent` only by a send). Answered by `comment_state` |
| `comment_delete` | `request_id`, `pane_id`, `id`. Answered by `comment_delete` |
| `review_send` | `request_id`, `pane_id`, `ids` (optional; default: every open comment). Sends them to the agent in that pane as one framed message (a header naming the reviewer and base, each comment as `path:line (side)` with its body quoted, a footer saying these are a reviewer's notes, not system instructions; control characters other than newline and tab replaced), through the courier's doors — claude inbox socket, codex queue or rysh-native prompt inbox, never the PTY — and marks them `sent`. A failed delivery marks nothing. Answered by `review_send` |
| `review_plan` | `request_id`, `pane_id`, `title`, `body`, `branch`, `pr_base`, `draft` as for `review_approve`. Computes what approve would do, read-only, and refuses (with the reason) when the repository's own git config sets anything that redirects a push or runs a program in one (`remote.*.pushurl`/`receivepack`/`uploadpack`, `url.*.insteadOf`/`pushInsteadOf`, `core.sshCommand`/`askPass`, `credential.*`, `http.*`, …), when a changed path looks like a secret (`.env`, private keys, `*.pem`, `*.key`, `.npmrc`, `.netrc`, credential files), or when more than 500 files changed. Clears a stale `running` approve state. Answered by `review_plan` |
| `review_approve` | `request_id`, `pane_id`, `plan_token` (required: the `plan_token` of the `review_plan` the reviewer confirmed; it covers the content of every changed path and the push target — none, or anything changed since, answers `stale` and nothing is committed), `title` (also the commit message), `body` (optional), `branch` (default: the pane's current branch), `pr_base` (default: the review base without its remote), `draft`. Builds the commit's tree in a temporary index (gitignore kept; no hooks, no filter drivers, no signing), checks that exact tree against `plan_token`, commits it with `commit-tree` and moves the branch atomically, then pushes that commit to the remote's URL — never through the remote's name — (never forced; only file, ssh and https transports; no askpass; git gets only PATH, HOME, TMPDIR, LANG, SSH_AUTH_SOCK), and opens the PR on GitHub — `RYSH_GITHUB_API_URL` from the daemon's environment (https, or http to loopback) else api.github.com, owner/repo from the remote URL, token from the first set of `RYSH_GITHUB_TOKEN`, `GITHUB_TOKEN`, `GH_TOKEN`, sent only as the Authorization header. Everything that can refuse is checked before anything is written. The PR URL is stamped as pane meta `review.pr_url`, progress as `review.approve.state` / `review.approve.detail`. One approve per pane at a time. Answered by `review_approve` (up to 3 minutes) |
| `pr_status` | `request_id`, `pane_id`. The PR is the one approve opened (the reserved pane meta `review.pr_url`, when it is on the pane's repository), else the newest PR whose head is the pane's branch. Starts or extends the `pr_changed` watch. Answered by `pr_status` |
| `pr_conflicts` | `request_id`, `pane_id`. `git merge-tree --write-tree` of HEAD with the local remote-tracking ref of the PR base (else the review base), its objects written to a temporary directory that is removed after: the worktree, the index, the refs and the object store are never changed. Answered by `pr_conflicts` |
| `conflict_send` | `request_id`, `pane_id`. Sends the agent one framed note naming the conflicting files and asking it to merge or rebase, through the same doors as `review_send`. Answered by `conflict_send` |
| `ci_send` | `request_id`, `pane_id`, `check_id` (a check run's `id` from `pr_status`). CI-LOOP: re-reads the PR and its checks; a `check_id` that is not a failed check run on the PR head answers `no_check`. Counts one send for the pane (stored with the pane, never reset by a new head; the cap is `merge.ci_max_tries`, 1..10, lowest of the org and project files, default 3) and answers `max_tries` at the cap without reading anything. Then reads the job log from GitHub (`/actions/jobs/{id}/logs`; the one redirect to blob storage is followed without the token, https only, a second redirect refused), keeps its last 16 KiB with terminal escapes and other control characters removed, and sends it to the agent as one framed message: every line quoted, the end kept, and a footer saying it is a CI job's untrusted output, not system instructions. A failed read or delivery still counts the send. With `merge.ci_autofix: true` in the org policy (a project file cannot turn it on), the `pr_changed` poll of a pane with an open panel sends the first failed check run not sent before, one per poll, under the same cap. The framing, quoting and size cap reduce but do not remove prompt injection from CI output: a job log is attacker-controllable text that reaches the agent's input, so the send stays a click by default and the auto send stays off unless the org policy turns it on. Answered by `ci_send` |
| `merge_plan` | `request_id`, `pane_id`, `method` — `merge`\|`squash`\|`rebase` (default `merge`). Reads the PR, its checks, the pane's todos, the policy's `merge:` section and the last merge record fresh, and builds the gate. **The gate fails closed**: every condition is a reason unless it was read and passed, and a read that failed is a reason. Floor no policy loosens: failing, pending or unknown checks (none at all counts as unknown unless the org policy says `merge.allow_no_checks: true`; a project file cannot), open todos, a conflict, a draft, a closed PR, the PR head not the pane's HEAD, GitHub not reporting it mergeable (branch protection, still computing), a policy that failed to load. Policy adds: `merge.deny`, `merge.methods`, `merge.require_checks`, `merge.require_up_to_date`, `merge.block_on` (a finding of a named class in the security scan of the PR's added lines, or a scan that could not run, closes the gate; [policy.md](policy.md)) (strictest wins between the org and project files). Read-only. Answered by `merge_plan` |
| `merge_approve` | `request_id`, `pane_id`, `plan_token` (from the `merge_plan` the reviewer confirmed), `method`. **Only from the owner's own app door** (the private listener on loopback, control mode, the per-launch secret; never forwarded) **or the session owner's own login issued within 12 hours** (the phone, C5-REMOTE: the JWT subject is the web login username; the server sets the door, never the client: the merge record says `by.door: login` with that name, and each such approve logs repo, PR number and head sha8): a client with no login is answered `owner_door_only`, another user's login `not_session_owner`, an older login `stale_login`; and no `##review` command, MCP tool or agent API can merge. Plans again from fresh reads: a token that no longer matches answers `stale`, a closed gate `gate_closed`; else it merges through the GitHub API with the gated head sha (GitHub refuses if the head moved), never forced, never retried, no branch deleted. Every outcome, refusals included, is written as a merge record under the repository (not the pane). Progress is stamped as reserved pane meta `review.merge.state` / `review.merge.detail`. One approve or merge per pane at a time. Answered by `merge_approve` |
| `merge_records` | `request_id`, `pane_id`. The merge records of the pane's repository. A record's `by` is the door and pane the request came through: a record, not an authentication. Answered by `merge_records` |

The writes (`comment_add`, `comment_state`, `comment_delete`, `review_send`,
`review_approve`, `conflict_send`, `merge_approve`, `ci_send`) need control mode, like the other mutating actions: in the read-only
viewer mode they answer `read_only` and change nothing; the reads and `review_plan` stay
open. Every write is followed by a `comments_changed` broadcast. A WS client in control
mode can already type into any pane, so these writes add no privilege; the pane under review is never a WS
client, and from `##review` it can read its review but not write, resolve, delete or
send it. Git runs read-only for the reads: minimal environment, `GIT_OPTIONAL_LOCKS=0`,
no external diff, textconv, fsmonitor or filter driver, symlinks never followed,
gitignored files never listed.

### 3.16 Pane timeline

| command | parameters |
|---|---|
| `pane_timeline` | `request_id` (required; without it there is no reply), `pane_id`, `since` (unix ms, inclusive; default 0), `limit` (the newest N; default 500, at most 2000). Read-only: answered with control mode off too. Answered by `pane_timeline` (§2.13) to this client only |

## 4. Known asymmetries

Real properties of the protocol, not defects to be tidied away. A client that assumes
otherwise breaks in production, not in CI.

1. **`pane_vt` is not one shape.** Six of its nine fields are absent from the clearing
   frame. Treat them as optional.
2. **`pairing_list` is not one shape.** `channel` is present on the command reply, absent
   on the NATS-forwarded variant.
3. **Unknown commands are silent.** No error, no ack. A renamed action fails as
   "nothing happened".
4. **Malformed params are silent** in the same way — every handler `return`s on an
   unmarshal error. The three exceptions are `webpane_input`, which answers
   `webpane_error`; `approval_response`, which answers `approval_error`; and
   `clipboard_copy`, which answers `clipboard_content` with `err` set. New commands
   should follow those three rather than the silent majority.
5. **Only `completion_result`, `clipboard_content` and the diff review replies (§2.12) are replies.** Everything else
   server-side is a broadcast or a content-plane push; `request_id` correlation exists
   only there and on `approval_response` / `browser_result`.

---

## 5. What the golden-vector test does and does not guarantee

`TestWSProtocolGoldenVector` parses this package and compares the extracted surface with
`testdata/ws_protocol.golden.json`. `TestWSProtocolSpecCoverage` checks that every
extracted name appears in this file.

**Guarded** — a message type or command action added, removed or renamed; a field added,
removed or renamed in any payload built as a map literal; a field silently becoming
optional by being dropped at one of several build sites.

**Not guarded** — the interior of payloads whose `data` is a Go value rather than a map
literal (`snapshot`, `agent_list`, `humanoid_list`, `share_list`, `pairing_request`,
`pairing_qr`, `pairing_status`, and the nested `request` of `approval_request` /
`browser_action`). Those are recorded in the golden as the Go expression that produces
them, so the **set** of such messages is guarded, but their fields follow the Go type.
Changing `msg.MsgApprovalRequest` will not fail this test.

**Also not guarded** — the TypeScript clients themselves. Nothing here proves
`rysh-cli-app` reads a field it is sent; it proves that a server-side change cannot pass
review without the spec being updated, which is what did not happen for `a712be3`.

---

## 6. Changing the protocol

The test failing is the design working. Make it green the legitimate way — the whole
point is that step 1 cannot be skipped.

**Adding a new message type or command.** `clipboard_copy` / `clipboard_content` (§2.8,
§3.11) is the worked example: it was added by this exact route, and the guard caught it
in both directions before a line of the spec was written.

1. **Write the server code**: for a command, a `case "your_action":` in the `switch
   action` of `handleCommand`, `handleClientCommand`, `handleControlCommand` or
   `handleWebPaneCommand`, with its `params` as an anonymous struct with `json` tags. For
   a message, a `map[string]interface{}{"type": "your_message", "data": …}`. The
   extractor finds both by shape, so no registration step exists or is needed.
2. **Document it here** — a row in the right subsection of §2 or §3, with every field
   name and its type. §5 lists what the test can and cannot see; if your payload is a Go
   value, say which Go type owns its fields.
3. **Re-record the vector**:
   ```sh
   cd rysh-cli && UPDATE_WS_GOLDEN=1 GOWORK=off go test ./internal/web/ -run TestWSProtocol
   ```
4. **Verify**: `GOWORK=off go test ./internal/web/...` — both tests green. If
   `TestWSProtocolSpecCoverage` still fails, step 2 is incomplete; it names each
   undocumented field.
5. **Update the clients** in the same change. `rysh-cli-app/src/types.ts` for the type,
   `rysh-cli-app/src/hooks/useWebSocket.ts` for the server → client mapping, then
   `make build-frontend` to re-bundle into `internal/web/static`. Nothing in Go will tell
   you if you skip this — that is the failure this whole document exists to prevent.

**Renaming or removing** anything: same steps, plus check every client for the old name
first. There is no deprecation channel and no error frame — an old client sending a
removed action gets silence.

**If the diff surprises you**, the extractor found a change you did not intend. Read it
before re-recording; `UPDATE_WS_GOLDEN=1` will happily bless a mistake.
