// The app's only way to read or change OpenBox state: run the stable CLI
// through the Rust `run_cli` command, one JSON document per stdout line, and
// refuse any line whose schema major is not the one this app was written for.

import { Channel, invoke } from "@tauri-apps/api/core";
import { isSessionList, runtimeStatusOf, type CliEvent, type ErrorEvent, type ResultEvent, type Versioned } from "./types";
import { isTimeline, timelineSkew } from "./timeline-types";
import { isFinops } from "./finops-types";
import { noIngestTransport } from "./index-freshness";
import { directReadTransport, readStoreDoc } from "./store-read";

export const SCHEMA_MAJOR = 1;

/** The CLI speaks a JSON schema this app does not understand. */
export class SchemaMismatchError extends Error {
  readonly reported: number | null;

  constructor(reported: number | null) {
    super("Parts of Catalyst are out of step. Update Catalyst, then reopen it.");
    this.name = "SchemaMismatchError";
    this.reported = reported;
  }
}

/** A stdout line that is not a JSON object. */
export class CliProtocolError extends Error {
  readonly line: string;

  constructor(line: string) {
    super("Something went wrong inside Catalyst. Try again, or send feedback if it keeps happening.");
    this.name = "CliProtocolError";
    this.line = line;
  }
}

export type CliOutcome =
  | { kind: "result"; ok: boolean; body: ResultEvent }
  // `snapshot` and `session_ref` come with a timeline the app cannot read only because the CLI is
  // older: its snapshot still opens Raw trace, whose projection both sides share.
  | { kind: "error"; code: string; message: string; body?: ErrorEvent; exitCode?: number; snapshot?: string; session_ref?: string }
  // `indexStale`: read from the local store while no ingest is keeping it fresh.
  | { kind: "document"; body: Versioned & Record<string, unknown>; indexStale?: true }
  | { kind: "documents"; bodies: (Versioned & Record<string, unknown>)[] };

export interface CliExit {
  code: number;
  stderr: string;
  /** The command could change OpenBox state (the Rust allow-list says so). */
  mutating?: boolean;
  /** Answered from the local store, whose last ingest is 10 s old or more. */
  indexStale?: boolean;
}

/** Runs one CLI command and calls onLine for each stdout line, in order. */
type SubmitAuthorizationCode = (code: string) => Promise<void>;

export interface CliTransport {
  run(args: string[], stdin: string | undefined, onLine: (line: string) => void, signal?: AbortSignal, registerCodeSubmission?: (submit: SubmitAuthorizationCode) => void): Promise<CliExit>;
}

export interface CliRun {
  cancel?: () => void;
  submitAuthorizationCode?: SubmitAuthorizationCode;
  events: AsyncIterable<CliEvent>;
  done: Promise<CliOutcome>;
}

/** The splitter the Rust runner applies: newline-separated, CR tolerated, blank lines dropped. */
export function splitLines(text: string): string[] {
  return text
    .split("\n")
    .map((l) => (l.endsWith("\r") ? l.slice(0, -1) : l))
    .filter((l) => l.trim() !== "");
}

export function parseLine(line: string): CliEvent {
  let value: unknown;
  try {
    value = JSON.parse(line);
  } catch {
    throw new CliProtocolError(line);
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new CliProtocolError(line);
  }
  const doc = value as Record<string, unknown>;
  const v = doc.schema_version;
  if (typeof v !== "number" || !Number.isFinite(v)) {
    throw new SchemaMismatchError(null);
  }
  if (Math.trunc(v) !== SCHEMA_MAJOR) {
    throw new SchemaMismatchError(v);
  }
  if (typeof doc.event !== "string") {
    return { event: "document", body: doc as Versioned & Record<string, unknown> };
  }
  return doc as unknown as CliEvent;
}

const STDERR_TAIL = 2000;
const timelineUpgrade = (side: "app" | "cli" = "cli"): Extract<CliOutcome, { kind: "error" }> => side === "app"
  ? { kind: "error", code: "app_upgrade_required", message: "Update Catalyst to see this chat’s history." }
  : { kind: "error", code: "upgrade_required", message: "Update Catalyst to see this chat’s history." };
/** A timeline document this app cannot read, named by the side that is behind. */
function timelineSkewed(body: Record<string, unknown>): CliOutcome {
  const side = timelineSkew(body);
  const outcome = timelineUpgrade(side);
  const { snapshot, session_ref } = body;
  if (side === "cli" && typeof snapshot === "string" && /^[A-Za-z0-9_-]{1,4096}$/.test(snapshot) && typeof session_ref === "string" && /^sref1_[0-9a-f]{64}$/.test(session_ref)) {
    return { ...outcome, snapshot, session_ref };
  }
  return outcome;
}
const finopsUpgrade = (): CliOutcome => ({ kind: "error", code: "upgrade_required", message: "Update Catalyst to see costs." });

