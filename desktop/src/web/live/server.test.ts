// The live web bridge against a stub CLI (OPENBOX_BIN): argv and stdin reach the binary unchanged,
// lines stream as they are printed, refused argv and oversized stdin never start a process, only this
// Mac's loopback clients addressing this server are answered, closing waits for a change, and a
// compilation is cancelled by its handle. The real openbox CLI is never run here, and the bridge never
// sees the developer's environment (no OPENBOX_HOME, no real home).
import { EventEmitter } from "node:events";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { zstdCompressSync } from "node:zlib";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import { liveBridge } from "../../../vite.web.config";
import { commands } from "../../testing/allow-list-contract";
import { httpTransport } from "./client";
import { bridgeHostRefusal, createLiveBridge, DESKTOP_ONLY_VERBS, desktopOnlyRefusal, hostGuard, resolveBinary } from "./server";
import { shutdownOnSignals } from "./shutdown";

const REF = `sref1_${"a".repeat(64)}`;

/** A stand-in CLI: logs each run, prints argv and stdin back as its first line, then (unless it is a
 *  bounded read) a second line 300 ms later. STUB_HANG keeps it running until it is signalled, and then
 *  prints its own last line; STUB_RAW prints raw bytes instead; STUB_ORPHAN leaves a process outside its
 *  group holding stdout and exits without output. */
const STUB = `#!/usr/bin/env node
const fs = require("fs");
const log = (entry) => fs.appendFileSync(process.env.STUB_LOG, JSON.stringify(entry) + "\\n");
const argv = process.argv.slice(2);
let stdin = "";
// STUB_HOLD: a run whose stdin stays open (an agent sign-in) logs a signal at once, and says when it can.
if (process.env.STUB_HOLD) {
  process.on("SIGTERM", () => { log({ terminated: true }); process.exit(143); });
  log({ ready: true });
}
process.stdin.setEncoding("utf8");
process.stdin.on("data", (d) => (stdin += d));
process.stdin.on("end", () => {
  // The handler comes before the start entry and the first line: a test may signal as soon as it sees either.
  if (process.env.STUB_HANG) {
    process.on("SIGTERM", () => {
      log({ terminated: true });
      process.stdout.write(JSON.stringify({ schema_version: 1, cancelled_by: "SIGTERM" }) + "\\n", () => process.exit(143));
    });
    setInterval(() => undefined, 1000);
  }
  log({ argv, stdin, start: Date.now() });
  if (process.env.STUB_RAW) { process.stdout.write(Buffer.from(process.env.STUB_RAW, "base64")); return; }
  if (process.env.STUB_ORPHAN) {
    const orphan = require("child_process").spawn(process.execPath, ["-e", "setTimeout(() => undefined, 6000)"], { stdio: ["ignore", "inherit", "ignore"], detached: true });
    log({ orphan: orphan.pid });
    orphan.unref();
    return;
  }
  process.stdout.write(JSON.stringify({ schema_version: 1, argv, stdin }) + "\\n");
  if (process.env.STUB_HANG) return;
  const bounded = argv[0] === "finops" || argv[0] === "timeline";
  setTimeout(() => {
    if (!bounded) process.stdout.write(JSON.stringify({ schema_version: 1, second: true }) + "\\r\\n\\n");
    process.stderr.write("stub stderr");
    log({ end: Date.now() });
    process.exit(0);
  }, Number(process.env.STUB_DELAY ?? 300));
});
`;

let dir: string;
let stub: string;
let logFile: string;

beforeAll(() => {
  dir = mkdtempSync(join(tmpdir(), "openbox-web-bridge-"));
  stub = join(dir, "openbox-stub");
  logFile = join(dir, "runs.log");
  writeFileSync(stub, STUB);
  chmodSync(stub, 0o755);
});
afterAll(() => rmSync(dir, { recursive: true, force: true }));

const runs = (): Record<string, unknown>[] => (existsSync(logFile) ? readFileSync(logFile, "utf8").trim().split("\n").filter(Boolean).map((l) => JSON.parse(l)) : []);
const clearRuns = () => rmSync(logFile, { force: true });
const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));
/** How long `until` waits, and a test's own limit: longer than all the waits in one test together, so a
 *  wait that fails is reported by name and not as a test that timed out. */
