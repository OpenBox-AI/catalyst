// The live web bridge: what the desktop's Rust side does for the page (src-tauri/src/cli.rs, argv.rs,
// store.rs, compilation.rs), as Vite middleware for `npm run web`. It answers only loopback clients
// addressing this server, refuses any argv or stdin the Rust bridge refuses, runs the same CLI binary the
// app runs, streams each stdout line back as it arrives (NDJSON), and writes what the desktop writes,
// except the uninstall steps only the signed app can finish. Node only; never imported by the page.
import { spawn, type ChildProcess } from "node:child_process";
import { randomUUID } from "node:crypto";
import { accessSync, constants as fs } from "node:fs";
import type { IncomingMessage, ServerResponse } from "node:http";
import { homedir } from "node:os";
import { join } from "node:path";
import { cancellable, finopsInputRefusal, holdsStdin, inputRefusal, QUERY_DOCUMENT_CAP, rustBlank, validateArgv, wellFormed, type LiveCommand } from "./argv";
import { createStoreReader, storePathFor, TIMELINE_DOCUMENT_CAP } from "./store";

/** Where the page reaches the bridge; `client.ts` uses the same prefix. */
export const API = "/__openbox";
/** stderr kept for the error view, from its end (`STDERR_CAP`). */
const STDERR_CAP = 64 * 1024;
/** Output still read after the CLI exits, in case something it started holds the pipe (`DRAIN`). */
const DRAIN_MS = 2_000;
/** A FinOps read that takes longer is stopped (`supervise_timeline`'s bound). */
const FINOPS_DEADLINE_MS = 30_000;
/** `run_cancellable`'s input cap. */
const COMPILE_INPUT_CAP = 256 * 1024;
/** How long a cancelled compilation gets after SIGTERM before its group is killed. */
const COMPILE_CLEANUP_MS = 3_000;
/** Prepared compilations at once, and how long an unstarted one is kept (`prepare_compilation`). */
const COMPILE_HANDLES = 8;
const COMPILE_HANDLE_TTL_MS = 60_000;
/** How long closing waits for a running change before SIGTERM, and again after it (quitting the app). */
const CLOSE_GRACE_MS = 60_000;
/** The largest request body: the compile cap plus room for JSON escaping. */
const BODY_CAP = 2 * COMPILE_INPUT_CAP + 64 * 1024;
/** Clients the bridge answers: this Mac only. */
const LOOPBACK = new Set(["127.0.0.1", "::1", "::ffff:127.0.0.1"]);
/**
 * The uninstall steps. The CLI's purge deletes the OpenBox home folder, and only the signed app can then
 * finish (the administrator step, removing the installed CLI), so from a browser it would leave a
 * half-uninstalled Mac. The page shows the browser stand-in instead (`client.ts`); the bridge refuses too.
 */
export const DESKTOP_ONLY_VERBS = new Set(["uninstall", "admin-finalize"]);
export const desktopOnlyRefusal = (verb: string) => `\`openbox ${verb}\` runs only in the OpenBox app; the web page changed nothing`;

export type Middleware = (req: IncomingMessage, res: ServerResponse, next: () => void) => void;

/** The CLI binary the bridge runs and how it was chosen. */
export interface ResolvedBinary { path: string; source: "OPENBOX_BIN" | "~/.local/bin/openbox" }

const executable = (path: string) => {
  try { accessSync(path, fs.X_OK); return true; } catch { return false; }
};

/** `OPENBOX_BIN` (an explicit override), else the app's own CLI path (`install::cli_path`): ~/.local/bin/openbox. */
export function resolveBinary(env: NodeJS.ProcessEnv = process.env, home: string = homedir()): ResolvedBinary | null {
  if (env.OPENBOX_BIN) return { path: env.OPENBOX_BIN, source: "OPENBOX_BIN" };
  const stable = join(home, ".local", "bin", "openbox");
  return home && executable(stable) ? { path: stable, source: "~/.local/bin/openbox" } : null;
}

