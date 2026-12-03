#!/usr/bin/env python3
"""Start a Claude agent pane on a task, wait for it, read its answer, post to the board.

    python3 sdk/examples/agent_review.py ["review the open diff and list risky changes"]

Runs against your running rysh session (RYSH_SESSION, else the default one) through
the local `rysh` binary (RYSH_BINARY, else `rysh` on PATH). It only starts a pane,
waits, reads the screen and posts: it never types into the pane and never approves
anything. If the agent stops to ask a human, the script says so and exits 3.
"""

import os
import sys

sys.path.insert(0, __file__.rsplit("/", 2)[0] + "/python/src")  # run from a checkout

import rysh


def main() -> int:
    task = " ".join(sys.argv[1:]) or "review the open diff and list risky changes"
    s = rysh.Session(os.environ.get("RYSH_SESSION") or None, binary=os.environ.get("RYSH_BINARY", "rysh"))
    try:
        pane = s.spawn(agent="claude", prompt=task)
        done = s.wait_for(pane, "idle", timeout=1800)
    except rysh.RyshError as e:
        print(f"rysh: {e}", file=sys.stderr)
        return e.exit_code or 1
    if done.needs_you:
        print(f"pane {pane.title} needs you; open it in rysh to answer", file=sys.stderr)
        return 3
    answer = [row for row in s.screen(pane) if row.strip()]
    print("\n".join(answer[-20:]))
    findings = sum(1 for row in answer if row.lstrip()[:1].isdigit())
    s.board_post(f"review done in {pane.title}: {findings} findings", kind="status")
    return 0


if __name__ == "__main__":
    sys.exit(main())