const WAIT_MS = 10_000;
const TEST_LIMIT_MS = 60_000;
vi.setConfig({ testTimeout: TEST_LIMIT_MS });
/** Resolves true once `check` holds; throws naming `what` when it does not within `ms`. */
async function until(what: string, check: () => boolean, ms = WAIT_MS): Promise<true> {
  const end = Date.now() + ms;
  while (!check()) {
    if (Date.now() >= end) throw new Error(`waited ${ms} ms for ${what}; the stub logged ${JSON.stringify(runs())}`);
    await wait(25);
  }
  return true;
}
const started = () => runs().some((r) => r.argv);
const terminated = () => runs().some((r) => r.terminated);

/** A server on 127.0.0.1 with the bridge mounted, as `npm run web` mounts it. Its env is only what the
 *  stub needs (PATH finds node), plus `env`; its home is the scratch folder. */
async function serve(env: Record<string, string> = {}, options: { closeGraceMs?: number; now?: () => number } = {}) {
  const server: Server = createServer();
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const port = (server.address() as AddressInfo).port;
  const bridge = createLiveBridge({ port, env: { PATH: process.env.PATH ?? "", OPENBOX_BIN: stub, STUB_LOG: logFile, ...env }, home: dir, log: () => undefined, ...options });
  server.on("request", (req, res) => bridge.middleware(req, res, () => { res.statusCode = 404; res.end(); }));
  const base = `http://127.0.0.1:${port}`;
  const post = (path: string, body: unknown) => fetch(`${base}/__openbox${path}`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });
  const transport = httpTransport(post);
  const close = () => new Promise<void>((resolve) => { void bridge.close(); server.closeAllConnections(); server.close(() => resolve()); });
  return { port, base, transport, post, bridge, close };
}

/** A raw request, so a test can send the Host and Origin a browser on another site would. */
function raw(port: number, path: string, headers: Record<string, string>, body?: string): Promise<{ status: number; text: string; headers: Record<string, unknown> }> {
  return new Promise((resolve, reject) => {
    const req = request({ host: "127.0.0.1", port, path, method: body ? "POST" : "GET", headers }, (res) => {
      let text = "";
      res.on("data", (c) => (text += c));
      res.on("end", () => resolve({ status: res.statusCode ?? 0, text, headers: res.headers }));
    });
    req.on("error", reject);
    req.end(body);
  });
}

describe("live web bridge: writes reach the CLI exactly as from the desktop", () => {
  it("passes argv (canonicalised as the Rust bridge does) and stdin through unchanged, and streams each line", async () => {
    const { transport, close } = await serve();
    clearRuns();
    try {
      const stdin = JSON.stringify({ key: "retention_days", value: 14, note: "ünïcode \"quoted\" \\ line\nbreak" });
      const seen: { line: string; at: number }[] = [];
      const exit = await transport.run(["config", "set"], stdin, (line) => seen.push({ line, at: Date.now() }));
      const finished = Date.now();
      expect(exit).toEqual({ code: 0, stderr: "stub stderr", mutating: true });
      expect(seen.map((s) => JSON.parse(s.line))).toEqual([{ schema_version: 1, argv: ["config", "set", "--json"], stdin }, { schema_version: 1, second: true }]);
      // The first line arrived while the CLI was still running, not with the exit.
      expect(finished - seen[0]!.at).toBeGreaterThanOrEqual(200);
      expect(runs()[0]).toMatchObject({ argv: ["config", "set", "--json"], stdin });

      const goal = await transport.run(["session", "goal", "set", "Ship the web page", "--session", "session-01"], undefined, () => undefined);
      expect(goal.mutating).toBe(true);
      expect(runs().filter((r) => r.argv).at(-1)).toMatchObject({ argv: ["session", "goal", "set", "--json", "--session", "session-01", "Ship the web page"], stdin: "" });
    } finally {
      await close();
    }
  });

  it("runs state-changing commands one at a time and reads alongside them", async () => {
    const { transport, close } = await serve({ STUB_DELAY: "250" });
    clearRuns();
    try {
      await Promise.all([transport.run(["relay", "enable"], undefined, () => undefined), transport.run(["relay", "disable"], undefined, () => undefined)]);
      const [firstStart, firstEnd, secondStart] = runs().map((r) => (r.start ?? r.end) as number);
      expect(secondStart).toBeGreaterThanOrEqual(firstEnd!);
      expect(firstStart).toBeLessThan(firstEnd!);
    } finally {
      await close();
    }
  });

  it("hands a bounded Costs read back as one document", async () => {
    const { transport, close } = await serve();
    try {
      const lines: string[] = [];
      const exit = await transport.run(["finops", "summary", "--query-stdin"], '{"period":"7d"}', (l) => lines.push(l));
      expect(exit.code).toBe(0);
      expect(lines.map((l) => JSON.parse(l))).toEqual([{ schema_version: 1, argv: ["finops", "summary", "--json", "--query-stdin"], stdin: '{"period":"7d"}' }]);
    } finally {
      await close();
    }
  });

  it("gives a bounded read the drain window after the CLI exits, not forever", async () => {
    const { transport, close } = await serve({ STUB_ORPHAN: "1" });
    clearRuns();
    try {
      const started = Date.now();
      await expect(transport.run(["timeline", "--session-ref", REF], undefined, () => undefined)).rejects.toThrow("invalid timeline response");
      // The orphan holds stdout for 6 s; the read gives up after the 2 s drain.
      expect(Date.now() - started).toBeLessThan(4500);
    } finally {
      const orphan = runs().find((r) => r.orphan)?.orphan as number | undefined;
      if (orphan) try { process.kill(orphan); } catch { /* gone */ }
      await close();
    }
  });

  it("fails a run whose output is not UTF-8, and strips CRs as Rust's lines() does", async () => {
    const bad = await serve({ STUB_RAW: Buffer.from([0x7b, 0xff, 0xfe, 0x7d, 0x0a]).toString("base64") });
    try {
      await expect(bad.transport.run(["doctor"], undefined, () => undefined)).rejects.toThrow("stream did not contain valid UTF-8");
    } finally {
      await bad.close();
    }
    // A line of only U+0085 is blank to Rust's str::trim (dropped); a line of only U+FEFF is not (forwarded).
    const crs = await serve({ STUB_RAW: Buffer.from('{"a":1}\r\r\n{"b":2}\r\n\r\n\u0085\n﻿\n{"c":3}\r').toString("base64") });
    try {
      const lines: string[] = [];
      await crs.transport.run(["doctor"], undefined, (l) => lines.push(l));
      expect(lines).toEqual(['{"a":1}', '{"b":2}', "﻿", '{"c":3}']);
    } finally {
      await crs.close();
    }
  });
});