/**
 * Why the bridge must not be mounted on a dev server listening on `host`, or null for a loopback one. A
 * server reachable from the network (`npm run web -- --host`) would run this Mac's CLI for anyone on it.
 */
export function bridgeHostRefusal(host: string | boolean | undefined): string | null {
  // The guard answers only 127.0.0.1 and localhost, so an IPv6-only server (::1) would be a bridge that
  // refuses every request: it is not mounted either.
  if (host === undefined || host === "127.0.0.1" || host === "localhost") return null;
  return `the dev server listens on ${host === true ? "every network address" : String(host)}, so the live bridge is off: it runs only on 127.0.0.1 (drop --host to use live data)`;
}

/**
 * Refuses a request not from this Mac or not addressed to this server: the client must be a loopback
 * address, its Host 127.0.0.1 or localhost on `port`, and an Origin, when the browser sends one, this
 * page's own. Guards every route, the page's assets included, so another machine, another site or a
 * rebound DNS name cannot drive the CLI.
 */
export function hostGuard(port: number): Middleware {
  const hosts = new Set([`127.0.0.1:${port}`, `localhost:${port}`]);
  const origins = new Set([...hosts].map((h) => `http://${h}`));
  return (req, res, next) => {
    denyFraming(res);
    const host = req.headers.host;
    const origin = req.headers.origin;
    if (!LOOPBACK.has(req.socket.remoteAddress ?? "")) return reject(res, 403, "This server only accepts requests from this computer");
    if (!host || !hosts.has(host.toLowerCase())) return reject(res, 403, "This server answers only http://127.0.0.1:" + port);
    if (origin !== undefined && !origins.has(origin.toLowerCase())) return reject(res, 403, "Requests from another origin are refused");
    next();
  };
}

/**
 * No other site may show this page in a frame: overlaid on a page the developer visits, the live page
 * could be clicked into real changes (the signed app cannot be framed at all).
 */
function denyFraming(res: ServerResponse) {
  res.setHeader("X-Frame-Options", "DENY");
  res.setHeader("Content-Security-Policy", "frame-ancestors 'none'");
}

/** The frame headers alone, for a dev server whose bridge is off (it still serves the page). */
export const frameDenial: Middleware = (_req, res, next) => {
  denyFraming(res);
  next();
};

function reject(res: ServerResponse, status: number, error: string) {
  res.writeHead(status, { "content-type": "application/json", "cache-control": "no-store" });
  res.end(JSON.stringify({ error }));
}

function readBody(req: IncomingMessage): Promise<Record<string, unknown>> {
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    let size = 0;
    req.on("data", (chunk: Buffer) => {
      size += chunk.length;
      if (size > BODY_CAP) {
        reject(new Error("request too large"));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => {
      try {
        const body: unknown = JSON.parse(Buffer.concat(chunks).toString("utf8"));
        if (typeof body !== "object" || body === null || Array.isArray(body)) throw new Error();
        resolve(body as Record<string, unknown>);
      } catch {
        reject(new Error("request is not a JSON object"));
      }
    });
    req.on("error", reject);
  });
}

/** `stdin` as Tauri deserializes `Option<String>`: absent or null is none; anything but text is refused. */
function stdinOf(body: Record<string, unknown>): string | null | { refusal: string } {
  const stdin = body.stdin;
  if (stdin === undefined || stdin === null) return null;
  if (typeof stdin !== "string" || !wellFormed(stdin)) return { refusal: "stdin must be text or null" };
  return stdin;
}

const alive = (child: ChildProcess) => child.exitCode === null && child.signalCode === null;

/**
 * Signals a child's whole process group (each child runs in its own, as the app runs them), only while
 * its leader is unreaped: once Node has reaped it the id may belong to someone else. Descendants still
 * running after their leader exits are therefore not cleaned up here, unlike the Rust runner.
 */
