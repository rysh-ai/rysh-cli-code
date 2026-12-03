"""Run the SDK examples against the fake rysh (no session, no network).

    python3 -m unittest sdk/examples/test_examples.py        # from the repo root

The fake is sdk/python/tests/fake_rysh.py (or sdk/typescript/test/fake-rysh.mjs),
copied under its own name into a temp dir that is never on PATH; the examples
take it from RYSH_BINARY. The TypeScript twin runs only when ESBUILD names an
esbuild binary by absolute path (it bundles the example; nothing is installed);
without it the test says NOT RUN and skips.
"""

import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SDK = os.path.dirname(HERE)


def j(v):
    return json.dumps(v) + "\n"


def exec_ok(output):
    return j({"ok": True, "status": 0, "command": "x", "output": output, "status_aware": True})


PANE = {"id": "pane-7", "title": "calm-heron", "tab_id": "t1", "tab_title": "T", "lane_id": "l1", "stack_id": "g1",
        "status": "idle", "mode": "shell", "program": "claude", "needs_you": False, "active": False, "meta": {}}


def review_rules(needs_you=False):
    return [
        {"has": ["--", "##pane new --json --claude review the open diff and list risky changes"],
         "stdout": exec_ok(j({"alias": "calm-heron", "tab_id": "t1"}))},
        {"has": ["--", "##pane info calm-heron --json"], "stdout": exec_ok(j(PANE))},
        {"has": ["wait", "--until", "idle"],
         "stdout": j({"status": "reached", "exit_code": 0, "pane_id": "pane-7", "until": "idle",
                      "state": "needs_you" if needs_you else "idle", "needs_you": needs_you, "waited_ms": 1200})},
        {"has": ["screen"], "stdout": j({"pane_id": "pane-7", "rows": ["", "1. auth.go: token check moved", "2. no tests for it", ""]})},
        {"has": ["board", "post"]},
    ]


class ExampleCase(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        d = self.dir.name
        self.log, self.scenario = os.path.join(d, "argv.log"), os.path.join(d, "scenario.json")
        self.env = dict(os.environ, FAKE_RYSH_LOG=self.log, FAKE_RYSH_SCENARIO=self.scenario, RYSH_SESSION="demo")
        self.env.pop("RYSH_BINARY", None)

    def tearDown(self):
        self.dir.cleanup()

    def fake(self, src, interpreter):
        b = os.path.join(self.dir.name, "fake-rysh-bin")
        with open(b, "w") as f:
            f.write("#!%s\n" % interpreter)
            with open(src) as s:
                f.write(s.read())
        os.chmod(b, os.stat(b).st_mode | stat.S_IXUSR)
        self.env["RYSH_BINARY"] = b

    def rules(self, rules):
        with open(self.scenario, "w") as f:
            json.dump(rules, f)

    def calls(self):
        with open(self.log) as f:
            return [json.loads(l) for l in f if l.strip()]

    def check_review(self, run):
        self.rules(review_rules())
        r = run()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("2. no tests for it", r.stdout)
        calls = self.calls()
        self.assertEqual(calls[-1], ["board", "post", "--session", "demo", "--kind", "status", "--",
                                     "review done in calm-heron: 2 findings"])
        # It never types into the pane or approves anything.
        self.assertFalse(any(c[0] == "send" or "##pane send" in " ".join(c) for c in calls), calls)

        self.rules(review_rules(needs_you=True))
        open(self.log, "w").close()
        r = run()
        self.assertEqual(r.returncode, 3, r.stdout + r.stderr)
        self.assertIn("needs you", r.stderr)
        self.assertFalse(any(c[0] == "board" for c in self.calls()), "posted although the agent needs a human")


class TestPythonExamples(ExampleCase):
    def test_agent_review(self):
        self.fake(os.path.join(SDK, "python", "tests", "fake_rysh.py"), sys.executable)
        self.check_review(lambda: subprocess.run([sys.executable, "-I", os.path.join(HERE, "agent_review.py")],
                                                 env=self.env, capture_output=True, text=True, timeout=60))


class TestTypeScriptExamples(ExampleCase):
    def test_agent_review(self):
        esbuild, node = os.environ.get("ESBUILD", ""), shutil.which("node")
        if not (os.path.isabs(esbuild) and os.access(esbuild, os.X_OK) and node):
            self.skipTest("NOT RUN: set ESBUILD=<absolute path to esbuild> (and have node) to run the TypeScript twin")
        out = os.path.join(self.dir.name, "agent_review.mjs")
        subprocess.run([esbuild, os.path.join(HERE, "agent_review.ts"), "--bundle", "--platform=node", "--format=esm",
                        "--outfile=" + out, "--log-level=warning"], check=True, timeout=120)
        self.fake(os.path.join(SDK, "typescript", "test", "fake-rysh.mjs"), node)
        self.check_review(lambda: subprocess.run([node, out], env=self.env, capture_output=True, text=True, timeout=60))


if __name__ == "__main__":
    unittest.main()