describe("live web bridge: rule compilation is cancelled by its handle, as in the app", () => {
  it("keeps the stream open after a cancel, so the page gets the CLI's own last line and exit; no group signal after reap", async () => {
    const { transport, close } = await serve({ STUB_HANG: "1" });
    clearRuns();
    const kill = vi.spyOn(process, "kill");
    try {
      const controller = new AbortController();
      const lines: string[] = [];
      const exit = await transport.run(["rules", "compile", "--repo", "/workspace/openbox"], "{}", (l) => { lines.push(l); controller.abort(); }, controller.signal);
      expect(exit).toEqual({ code: 143, stderr: "" });
      expect(lines.map((l) => JSON.parse(l))).toEqual([
        { schema_version: 1, argv: ["rules", "compile", "--json", "--repo", "/workspace/openbox"], stdin: "{}" },
        { schema_version: 1, cancelled_by: "SIGTERM" },
      ]);
      expect(runs().some((r) => r.terminated)).toBe(true);
      // The 3 s escalation timer was cleared when the compiler exited: nothing signals its group afterwards.
      await wait(3300);
      expect(kill.mock.calls.filter(([, signal]) => signal === "SIGKILL")).toEqual([]);
    } finally {
      kill.mockRestore();
      await close();
    }
  });

  it("never starts a compilation cancelled before it starts", async () => {
    const { transport, close } = await serve({ STUB_HANG: "1" });
    clearRuns();
    try {
      const controller = new AbortController();
      controller.abort();
      await expect(transport.run(["rules", "compile", "--repo", "/workspace/openbox"], "{}", () => undefined, controller.signal)).resolves.toEqual({ code: 1, stderr: "Canceled" });
      expect(runs()).toEqual([]);
    } finally {
      await close();
    }
  });

  it("runs a handle once: a second claim is refused the moment the first is accepted", async () => {
    const { post, close } = await serve({ STUB_HANG: "1" });
    clearRuns();
    try {
      const { handle } = (await (await post("/compile/prepare", {})).json()) as { handle: string };
      const body = { args: ["rules", "compile", "--repo", "/workspace/openbox"], stdin: "{}", handle };
      const [first, second] = await Promise.all([post("/cli", body), post("/cli", body)]);
      expect([first.status, second.status].sort()).toEqual([200, 400]);
      const refused = first.status === 400 ? first : second;
      expect(((await refused.json()) as { error: string }).error).toBe("cancel handle is not available");
      await until("the compilation to start", started);
      expect((await post("/compile/cancel", { handle })).status).toBe(200);
      await until("the cancelled compilation to get SIGTERM", terminated);
      expect(runs().filter((r) => r.argv)).toHaveLength(1);
    } finally {
      await close();
    }
  });

  it("refuses a handle a minute old or older, as claim_compilation does", async () => {
    let clock = 1_000_000;
    const { post, close } = await serve({}, { now: () => clock });
    clearRuns();
    try {
      const { handle } = (await (await post("/compile/prepare", {})).json()) as { handle: string };
      clock += 60_000;
      const res = await post("/cli", { args: ["rules", "compile", "--repo", "/workspace/openbox"], stdin: "{}", handle });
      expect(res.status).toBe(400);
      expect(((await res.json()) as { error: string }).error).toBe("cancel handle is not available");
      expect(runs()).toEqual([]);
    } finally {
      await close();
    }
  });

  it("keeps compiling when the page closes or reloads: only the cancel route stops it", async () => {
    const { post, base, close } = await serve({ STUB_HANG: "1" });
    clearRuns();
    try {
      const { handle } = (await (await post("/compile/prepare", {})).json()) as { handle: string };
      const tab = new AbortController();
      const res = await fetch(`${base}/__openbox/cli`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ args: ["rules", "compile", "--repo", "/workspace/openbox"], stdin: "{}", handle }), signal: tab.signal });
      expect(res.status).toBe(200);
      await until("the compilation to start", started);
      tab.abort();
      await wait(800);
      expect(runs().some((r) => r.terminated)).toBe(false);
      expect((await post("/compile/cancel", { handle })).status).toBe(200);
      expect(await until("the cancelled compilation to get SIGTERM", terminated)).toBe(true);
    } finally {
      await close();
    }
  });

  it("stops an agent sign-in when its page closes, as the app does when its window closes", async () => {
    const { post, base, close } = await serve({ STUB_HOLD: "1" });
    clearRuns();
    try {
      const { handle } = (await (await post("/compile/prepare", {})).json()) as { handle: string };
      const tab = new AbortController();
      const res = await fetch(`${base}/__openbox/cli`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ args: ["lms", "login", "--provider", "codex"], stdin: null, handle }), signal: tab.signal });
      expect(res.status).toBe(200);
      await until("the sign-in to be ready for a signal", () => runs().some((r) => r.ready));
      // The stub logs its argv only once its stdin ends: a sign-in holds stdin open while the page is there.
      await wait(500);
      expect(runs().some((r) => r.argv)).toBe(false);
      tab.abort();
      // Closing the page stops it: its stdin closes and its group gets SIGTERM.
      expect(await until("the sign-in to get SIGTERM", terminated, 3000)).toBe(true);
    } finally {
      await close();
    }
  });

  it("leaves a handle unclaimed when no CLI is installed, so attempts use up no compile slot", async () => {
    const server: Server = createServer();
    await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
    const port = (server.address() as AddressInfo).port;
    // No OPENBOX_BIN, and the scratch home has no ~/.local/bin/openbox.
    const bridge = createLiveBridge({ port, env: { PATH: process.env.PATH ?? "" }, home: dir, log: () => undefined });
    server.on("request", (req, res) => bridge.middleware(req, res, () => { res.statusCode = 404; res.end(); }));
    const post = (path: string, body: unknown) => fetch(`http://127.0.0.1:${port}/__openbox${path}`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });
    try {
      expect(bridge.binary).toBeNull();
      const { handle } = (await (await post("/compile/prepare", {})).json()) as { handle: string };
      const body = { args: ["rules", "compile", "--repo", "/workspace/openbox"], stdin: "{}", handle };
      // Both attempts get the missing-CLI answer: the first did not claim the handle.
      expect((await post("/cli", body)).status).toBe(503);
      expect((await post("/cli", body)).status).toBe(503);
    } finally {
      await bridge.close();
      server.closeAllConnections();
      await new Promise<void>((resolve) => server.close(() => resolve()));
    }
  });

  it("refuses an unknown or reused handle, and caps prepared compilations", async () => {
    const { post, close } = await serve();
    try {
      expect((await post("/cli", { args: ["rules", "compile", "--repo", "/workspace/openbox"], stdin: "{}", handle: "nope" })).status).toBe(400);
      expect((await post("/compile/cancel", { handle: "nope" })).status).toBe(404);
      const handles = await Promise.all(Array.from({ length: 8 }, () => post("/compile/prepare", {}).then((r) => r.status)));
      expect(handles).toEqual(Array(8).fill(200));
      expect((await post("/compile/prepare", {})).status).toBe(503);
    } finally {
      await close();
    }
  });
});

