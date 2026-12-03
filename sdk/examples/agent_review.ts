// Start a Claude agent pane on a task, wait for it, read its answer, post to the
// board (TypeScript twin of agent_review.py).
//   npx tsx sdk/examples/agent_review.ts ["review the open diff and list risky changes"]
// Runs against your running rysh session (RYSH_SESSION, else the default one) through
// the local `rysh` binary (RYSH_BINARY, else `rysh` on PATH). It never types into the
// pane and never approves anything; if the agent stops to ask a human, it exits 3.
import { RyshError, Session } from "../typescript/src/index.js";

async function main(): Promise<number> {
  const task = process.argv.slice(2).join(" ") || "review the open diff and list risky changes";
  const s = new Session(process.env.RYSH_SESSION || undefined, { binary: process.env.RYSH_BINARY || "rysh" });
  let pane, done;
  try {
    pane = await s.spawn({ agent: "claude", prompt: task });
    done = await s.waitFor(pane, "idle", { timeout: 1800 });
  } catch (e) {
    if (e instanceof RyshError) {
      console.error(`rysh: ${e.message}`);
      return e.exitCode ?? 1;
    }
    throw e;
  }
  if (done.needsYou) {
    console.error(`pane ${pane.title} needs you; open it in rysh to answer`);
    return 3;
  }
  const answer = (await s.screen(pane)).filter((row) => row.trim() !== "");
  console.log(answer.slice(-20).join("\n"));
  const findings = answer.filter((row) => /^\d/.test(row.trimStart())).length;
  await s.boardPost(`review done in ${pane.title}: ${findings} findings`, { kind: "status" });
  return 0;
}

main().then((code) => { process.exitCode = code; });