function signalGroup(child: ChildProcess, signal: NodeJS.Signals) {
  if (child.pid === undefined || !alive(child)) return;
  try { process.kill(-child.pid, signal); } catch { /* already gone */ }
}

/** Keeps the last STDERR_CAP bytes of a stream as text. */
function tail(stream: NodeJS.ReadableStream | null): Promise<string> {
  return new Promise((resolve) => {
    if (!stream) return resolve("");
    let kept = Buffer.alloc(0);
    stream.on("data", (chunk: Buffer) => {
      kept = Buffer.concat([kept, chunk]);
      if (kept.length > STDERR_CAP) kept = kept.subarray(kept.length - STDERR_CAP);
    });
    stream.on("end", () => resolve(kept.toString("utf8")));
    stream.on("error", () => resolve(kept.toString("utf8")));
  });
}

class RunError extends Error {}
const NOT_UTF8 = "talking to the OpenBox CLI failed: stream did not contain valid UTF-8";

/**
 * `forward_lines`: each non-blank stdout line as it arrives, as Rust's `lines()` then one more CR strip
 * gives it; output that is not UTF-8 fails the run, as it does in the app.
 */
function forwardLines(stream: NodeJS.ReadableStream, onLine: (line: string) => void): Promise<void> {
  return new Promise((resolve, reject) => {
    const decoder = new TextDecoder("utf-8", { fatal: true });
    let pending = "";
    let failed = false;
    // Blank as Rust's `str::trim` sees it, so the same lines are dropped as in the app.
    const emit = (line: string) => {
      if (!rustBlank(line)) onLine(line);
    };
    const strip = (line: string) => (line.endsWith("\r") ? line.slice(0, -1) : line);
    stream.on("data", (chunk: Buffer) => {
      if (failed) return;
      let text: string;
      try { text = decoder.decode(chunk, { stream: true }); } catch { failed = true; return reject(new RunError(NOT_UTF8)); }
      const parts = (pending + text).split("\n");
      pending = parts.pop() ?? "";
      // `lines()` drops "\n" or "\r\n"; `forward_lines` then strips one more "\r".
      for (const part of parts) emit(strip(strip(part)));
    });
    stream.on("end", () => {
      if (failed) return;
      try { pending += decoder.decode(); } catch { return reject(new RunError(NOT_UTF8)); }
      if (pending !== "") emit(strip(pending));
      resolve();
    });
    stream.on("error", (e) => reject(new RunError(`talking to the OpenBox CLI failed: ${e.message}`)));
  });
}

/** `forward_timeline`: the one bounded JSON document a timeline or FinOps read prints. */
function boundedDocument(stream: NodeJS.ReadableStream): Promise<string> {
  return new Promise((resolve, reject) => {
    let bytes = Buffer.alloc(0);
    stream.on("data", (chunk: Buffer) => {
      if (bytes.length + chunk.length > TIMELINE_DOCUMENT_CAP + 2) return reject(new RunError("response_too_large"));
      bytes = Buffer.concat([bytes, chunk]);
      const last = bytes[bytes.length - 1];
      if (bytes.length > TIMELINE_DOCUMENT_CAP && last !== 0x0a && last !== 0x0d) reject(new RunError("response_too_large"));
    });
    stream.on("end", () => {
      let end = bytes.length;
      if (bytes[end - 1] === 0x0a) {
        end--;
        if (bytes[end - 1] === 0x0d) end--;
      }
      if (end > TIMELINE_DOCUMENT_CAP) return reject(new RunError("response_too_large"));
      let text: string;
      try { text = new TextDecoder("utf-8", { fatal: true }).decode(bytes.subarray(0, end)); } catch { return reject(new RunError("invalid timeline response")); }
      let doc: unknown;
      try { doc = JSON.parse(text); } catch { return reject(new RunError("invalid timeline response")); }
      if (typeof doc !== "object" || doc === null || Array.isArray(doc) || /[\r\n]/.test(text)) return reject(new RunError("invalid timeline response"));
      resolve(text);
    });
    stream.on("error", (e) => reject(new RunError(`talking to the OpenBox CLI failed: ${e.message}`)));
  });
}

const sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms).unref());
/** Rejects with `error` after `ms`; `clear` stops it. */
function deadline(ms: number, error: string) {
  let timer: NodeJS.Timeout | undefined;
  const expired = new Promise<never>((_, fail) => { timer = setTimeout(() => fail(new RunError(error)), ms); });
  expired.catch(() => undefined);
  return { expired, clear: () => clearTimeout(timer) };
}

/** The streamed reply: one JSON message per line, as `RunnerMessage` crosses the Tauri channel. */
export type BridgeMessage =
  | { kind: "line"; line: string }
  | { kind: "exit"; code: number; stderr: string; mutating: boolean }
  | { kind: "error"; message: string };

/** A prepared rule compilation: the page cancels it by its handle, and keeps reading its output. */
interface Compilation { created: number; started: boolean; cancelled: boolean; onCancel?: () => void; cancelledEarly: Promise<void>; resolveCancel: () => void }

export interface LiveBridgeOptions {
  /** The port the page is served on, for the Host and Origin checks. */
  port: number;
  /** Overrides binary resolution (tests pass a stub through OPENBOX_BIN in `env`). */
  env?: NodeJS.ProcessEnv;
  home?: string;
  log?: (message: string) => void;
  /** How long closing waits for a running change (tests shorten it). */
  closeGraceMs?: number;
  /** The clock compile handles age by (tests move it). */
  now?: () => number;
}