describe("live web bridge: refuses what the Rust bridge refuses, before any process starts", () => {
  it.each([
    [["admin-apply", "--plan", "/tmp/p.json"], undefined, "is not a command this app runs"],
    [["session", "publish"], undefined, "is not a command this app runs"],
    [["status", "--json"], undefined, "does not take --json"],
    [["session", "goal", "set"], undefined, "takes exactly one non-empty text"],
    [["session", "goal", "set", "\u0085"], undefined, "takes exactly one non-empty text"],
    [["timeline", "--session-ref", "nope"], undefined, "invalid timeline arguments"],
    [["timeline", "--session-ref", REF, "--query-stdin"], `{"text":"${"a".repeat(8 << 10)}"}`, "too large"],
    [["timeline", "--session-ref", REF, "--query-stdin"], '{"text":"\\ud800"}', "not one JSON object"],
    [["finops", "summary", "--query-stdin"], `{"t":"${"a".repeat(64 * 1024)}"}`, "invalid costs request"],
    [["finops", "status"], "{}", "invalid costs request"],
    [["rules", "compile", "--repo", "/workspace/openbox"], `{"t":"${"a".repeat(256 * 1024)}"}`, "compilation input too large"],
  ])("refuses %j", async (args, stdin, reason) => {
    const { transport, close } = await serve();
    clearRuns();
    try {
      await expect(transport.run(args, stdin, () => undefined)).rejects.toThrow(reason);
      expect(runs()).toEqual([]);
    } finally {
      await close();
    }
  });

  // Every desktop-only verb, bare and with all its switches (its required valued flags filled in): any flags.
  const desktopOnly = commands.filter((c) => DESKTOP_ONLY_VERBS.has(c.path.join(" "))).flatMap((c) => {
    const required = c.required.flatMap((name) => (c.flags.find((f) => f.name === name)?.kind === "switch" ? [name] : [name, "/tmp/plan.json"]));
    const switches = c.flags.filter((f) => f.kind === "switch").map((f) => f.name);
    return [[...c.path, ...required], [...c.path, ...required, ...switches.filter((s) => !required.includes(s))]];
  });

  it("refuses the uninstall steps only the signed app can finish, with any flags", async () => {
    const refused = [...desktopOnly, ["uninstall"], ["uninstall", "--desktop", "--json"]];
    expect(new Set(refused.map(args => args[0]))).toEqual(DESKTOP_ONLY_VERBS);
    const { transport, close } = await serve();
    clearRuns();
    try {
      for (const args of refused) await expect(transport.run(args, undefined, () => undefined), args.join(" ")).rejects.toThrow(desktopOnlyRefusal(args[0]!));
      expect(runs()).toEqual([]);
    } finally {
      await close();
    }
  });

  it("refuses args or stdin that are not text, rather than coercing them", async () => {
    const { post, close } = await serve();
    clearRuns();
    try {
      for (const body of [{ args: ["status", 1] }, { args: "status" }, { args: ["status"], stdin: 5 }, { args: ["status"], stdin: { a: 1 } }, { args: ["status"], stdin: "\ud800" }, { args: ["session", "goal", "set", "a\udc00"] }]) {
        expect((await post("/cli", body)).status, JSON.stringify(body)).toBe(400);
      }
      expect((await post("/store", { args: ["session", 2] })).status).toBe(400);
      expect(runs()).toEqual([]);
    } finally {
      await close();
    }
  });
});