function outcomeOf(events: CliEvent[], exit: CliExit): CliOutcome {
  const error = events.findLast((e) => e.event === "error") as ErrorEvent | undefined;
  if (error) {
    return { kind: "error", code: String(error.code), message: String(error.message), body: error };
  }
  const result = events.findLast((e) => e.event === "result") as ResultEvent | undefined;
  if (result) {
    return { kind: "result", ok: result.ok === true, body: result };
  }
  if (exit.code !== 0) {
    return { kind: "error", code: "cli_failed", message: exit.stderr.trim().slice(-STDERR_TAIL), exitCode: exit.code };
  }
  const bodies = events.flatMap((e) => (e.event === "document" && "body" in e ? [e.body as Versioned & Record<string, unknown>] : []));
  if (bodies.length === 1 && bodies[0]) return { kind: "document", body: bodies[0], ...(exit.indexStale ? { indexStale: true as const } : {}) };
  if (bodies.length > 1) return { kind: "documents", bodies };
  return { kind: "error", code: "no_output", message: exit.stderr.trim().slice(-STDERR_TAIL) || "Something went wrong inside Catalyst. Try again, or send feedback if it keeps happening." };
}

/**
 * Rule compilations and provider sign-in or verification run under a cancel
 * handle, never through `run_cli`.
 */
export const isCancellable = (args: string[]) =>
  (args[0] === "rules" && args[1] === "compile") || (args[0] === "lms" && (args[1] === "login" || args[1] === "verify")) ||
  // Organization sign-in, until it reports saving_login (it finishes the save after that).
  (args[0] === "auth" && !args.some((a) => a.startsWith("--login")));

function acceptsAuthorizationCode(args: string[]): boolean {
  return args[0] === "lms" && args[1] === "login" &&
    args.includes("--require-bundled") && args[args.indexOf("--provider") + 1] === "claude-code";
}

