---
name: sandbox
description: Use rysh Sandboxes from a coding agent — create a Linux sandbox, run commands and move files in it, drive the agents inside it, and delete it when done.
---

A **rysh sandbox** is a Linux machine that rysh runs for your workspace. You
drive it with `rysh sandbox …` from the person's machine. `rysh sandbox` reads
the server, workspace and API key from the `upstream:` block of
`rysh.config.yaml`; if that block is missing, or the server answers that
sandboxes are not enabled for this workspace, tell the person and stop. Do not
retry in a loop.

## No workspace yet

When the person wants you to have a workspace of your own, ask for their
e-mail address, then:

```sh
rysh sandbox signup --email <their address> --agent-name <your name> --server <url> --json
```

- The server mails them a link; **they** open it, signed in with that
  address, and click Confirm. Tell them so, then wait: the command polls by
  itself. Never confirm it for them.
- The key comes back once. It is saved owner-only and the reply names the
  file (`key_file`); never paste the key anywhere else.
- If this computer has no sign-in yet, the new workspace becomes it (the
  reply names `login_dir`), so the sandbox commands work at once from any
  directory. A sign-in that is already there is kept as it is.
- If you cannot wait, add `--no-wait` and later run
  `rysh sandbox signup --poll <signup-id>`.

## When to use one

Use a sandbox for builds, test runs, code you do not trust and long jobs, so
they do not run on the person's own computer. Ask before creating one if the
person has not asked for it.

## The rules

- **Always pass the sandbox id.** Every command after `create` takes it; never
  guess one, and never act on a sandbox you did not create unless the person
  names it.
- **Never quote prices or limits from memory.** If the person asks what a
  sandbox costs, say you do not know and point them to their workspace.
- **Secrets by name only.** Never paste a key or token into a command line, a
  file you copy in, or a prompt. If a job needs one, ask the person to put it
  in the workspace's secret store.
- **Delete the sandboxes you created** when the work is done, after copying
  out what the person needs (snapshots too).

## Create, use, delete

```sh
rysh sandbox create --name tests --json                  # prints the new sandbox, with its id
rysh sandbox list
rysh sandbox get <id>
rysh sandbox exec <id> --cwd /tmp/work -- make test      # exits with the command's own exit code
rysh sandbox exec <id> --stdin -- sh -c 'cat > /tmp/work/input.txt' < input.txt
rysh sandbox cp ./repo.tar.gz <id>:/tmp/repo.tar.gz      # copy in
rysh sandbox cp <id>:/tmp/work/report.txt ./report.txt   # copy out
rysh sandbox stop <id>                                   # stop; the disk is kept
rysh sandbox resume <id>
rysh sandbox delete <id>                                 # cannot be undone
```

- Leave `--size` out: a choice of sizes is not available yet.
- `exec` runs one command (no shell unless you call one, as above), with
  `--timeout` in seconds for long jobs. Its output is capped at 1 MiB, and
  `--stdin` input too.
- `cp` moves one file of up to 16 MiB, and reaches only the sandbox user's
  home (`~/…`) or `/tmp`.
- Read the exit code. A non-zero code is the command's answer, not a reason to
  run it again unchanged.

## Drive the agent inside

```sh
rysh sandbox prompt <id> --wait 50 -- 'run the tests and fix the first failure'
rysh sandbox steer <id> -- 'only touch the parser package'      # adds to the running turn
rysh sandbox interrupt <id>                                     # stops the current turn
rysh sandbox events <id>                                        # follow what happens
```

`prompt --wait` waits at most about 50 seconds; a longer turn keeps running,
so follow it with `events`. Pass `--pane <pane>` when the sandbox runs more
than one agent. When the agent
inside stops to ask for approval, do not answer it yourself: tell the person
which sandbox and pane need them.

## Secrets, variables and network

By default, a sandbox cannot reach the internet. On the rysh-operated host,
`--allow`, `--allow-git`, `--secret` and environments can be turned off: a create
that asks for one is refused (400). Tell the person and stop.

```sh
rysh sandbox create --name tests --secret GITHUB_TOKEN --env CI=1 --allow api.github.com:443 --json
rysh sandbox create --name app --environment staging --json   # an environment a workspace admin keeps
rysh sandbox env ls                                            # the workspace's environments
rysh sandbox env get staging
```

- Environments are the workspace's shared setup: read them any time, but change one
  (`env put`, `env rm`) only when the person asks.

- `--secret NAME` (or `NAME:path`, as a file in the sandbox home) takes the value from
  *your* environment variable `NAME`, never from the command line. If the person has not
  set it, ask them to; never type the value.
- **Never pass a secret with --env**: `--env K=V` puts the value on the command line, so
  it is only for plain settings.
- `--allow host:port` is the sandbox's outbound allow-list; ask before widening it.
- `--allow-git github` adds `github.com:443` and `codeload.github.com:443` to that list.
  It is not read-only: the sandbox can reach any
  github.com repository and push to any repository it can sign in to. Use it only when the
  person wants GitHub reached from the sandbox.

## Reach it, show it, copy it

Ports and snapshots are not available in the limited preview.

```sh
rysh sandbox port <id> ls
rysh sandbox port <id> url 3000                  # a link that works for about 10 minutes
rysh sandbox port <id> public 3000 off
rysh sandbox screenshot <id> screen.png
rysh sandbox desktop <id>                        # a one-time link to watch the desktop in a browser
rysh sandbox snapshot create <id> clean-install
rysh sandbox snapshot ls
rysh sandbox create --from-snapshot <snap> --name retry
```

- **Never make a port public unless the person asks**, and turn it off again
  (`port <id> public <port> off`) when they are done. A public port is open to
  anyone on the internet who has the URL.
- A desktop link (`desktop`, and `--control` to drive it) works once; give it
  to the person, never paste it anywhere public.
- A snapshot is a stored disk, and a sandbox made from one is a new sandbox:
  delete the ones you made (`snapshot rm`, `delete`) when the work is done.

## Self-hosted servers only: ssh

On the rysh-operated host these answer 501; use `exec` and `cp`.

```sh
rysh sandbox create --ssh --name dev --json      # a fresh key; the sandbox's host key is pinned here
rysh sandbox ssh <id> -- uname -a                # ssh with that key and pinned host key only
```

## When something fails

- `create` refused: say why (the message names it) and stop.
- `exec` timed out: report the timeout and what ran; ask before a longer one.
- Lost track of a sandbox: `rysh sandbox list` shows them; do not create a
  second one for the same job.