describe("live web bridge: answers only this Mac, on 127.0.0.1", () => {
  it("refuses a foreign Host and a foreign Origin, and serves its own", async () => {
    const { port, close } = await serve();
    clearRuns();
    try {
      const json = { "content-type": "application/json" };
      const body = JSON.stringify({ args: ["relay", "enable"], stdin: null });
      expect((await raw(port, "/__openbox/info", { host: `evil.example:${port}` })).status).toBe(403);
      expect((await raw(port, "/__openbox/info", { host: "127.0.0.1:1" })).status).toBe(403);
      expect((await raw(port, "/__openbox/cli", { ...json, host: `attacker.test:${port}` }, body)).status).toBe(403);
      expect((await raw(port, "/__openbox/cli", { ...json, host: `127.0.0.1:${port}`, origin: "https://evil.example" }, body)).status).toBe(403);
      expect((await raw(port, "/__openbox/cli", { ...json, host: `127.0.0.1:${port}`, origin: "null" }, body)).status).toBe(403);
      // Assets are guarded too, so a rebound DNS name cannot read the page either.
      expect((await raw(port, "/web.html", { host: `rebound.example:${port}` })).status).toBe(403);
      expect(runs()).toEqual([]);

      // No site may frame the page: every answer forbids it, refusals and unknown routes included.
      for (const answer of [
        await raw(port, "/__openbox/info", { host: `127.0.0.1:${port}` }),
        await raw(port, "/__openbox/info", { host: `evil.example:${port}` }),
        await raw(port, "/__openbox/nope", { host: `127.0.0.1:${port}` }),
        await raw(port, "/web.html", { host: `127.0.0.1:${port}` }),
      ]) {
        expect(answer.headers["x-frame-options"]).toBe("DENY");
        expect(answer.headers["content-security-policy"]).toBe("frame-ancestors 'none'");
      }

      const own = await raw(port, "/__openbox/info", { host: `localhost:${port}`, origin: `http://localhost:${port}` });
      expect(own.status).toBe(200);
      expect(JSON.parse(own.text)).toEqual({ bin: stub, source: "OPENBOX_BIN" });
      // A form post (not JSON) is not a bridge call.
      expect((await raw(port, "/__openbox/cli", { host: `127.0.0.1:${port}`, "content-type": "text/plain" }, body)).status).toBe(404);
    } finally {
      await close();
    }
  });

  it("refuses a client that is not this Mac, whatever Host it sends", () => {
    const guard = hostGuard(1430);
    const answer = (remoteAddress: string) => {
      const res = { status: 0, setHeader() { return this; }, writeHead(status: number) { this.status = status; return this; }, end() { return this; } };
      let passed = false;
      guard({ socket: { remoteAddress }, headers: { host: "127.0.0.1:1430" } } as unknown as IncomingMessage, res as unknown as ServerResponse, () => { passed = true; });
      return passed ? "passed" : res.status;
    };
    expect(answer("192.168.1.5")).toBe(403);
    expect(answer("::ffff:192.168.1.5")).toBe(403);
    expect(answer("10.0.0.2")).toBe(403);
    expect(answer("127.0.0.1")).toBe("passed");
    expect(answer("::1")).toBe("passed");
    expect(answer("::ffff:127.0.0.1")).toBe("passed");
  });

  it("is not mounted at all on a dev server that listens beyond loopback (npm run web -- --host)", () => {
    expect(bridgeHostRefusal(true)).toContain("live bridge is off");
    expect(bridgeHostRefusal("0.0.0.0")).toContain("live bridge is off");
    expect(bridgeHostRefusal("192.168.1.5")).toContain("live bridge is off");
    // The guard answers only 127.0.0.1 and localhost, so an IPv6-only server is not mounted either.
    expect(bridgeHostRefusal("::1")).toContain("live bridge is off");
    expect(bridgeHostRefusal("127.0.0.1")).toBeNull();
    expect(bridgeHostRefusal("localhost")).toBeNull();
    expect(bridgeHostRefusal(undefined)).toBeNull();

    type Mw = (req: unknown, res: unknown, next: () => void) => void;
    const mount = (host: string | boolean) => {
      const used: Mw[] = [];
      const warnings: string[] = [];
      const proc = new EventEmitter() as EventEmitter & { exit: () => void };
      proc.exit = vi.fn();
      const plugin = liveBridge({ proc }) as unknown as { configureServer: (server: unknown) => void; closeBundle: () => Promise<void> };
      plugin.configureServer({ config: { server: { host }, logger: { warn: (m: string) => warnings.push(m) } }, middlewares: { use: (m: Mw) => used.push(m) }, close: async () => undefined });
      // What the first middleware does with a bridge request from this Mac.
      const headers: Record<string, string> = {};
      let passed = false;
      const res = { setHeader: (k: string, v: string) => { headers[k] = v; }, writeHead: () => res, end: () => res };
      used[0]!({ url: "/__openbox/info", method: "GET", socket: { remoteAddress: "127.0.0.1" }, headers: { host: "127.0.0.1:1430" } }, res, () => { passed = true; });
      return { used: used.length, warnings, passed, headers, proc, plugin };
    };
    // Frame headers and the page's address rewrite only: no bridge, no /__openbox routes, no signal
    // handlers, and the terminal says why.
    const exposed = mount(true);
    expect(exposed.used).toBe(2);
    expect(exposed.passed).toBe(true);
    expect(exposed.headers["X-Frame-Options"]).toBe("DENY");
    expect(exposed.warnings[0]).toContain("live bridge is off");
    expect(exposed.proc.listenerCount("SIGINT")).toBe(0);
    const loopback = mount("127.0.0.1");
    expect(loopback.used).toBe(2);
    expect(loopback.passed).toBe(false);
    expect(loopback.warnings).toEqual([]);
    // Ctrl-C, SIGTERM and SIGHUP go through the bridges' own close: one set of handlers per process,
    // kept for its life, so a repeated Ctrl-C always finds them.
    const signals = ["SIGINT", "SIGTERM", "SIGHUP"];
    expect(signals.map((s) => loopback.proc.listenerCount(s))).toEqual([1, 1, 1]);
    return loopback.plugin.closeBundle().then(() => {
      expect(signals.map((s) => loopback.proc.listenerCount(s))).toEqual([1, 1, 1]);
    });
  });
});

