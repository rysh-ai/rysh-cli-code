// Smoke test of the PACKED @rysh/sdk (scripts/release/build-sdks.sh): imports
// the unpacked npm tarball's dist/ through its package.json, checks the
// version and exports, and drives run() against the fake rysh. Plain Node, no
// test runner, nothing installed.
//
//   node test/pack-smoke.mjs <unpacked package dir> <fake-rysh.mjs> <version>
import assert from "node:assert/strict";
import { chmodSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";

const [pkgDir, fake, version] = process.argv.slice(2);
const pkg = JSON.parse(readFileSync(join(pkgDir, "package.json"), "utf8"));
assert.equal(pkg.name, "@rysh/sdk");
assert.equal(pkg.version, version);
assert.equal(pkg.private, true, "publishing is paused: the package stays private");
const sdk = await import(pathToFileURL(join(pkgDir, pkg.main)).href);
for (const name of ["Session", "Pane", "run", "UNTIL", "RyshError", "CommandError", "PartialError",
  "GateBlockedError", "BudgetExceededError", "RyshTimeoutError", "PaneGoneError", "BinaryNotFoundError"]) {
  assert.ok(sdk[name] !== undefined, `export ${name} missing`);
}
readFileSync(join(pkgDir, pkg.types), "utf8");

const dir = mkdtempSync(join(tmpdir(), "rysh-sdk-pack-"));
try {
  const log = join(dir, "argv.log"), scenario = join(dir, "scenario.json"), bin = join(dir, "fake-rysh-bin");
  writeFileSync(bin, `#!${process.execPath}\n` + readFileSync(fake, "utf8"));
  chmodSync(bin, 0o755);
  const env = { PATH: process.env.PATH ?? "", FAKE_RYSH_LOG: log, FAKE_RYSH_SCENARIO: scenario };
  const j = (v) => JSON.stringify(v) + "\n";
  const calls = () => readFileSync(log, "utf8").split("\n").filter(Boolean).map((l) => JSON.parse(l));

  writeFileSync(scenario, JSON.stringify([{ has: ["run"], stdout: j({ status: "done", exit_code: 0, result: { files_changed: ["a.go"], tokens_used: 7 } }) }]));
  const r = await sdk.run({ prompt: "fix the test", binary: bin, env });
  assert.deepEqual([r.status, r.filesChanged, r.tokensUsed], ["done", ["a.go"], 7]);
  assert.deepEqual(calls()[0], ["run", "--json", "fix the test"]);

  rmSync(log);
  writeFileSync(scenario, JSON.stringify([{ has: ["run"], stdout: j({ status: "gate_blocked", exit_code: 3 }), exit: 3 }]));
  const err = await sdk.run({ prompt: "deploy", binary: bin, env }).catch((e) => e);
  assert.ok(err instanceof sdk.GateBlockedError, "exit 3 throws GateBlockedError");
  assert.equal(calls().length, 1, "a gate is never retried");
} finally {
  rmSync(dir, { recursive: true, force: true });
}
console.log(`pack smoke PASS: @rysh/sdk ${version}`);