export function createBridge(transport: CliTransport) {
  function runCli(args: string[], stdin?: Record<string, unknown>): CliRun {
    const cancellation = isCancellable(args) ? new AbortController() : undefined;
    const seen: CliEvent[] = [];
    const queue: CliEvent[] = [];
    let failure: unknown;
    let finished = false;
    let sendAuthorizationCode: SubmitAuthorizationCode | undefined;
    const registerCodeSubmission = acceptsAuthorizationCode(args)
      ? (submit: SubmitAuthorizationCode) => { sendAuthorizationCode = submit; }
      : undefined;
    let wake: (() => void) | undefined;
    const notify = () => {
      const w = wake;
      wake = undefined;
      w?.();
    };

    const onLine = (line: string) => {
      if (failure !== undefined) return;
      try {
        const ev = parseLine(line);
        seen.push(ev);
        queue.push(ev);
      } catch (e) {
        failure = e;
      }
      notify();
    };

    const done = (async () => {
      try {
        const exit = await transport.run(args, stdin === undefined ? undefined : JSON.stringify(stdin), onLine, cancellation?.signal, registerCodeSubmission);
        if (failure !== undefined) throw failure;
        const outcome = outcomeOf(seen, exit);
        if (args[0] === "session" && args[1] === "list" && args.includes("--workspace-view")) {
          const view = args[args.indexOf("--workspace-view") + 1];
          if (outcome.kind === "document" ? !isSessionList(outcome.body) || outcome.body.workspace_view !== view
            : outcome.kind === "error" && /unknown flag|flag provided but not defined|unknown option/i.test(outcome.message)) {
            return { kind: "error" as const, code: "unsupported_workspace_view", message: "Update Catalyst to use this Workspace view, or use the legacy list." };
          }
        }
        if (args[0] === "finops") {
          if (outcome.kind === "document") return isFinops(outcome.body) && outcome.body.kind === args[1] ? outcome : finopsUpgrade();
          if (outcome.kind !== "error" || /unknown command\s+["']?finops/.test(outcome.message)) return finopsUpgrade();
        }
        if (args[0] === "setup" && args[1] === "runtime" && outcome.kind === "document" && !runtimeStatusOf(outcome.body)) {
          return { kind: "error" as const, code: "invalid_runtime_status", message: "Catalyst couldn’t check the agent’s download." };
        }
        if (args[0] === "timeline") {
          if (outcome.kind === "document") return isTimeline(outcome.body) ? outcome : timelineSkewed(outcome.body);
          if (outcome.kind !== "error") return timelineUpgrade();
          if (/unknown command\s+["']?timeline/.test(outcome.message)) return timelineUpgrade();
        }
        return outcome;
      } catch (e) {
        if (args[0] === "finops") {
          if (e instanceof SchemaMismatchError || e instanceof CliProtocolError || messageOf(e) === "invalid timeline response") {
            failure = undefined;
            return finopsUpgrade();
          }
          if (["response_too_large", "request_timeout"].includes(messageOf(e))) {
            failure = undefined;
            return { kind: "error", code: messageOf(e), message: "That’s too much to load at once. Choose a shorter date range." } as CliOutcome;
          }
        }
        if (args[0] === "timeline") {
          if (e instanceof SchemaMismatchError || e instanceof CliProtocolError || messageOf(e) === "invalid timeline response") {
            failure = undefined;
            return timelineUpgrade(e instanceof SchemaMismatchError && e.reported !== null && e.reported > SCHEMA_MAJOR ? "app" : "cli");
          }
          if (messageOf(e) === "response_too_large") {
            failure = undefined;
            return { kind: "error", code: "response_too_large", message: "There’s too much to show at once." } as CliOutcome;
          }
        }
        if (failure === undefined) failure = e;
        throw failure;
      } finally {
        finished = true;
        sendAuthorizationCode = undefined;
        notify();
      }
    })();
    // Callers may only iterate events; the rejection is still delivered to anyone awaiting done.
    done.catch(() => undefined);

    const events: AsyncIterable<CliEvent> = {
      async *[Symbol.asyncIterator]() {
        for (;;) {
          const next = queue.shift();
          if (next !== undefined) {
            yield next;
            continue;
          }
          if (failure !== undefined) throw failure;
          if (finished) return;
          await new Promise<void>((r) => {
            wake = r;
          });
        }
      },
    };

    return {
      events, done, ...(cancellation ? { cancel: () => cancellation.abort() } : {}),
      ...(registerCodeSubmission ? { submitAuthorizationCode: async (code: string) => {
        if (!sendAuthorizationCode || finished || cancellation?.signal.aborted) {
          throw new Error("This sign-in is no longer accepting a code.");
        }
        await sendAuthorizationCode(code);
      } } : {}),
    };
  }

  return { runCli };
}

type RunnerMessage = { kind: "line"; line: string } | { kind: "exit"; code: number; stderr: string; mutating?: boolean };

/**
 * A transport over a Rust command that streams lines then an exit on a channel:
 * `run_cli` validates argv and spawns ~/.local/bin/openbox; `run_admin` runs the
 * administrator step. A cancellable command runs through `run_cancellable` under
 * a handle `prepare_cancellable_run` issues, and aborting cancels that handle.
 */
export function tauriTransportFor(command: "run_cli" | "run_admin"): CliTransport {
  return {
    run(args, stdin, onLine, signal, registerCodeSubmission) {
      return new Promise<CliExit>((resolve, reject) => {
        const channel = new Channel<RunnerMessage>();
        channel.onmessage = (msg) => {
          if (msg.kind === "line") onLine(msg.line);
          else resolve({ code: msg.code, stderr: msg.stderr, ...(msg.mutating ? { mutating: true } : {}) });
        };
        const execute = async () => {
          if (command !== "run_cli" || !isCancellable(args)) {
            await invoke(command, { args, stdin: stdin ?? null, onEvent: channel });
            return;
          }
          const handle = await invoke<string>("prepare_cancellable_run");
          registerCodeSubmission?.((code) => invoke("submit_claude_login_code", { handle, code }));
          const cancel = () => { void invoke("cancel_cancellable_run", { handle }).catch(() => undefined); };
          signal?.addEventListener("abort", cancel, { once: true });
          try {
            if (signal?.aborted) await invoke("cancel_cancellable_run", { handle });
            await invoke("run_cancellable", { handle, args, stdin: stdin ?? null, onEvent: channel });
          } finally { signal?.removeEventListener("abort", cancel); }
        };
        void execute().catch((e: unknown) => reject(e instanceof Error ? e : new Error(String(e))));
      });
    },
  };
}

// Cached reads answer from the local store when it can be trusted; other reads answer from the
// CLI's index as it is. The app refreshes a stale index in the background.
export const { runCli } = createBridge(directReadTransport(noIngestTransport(tauriTransportFor("run_cli")), readStoreDoc));

export function messageOf(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}