describe("live web bridge: closing waits for a change, as quitting the app does", () => {
  it("stops reads, lets a running change finish, and refuses new commands", async () => {
    const { transport, post, bridge, close } = await serve({ STUB_DELAY: "700" });
    clearRuns();
    try {
      const change = transport.run(["relay", "enable"], undefined, () => undefined);
      const read = transport.run(["doctor"], undefined, () => undefined);
      await until("the change and the read to start", () => runs().filter((r) => r.argv).length === 2);
      const closed = bridge.close();
      expect((await post("/cli", { args: ["version"] })).status).toBe(503);
      expect(await closed).toEqual({ stoppedReadOnly: 1, waitedForChange: true, terminatedChange: false });
      await expect(change).resolves.toMatchObject({ code: 0, mutating: true });
      await expect(read).resolves.toMatchObject({ code: -1 });
    } finally {
      await close();
    }
  });

  it("on Ctrl-C (SIGINT) waits for a running change, then closes the server and exits 130; SIGTERM exits 143", async () => {
    const { transport, bridge, close } = await serve({ STUB_DELAY: "900" });
    clearRuns();
    const order: string[] = [];
    let exitedAt = 0;
    const proc = Object.assign(new EventEmitter(), { exit: vi.fn((code: number) => { exitedAt = Date.now(); order.push(`exit ${code}`); }) });
    try {
      const change = transport.run(["relay", "enable"], undefined, () => undefined);
      await until("the change to start", started);
      shutdownOnSignals(() => bridge.close(), async () => { order.push("server closed"); }, proc);
      proc.emit("SIGINT");
      await wait(300);
      expect(proc.exit).not.toHaveBeenCalled();
      await expect(change).resolves.toMatchObject({ code: 0, mutating: true });
      await until("SIGINT to exit the process", () => proc.exit.mock.calls.length > 0);
      expect(order).toEqual(["server closed", "exit 130"]);
      // The change ran to its own end (the stub logged it) before the process exited.
      const changeEnded = runs().find((r) => r.end)?.end as number;
      expect(changeEnded).toBeGreaterThan(0);
      expect(exitedAt).toBeGreaterThanOrEqual(changeEnded);
    } finally {
      await close();
    }
    const quiet = Object.assign(new EventEmitter(), { exit: vi.fn() });
    shutdownOnSignals(async () => undefined, async () => undefined, quiet);
    quiet.emit("SIGTERM");
    await until("SIGTERM to exit the process", () => quiet.exit.mock.calls.length > 0);
    expect(quiet.exit).toHaveBeenCalledWith(143);
  });

  it("on Ctrl-C during a restart, waits for the old bridge's change, not just the new idle bridge", async () => {
    // A restart: Vite builds the new server (a second copy of the plugin) before it closes the old one,
    // whose bridge is still waiting for a running change.
    const old = await serve({ STUB_DELAY: "1200" });
    const idle = await serve();
    clearRuns();
    let exitedAt = 0;
    const proc = Object.assign(new EventEmitter(), { exit: vi.fn(() => { exitedAt = Date.now(); }) });
    const closedServers: string[] = [];
    const fakeServer = (name: string) => ({
      config: { server: { host: "127.0.0.1" }, logger: { warn: () => undefined } },
      middlewares: { use: () => undefined },
      close: async () => { closedServers.push(name); },
    });
    type TestPlugin = { configureServer: (server: unknown) => void; closeBundle: () => Promise<void> };
    try {
      const change = old.transport.run(["relay", "enable"], undefined, () => undefined);
      await until("the change to start", started);
      const first = liveBridge({ proc, createBridge: () => old.bridge }) as unknown as TestPlugin;
      first.configureServer(fakeServer("old"));
      const second = liveBridge({ proc, createBridge: () => idle.bridge }) as unknown as TestPlugin;
      second.configureServer(fakeServer("new"));
      // One set of handlers for the process, however many copies of the plugin.
      expect(proc.listenerCount("SIGINT")).toBe(1);
      const restart = first.closeBundle();
      proc.emit("SIGINT");
      await wait(300);
      expect(proc.exit).not.toHaveBeenCalled();
      await expect(change).resolves.toMatchObject({ code: 0, mutating: true });
      await until("SIGINT to exit the process", () => proc.exit.mock.calls.length > 0);
      expect(proc.exit).toHaveBeenCalledWith(130);
      const changeEnded = runs().find((r) => r.end)?.end as number;
      expect(exitedAt).toBeGreaterThanOrEqual(changeEnded);
      expect(closedServers).toContain("new");
      await restart;
    } finally {
      await old.close();
      await idle.close();
    }
  });

  it("sends SIGTERM to a change that outlives the grace period", async () => {
    const { transport, bridge, close } = await serve({ STUB_DELAY: "5000" }, { closeGraceMs: 300 });
    clearRuns();
    try {
      const change = transport.run(["relay", "enable"], undefined, () => undefined);
      await until("the change to start", started);
      expect(await bridge.close()).toEqual({ stoppedReadOnly: 0, waitedForChange: true, terminatedChange: true });
      await expect(change).resolves.toMatchObject({ code: -1 });
    } finally {
      await close();
    }
  });
});