/** The bridge's routes under `/__openbox`, behind `hostGuard`. */
export function createLiveBridge({ port, env = process.env, home = homedir(), log = (m) => console.info(m), closeGraceMs = CLOSE_GRACE_MS, now = Date.now }: LiveBridgeOptions) {
  const binary = resolveBinary(env, home);
  log(binary ? `[openbox web] live CLI: ${binary.path} (from ${binary.source})` : "[openbox web] no openbox CLI found: install it to ~/.local/bin/openbox or set OPENBOX_BIN");
  const store = createStoreReader(storePathFor(env, home));
  const guard = hostGuard(port);
  const children = new Map<ChildProcess, { mutating: boolean }>();
  const compilations = new Map<string, Compilation>();
  let closing = false;
  let closed: Promise<ShutdownReport> | undefined;
  /** State-changing commands run one at a time (`Runner::mutate`). */
  let turn: Promise<void> = Promise.resolve();
  /** Runs `work` in the change queue when `mutating`; gives up waiting (keeping the queue's order) once `abandon` settles. */
  const exclusive = async <T>(mutating: boolean, work: () => Promise<T>, abandon?: Promise<void>): Promise<T | undefined> => {
    if (!mutating) return work();
    const previous = turn;
    let release!: () => void;
    turn = new Promise((r) => { release = r; });
    const waited = await Promise.race([previous.then(() => true), abandon?.then(() => false) ?? new Promise<boolean>(() => undefined)]);
    if (!waited) {
      void previous.then(release);
      return undefined;
    }
    try { return await work(); } finally { release(); }
  };

  function start(cmd: LiveCommand, stdin: string | null): Promise<ChildProcess> {
    // A held stdin (`holdsStdin`) stays open until the run ends or is cancelled.
    const hold = holdsStdin(cmd);
    return new Promise((resolve, reject) => {
      const child = spawn(binary!.path, cmd.argv, { stdio: [stdin === null && !hold ? "ignore" : "pipe", "pipe", "pipe"], detached: true, env });
      child.once("spawn", () => {
        children.set(child, { mutating: cmd.mutating });
        child.once("exit", () => children.delete(child));
        if (hold) child.stdin?.on("error", () => undefined);
        else if (stdin !== null && child.stdin) {
          // A CLI that exits before reading its input reports that itself.
          child.stdin.on("error", () => undefined);
          child.stdin.end(stdin);
        }
        resolve(child);
      });
      child.once("error", (e) => reject(new RunError(`could not start the OpenBox CLI: ${e.message}`)));
    });
  }

  const exited = (child: ChildProcess) => new Promise<number>((resolve) => {
    if (!alive(child)) return resolve(child.exitCode ?? -1);
    child.once("exit", (code) => resolve(code ?? -1));
  });

  const cancelledExit = (cmd: LiveCommand): BridgeMessage => ({ kind: "exit", code: 1, stderr: "Canceled", mutating: cmd.mutating });

  /** Runs one validated command and reports each line, then the exit, through `send`. */
  async function run(cmd: LiveCommand, stdin: string | null, send: (m: BridgeMessage) => void, gone: AbortSignal, compilation?: Compilation) {
    const verb = cmd.argv[0];
    const bounded = verb === "finops" || verb === "timeline";
    // A compilation cancelled before it starts, or while it waits for its turn, never starts (`compile_owned`).
    if (compilation?.cancelled) return send(cancelledExit(cmd));
    const finished = await exclusive(cmd.mutating, async () => {
      if (compilation?.cancelled) {
        send(cancelledExit(cmd));
        return true;
      }
      if (closing) throw new RunError("OpenBox is quitting");
      if (verb === "timeline" && stdin !== null && Buffer.byteLength(stdin) > QUERY_DOCUMENT_CAP) throw new RunError("invalid timeline response");
      const child = await start(cmd, stdin);
      const stderr = tail(child.stderr);
      const stderrText = () => Promise.race([stderr, sleep(DRAIN_MS).then(() => "")]);
      let cleanup: NodeJS.Timeout | undefined;
      const stop = () => {
        // A cancelled run's held stdin closes first; then SIGTERM, and its group is killed after 3 s if it is still running.
        child.stdin?.end();
        signalGroup(child, "SIGTERM");
        cleanup = setTimeout(() => signalGroup(child, "SIGKILL"), COMPILE_CLEANUP_MS);
      };
      child.once("exit", () => clearTimeout(cleanup));
      if (compilation) compilation.onCancel = stop;
      // The page went away: a read stops. A change is left to finish, as quitting the app waits for one,
      // and so is a compilation, as the app's supervisor outlives its window (`run_cancellable`): only
      // the cancel route stops it.
      // An agent sign-in ends with its page, as it ends with the app's window (`window_closed`).
      const onGone = () => (holdsStdin(cmd) ? stop() : compilation || cmd.mutating ? undefined : signalGroup(child, "SIGTERM"));
      gone.addEventListener("abort", onGone, { once: true });
      try {
        if (bounded) {
          const reading = boundedDocument(child.stdout!);
          reading.catch(() => undefined);
          const exit = exited(child);
          // The FinOps bound covers the whole read, the CLI's exit included.
          const bound = verb === "finops" ? deadline(FINOPS_DEADLINE_MS, "request_timeout") : null;
          const never = new Promise<never>(() => undefined);
          let document: string;
          try {
            const first = await Promise.race([reading.then(() => "document" as const), exit.then(() => "exit" as const), bound?.expired ?? never]);
            if (first === "document") {
              document = await reading;
              await Promise.race([exit, bound?.expired ?? never]);
            } else {
              // The CLI exited: its output gets the drain window, as in `supervise_timeline`.
              document = await Promise.race([reading, sleep(DRAIN_MS).then(() => { throw new RunError("invalid timeline response"); })]);
            }
          } catch (e) {
            signalGroup(child, "SIGKILL");
            throw e;
          } finally {
            bound?.clear();
          }
          const code = await exit;
          send({ kind: "line", line: document });
          send({ kind: "exit", code, stderr: await stderrText(), mutating: cmd.mutating });
          return true;
        }
        const reading = forwardLines(child.stdout!, (line) => send({ kind: "line", line }));
        reading.catch(() => undefined);
        try {
          await Promise.race([exited(child), reading.then(() => undefined)]);
          const code = await exited(child);
          await Promise.race([reading, sleep(DRAIN_MS)]);
          send({ kind: "exit", code, stderr: await stderrText(), mutating: cmd.mutating });
        } catch (e) {
          if (compilation) stop();
          throw e;
        }
        return true;
      } finally {
        gone.removeEventListener("abort", onGone);
      }
    }, compilation?.cancelledEarly);
    if (finished === undefined) send(cancelledExit(cmd));
  }

  function prepareCompilation(): string | null {
    const issued = now();
    for (const [id, c] of compilations) if (!c.started && issued - c.created >= COMPILE_HANDLE_TTL_MS) compilations.delete(id);
    if (closing || compilations.size >= COMPILE_HANDLES) return null;
    const id = randomUUID();
    let resolveCancel!: () => void;
    const cancelledEarly = new Promise<void>((r) => { resolveCancel = r; });
    compilations.set(id, { created: issued, started: false, cancelled: false, cancelledEarly, resolveCancel });
    return id;
  }

  function cancelCompilation(id: string): boolean {
    const c = compilations.get(id);
    if (!c) return false;
    c.cancelled = true;
    c.resolveCancel();
    c.onCancel?.();
    return true;
  }

  async function cli(req: IncomingMessage, res: ServerResponse) {
    let body: Record<string, unknown>;
    try { body = await readBody(req); } catch (e) { return reject(res, 400, (e as Error).message); }
    if (closing) return reject(res, 503, "OpenBox is quitting");
    const stdin = stdinOf(body);
    if (stdin !== null && typeof stdin === "object") return reject(res, 400, stdin.refusal);
    const verb = Array.isArray(body.args) ? body.args[0] : undefined;
    if (typeof verb === "string" && DESKTOP_ONLY_VERBS.has(verb)) return reject(res, 403, desktopOnlyRefusal(verb));
    const cmd = validateArgv(body.args);
    if ("refusal" in cmd) return reject(res, 400, cmd.refusal);
    const refused = inputRefusal(cmd, stdin) ?? finopsInputRefusal(cmd, stdin);
    if (refused) return reject(res, 400, refused);
    const compile = cmd.argv[0] === "rules" && cmd.argv[1] === "compile";
    if (compile && stdin !== null && Buffer.byteLength(stdin) > COMPILE_INPUT_CAP) return reject(res, 400, "compilation input too large");
    // `run_cli` refuses a cancellable command: it runs only under a handle.
    if (cancellable(cmd) && body.handle === undefined) return reject(res, 400, "this command runs under a cancel handle");
    // Before any handle is claimed: an attempt with no CLI must not use up a compile slot.
    if (!binary) return reject(res, 503, "No openbox CLI found: install it to ~/.local/bin/openbox or set OPENBOX_BIN");
    let compilation: Compilation | undefined;
    if (body.handle !== undefined) {
      if (!cancellable(cmd)) return reject(res, 400, "only a cancellable command can use this handle");
      compilation = typeof body.handle === "string" ? compilations.get(body.handle) : undefined;
      if (!compilation) return reject(res, 400, "cancel handle expired");
      // `claim_compilation`: a handle runs once, and only within a minute of being issued.
      if (compilation.started || now() - compilation.created >= COMPILE_HANDLE_TTL_MS) return reject(res, 400, "cancel handle is not available");
      compilation.started = true;
    }
    const gone = new AbortController();
    res.on("close", () => { if (!res.writableFinished) gone.abort(); });
    res.writeHead(200, { "content-type": "application/x-ndjson", "cache-control": "no-store", "x-content-type-options": "nosniff" });
    res.flushHeaders();
    const send = (m: BridgeMessage) => { if (!res.writableEnded && !res.destroyed) res.write(`${JSON.stringify(m)}\n`); };
    try {
      await run(cmd, stdin, send, gone.signal, compilation);
    } catch (e) {
      send({ kind: "error", message: e instanceof Error ? e.message : String(e) });
    } finally {
      if (typeof body.handle === "string") compilations.delete(body.handle);
    }
    res.end();
  }

  async function storeRead(req: IncomingMessage, res: ServerResponse) {
    let body: Record<string, unknown>;
    try { body = await readBody(req); } catch (e) { return reject(res, 400, (e as Error).message); }
    const stdin = stdinOf(body);
    if (stdin !== null && typeof stdin === "object") return reject(res, 400, stdin.refusal);
    if (!Array.isArray(body.args) || !body.args.every((a): a is string => typeof a === "string")) return reject(res, 400, "args must be a list of strings");
    json(res, await store.read(body.args, stdin));
  }

  const json = (res: ServerResponse, value: unknown) => {
    res.writeHead(200, { "content-type": "application/json", "cache-control": "no-store" });
    res.end(JSON.stringify(value));
  };

  async function compileRoute(req: IncomingMessage, res: ServerResponse, action: "prepare" | "cancel") {
    let body: Record<string, unknown>;
    try { body = await readBody(req); } catch (e) { return reject(res, 400, (e as Error).message); }
    if (action === "prepare") {
      const handle = prepareCompilation();
      return handle ? json(res, { handle }) : reject(res, 503, "too many cancellable runs at once");
    }
    if (typeof body.handle !== "string" || !cancelCompilation(body.handle)) return reject(res, 404, "the run already finished");
    json(res, {});
  }

  const routes: Middleware = (req, res, next) => {
    const path = (req.url ?? "").split("?")[0];
    if (!path?.startsWith(`${API}/`)) return next();
    // Simple cross-site requests cannot send JSON, so the content type is a second line of defence.
    const post = req.method === "POST" && (req.headers["content-type"] ?? "").startsWith("application/json");
    if (path === `${API}/info` && req.method === "GET") return json(res, { bin: binary?.path ?? null, source: binary?.source ?? null });
    if (path === `${API}/store-diagnostics` && req.method === "GET") return json(res, store.diagnostics());
    if (path === `${API}/cli` && post) return void cli(req, res);
    if (path === `${API}/store` && post) return void storeRead(req, res);
    if (path === `${API}/compile/prepare` && post) return void compileRoute(req, res, "prepare");
    if (path === `${API}/compile/cancel` && post) return void compileRoute(req, res, "cancel");
    reject(res, 404, "no such bridge route");
  };

  return {
    binary,
    /** The guard, then the routes: mount before anything else the server serves. */
    middleware: ((req, res, next) => guard(req, res, () => routes(req, res, next))) as Middleware,
    /**
     * `Runner::shutdown`: no new command starts, read-only commands stop now, and a running change gets
     * the grace period to finish before SIGTERM (and as long again after it). Never SIGKILL.
     */
    close(): Promise<ShutdownReport> {
      // Closed once: the signal handlers and Vite's own close may both ask.
      closed ??= shutdown();
      return closed;
    },
  };

  async function shutdown(): Promise<ShutdownReport> {
    closing = true;
    store.close();
    let stoppedReadOnly = 0;
    for (const [child, { mutating }] of children) if (!mutating) { signalGroup(child, "SIGTERM"); stoppedReadOnly++; }
    const changing = () => [...children].filter(([, c]) => c.mutating).map(([child]) => child);
    if (changing().length === 0) return { stoppedReadOnly, waitedForChange: false, terminatedChange: false };
    const settled = turn.then(() => true);
    if (await Promise.race([settled, sleep(closeGraceMs).then(() => false)])) return { stoppedReadOnly, waitedForChange: true, terminatedChange: false };
    const running = changing();
    for (const child of running) signalGroup(child, "SIGTERM");
    await Promise.race([settled, sleep(closeGraceMs)]);
    return { stoppedReadOnly, waitedForChange: true, terminatedChange: running.length > 0 };
  }
}

/** What closing the bridge did, as `Runner::shutdown` reports it. */
export interface ShutdownReport { stoppedReadOnly: number; waitedForChange: boolean; terminatedChange: boolean }
