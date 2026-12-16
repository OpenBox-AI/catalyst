// Stopping `npm run web` with real signals, in a real child process: a terminal Ctrl-C reaches the server
// twice about a millisecond apart (the terminal's SIGINT and npm's forwarded one), and both must take the
// one graceful stop that waits for a running change. A stop signal more than a second later is the
// deliberate hard stop. The child runs shutdown.ts itself (Node strips its types); the running change is
// a stub process writing to the child's pipe, so stopping too early shows as EPIPE.
import { spawn, type ChildProcess } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { afterAll, beforeAll, describe, expect, it } from "vitest";

const SHUTDOWN_MODULE = fileURLToPath(new URL("./shutdown.ts", import.meta.url));

/** The server stand-in: a running change, then the bridge's close waits for it, as `close()` does. */
const CHILD = `
import { spawn } from "node:child_process";
import { appendFileSync } from "node:fs";
import { pathToFileURL } from "node:url";
const log = (m) => appendFileSync(process.env.LOG, m + "\\n");
const change = spawn(process.execPath, [process.env.STUB], { stdio: ["ignore", "pipe", "ignore"], detached: true, env: process.env });
change.stdout.on("data", () => undefined);
const ended = new Promise((resolve) => change.once("exit", resolve));
const { shutdownOnSignals } = await import(pathToFileURL(process.env.SHUTDOWN_MODULE).href);
shutdownOnSignals(async () => { await ended; log("bridge closed"); }, async () => { log("server closed"); });
process.on("exit", (code) => log("exit " + code));
log("ready");
setInterval(() => undefined, 1000);
`;

/** The running change: writes its last line after CHANGE_MS, and says whether anyone was still reading. */
const STUB = `
const { appendFileSync } = require("node:fs");
const log = (m) => appendFileSync(process.env.LOG, m + "\\n");
log("change " + process.pid);
setTimeout(() => {
  process.stdout.write("done\\n", (error) => {
    log(error ? "change EPIPE" : "change finished");
    process.exit(0);
  });
}, Number(process.env.CHANGE_MS));
`;

let dir: string;
beforeAll(() => {
  dir = mkdtempSync(join(tmpdir(), "openbox-web-shutdown-"));
  writeFileSync(join(dir, "child.mjs"), CHILD);
  writeFileSync(join(dir, "stub.cjs"), STUB);
});
afterAll(() => rmSync(dir, { recursive: true, force: true }));

const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));
async function until(check: () => boolean, ms = 10_000) {
  const end = Date.now() + ms;
  while (!check() && Date.now() < end) await wait(10);
  return check();
}

/** Starts the server stand-in with a change that runs `changeMs`; resolves once it is listening. */
async function start(name: string, changeMs: number) {
  const logFile = join(dir, `${name}.log`);
  const lines = () => (existsSync(logFile) ? readFileSync(logFile, "utf8").trim().split("\n") : []);
  const child: ChildProcess = spawn(process.execPath, [join(dir, "child.mjs")], {
    stdio: "ignore",
    env: { PATH: process.env.PATH ?? "", LOG: logFile, STUB: join(dir, "stub.cjs"), SHUTDOWN_MODULE, CHANGE_MS: String(changeMs) },
  });
  const exited = new Promise<number | null>((resolve) => child.once("exit", (code) => resolve(code)));
  expect(await until(() => lines().includes("ready") && lines().some((l) => /^change \d+$/.test(l)))).toBe(true);
  const changePid = Number(lines().find((l) => /^change \d+$/.test(l))!.split(" ")[1]);
  const cleanup = () => { try { process.kill(-changePid, "SIGKILL"); } catch { /* finished */ } };
  return { child, exited, lines, cleanup };
}

describe("stopping npm run web with real signals", () => {
  it("treats a Ctrl-C delivered twice, 20 ms apart, as one stop that waits for the running change", async () => {
    const { child, exited, lines, cleanup } = await start("double-sigint", 1500);
    try {
      const signalled = Date.now();
      child.kill("SIGINT");
      await wait(20);
      child.kill("SIGINT");
      expect(await exited).toBe(130);
      expect(Date.now() - signalled).toBeGreaterThanOrEqual(1000);
      expect(lines().filter((l) => !/^change \d+$/.test(l) && l !== "ready")).toEqual(["change finished", "bridge closed", "server closed", "exit 130"]);
    } finally {
      cleanup();
    }
  });

  it("stops at once on a second stop signal more than a second later, cutting off the change", async () => {
    const { child, exited, lines, cleanup } = await start("hard-stop", 6000);
    try {
      child.kill("SIGINT");
      await wait(1200);
      const hardStop = Date.now();
      child.kill("SIGINT");
      expect(await exited).toBe(130);
      expect(Date.now() - hardStop).toBeLessThan(1000);
      expect(lines()).not.toContain("bridge closed");
      expect(lines()).not.toContain("change finished");
    } finally {
      cleanup();
    }
  });

  it("takes the same graceful path when the terminal closes (SIGHUP), exiting 129", async () => {
    const { child, exited, lines, cleanup } = await start("sighup", 600);
    try {
      child.kill("SIGHUP");
      expect(await exited).toBe(129);
      expect(lines().filter((l) => !/^change \d+$/.test(l) && l !== "ready")).toEqual(["change finished", "bridge closed", "server closed", "exit 129"]);
    } finally {
      cleanup();
    }
  });
});