describe("live web bridge: the CLI the desktop runs", () => {
  it("resolves OPENBOX_BIN, then ~/.local/bin/openbox, and never PATH", () => {
    const home = mkdtempSync(join(tmpdir(), "openbox-web-home-"));
    const pathDir = mkdtempSync(join(tmpdir(), "openbox-web-path-"));
    try {
      writeFileSync(join(pathDir, "openbox"), STUB);
      chmodSync(join(pathDir, "openbox"), 0o755);
      expect(resolveBinary({ OPENBOX_BIN: "/opt/custom/openbox", PATH: pathDir }, home)).toEqual({ path: "/opt/custom/openbox", source: "OPENBOX_BIN" });
      // An openbox on PATH is not the app's CLI, so it is not run.
      expect(resolveBinary({ PATH: pathDir }, home)).toBeNull();
      const stable = join(home, ".local", "bin");
      mkdirSync(stable, { recursive: true });
      writeFileSync(join(stable, "openbox"), STUB);
      chmodSync(join(stable, "openbox"), 0o755);
      expect(resolveBinary({ PATH: pathDir }, home)).toEqual({ path: join(stable, "openbox"), source: "~/.local/bin/openbox" });
    } finally {
      rmSync(home, { recursive: true, force: true });
      rmSync(pathDir, { recursive: true, force: true });
    }
  });
});

describe("live web bridge: direct store reads, as store.rs reads them", () => {
  it("answers a cached read from v1_doc, byte for byte, and falls back otherwise", async () => {
    const home = mkdtempSync(join(tmpdir(), "openbox-web-store-"));
    const { DatabaseSync } = await import("node:sqlite");
    mkdirSync(join(home, "store"), { recursive: true });
    const db = new DatabaseSync(join(home, "store", "openbox.db"));
    const body = `${JSON.stringify({ schema_version: 1, sessions: [], page: { number: 1, size: 10, total: 0, pages: 0 } })}\n`;
    const heartbeatNs = BigInt(Date.now()) * 1_000_000n;
    db.exec("CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT); CREATE TABLE v1_state (read_contract TEXT, heartbeat_at INTEGER); CREATE TABLE v1_doc (kind TEXT, key TEXT, json BLOB)");
    db.prepare("INSERT INTO meta VALUES ('read_contract', '1')").run();
    db.prepare("INSERT INTO v1_state VALUES ('1', ?)").run(heartbeatNs);
    db.prepare("INSERT INTO v1_doc VALUES ('session_list', ?, ?)").run("session\0list", Buffer.concat([Buffer.from([1]), zstdCompressSync(Buffer.from(body))]));
    db.close();
    const { post, close } = await serve({ OPENBOX_HOME: home });
    const read = async (args: string[], stdin: string | null = null) => (await post("/store", { args, stdin })).json();
    try {
      expect(await read(["session", "list", "--no-ingest"])).toEqual({ kind: "document", body, heartbeat_at_ms: Number(heartbeatNs / 1_000_000n), heartbeat_old: false });
      expect(await read(["session", "list", "--all"])).toEqual({ kind: "fallback", reason: "no_document" });
      expect(await read(["status", "--summary"])).toEqual({ kind: "fallback", reason: "not_cached" });
    } finally {
      await close();
      rmSync(home, { recursive: true, force: true });
    }
    const missing = await serve({ OPENBOX_HOME: join(dir, "no-such-home") });
    try {
      expect(await (await missing.post("/store", { args: ["session", "list"], stdin: null })).json()).toEqual({ kind: "fallback", reason: "store_missing" });
    } finally {
      await missing.close();
    }
  });
});
