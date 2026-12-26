// The app's most frequent reads (the session list, a session's timeline opened
// from its end, today's Costs summary) are documents the CLI also caches in
// its local store. The Rust `read_store_doc` command reads them read-only and
// returns the CLI's own stdout, or a reason to run the CLI instead
// (docs/architecture.md). This transport tries the
// store first and otherwise runs the CLI, so no screen knows which answered.
// Writes, search and every other read always run the CLI.

import { invoke } from "@tauri-apps/api/core";
import { splitLines, type CliExit, type CliTransport } from "./bridge";
import { NO_INGEST } from "./index-freshness";

/** What `read_store_doc` answers. */
export type StoreRead =
  | {
      kind: "document";
      /** The CLI's stdout for this read, trailing newline included. */
      body: string;
      /** When the store last ingested, Unix milliseconds. */
      heartbeat_at_ms: number;
      /** No ingest for 10 s or more: serve the document and refresh the index in the background. */
      heartbeat_old: boolean;
    }
  | { kind: "fallback"; reason: string };

export type StoreReader = (args: string[], stdin: string | undefined) => Promise<StoreRead>;

const SESSION_STATES = new Set(["needs-you", "on-track", "released"]);

/** Whether the store caches the answer to these UI args, as `store.rs` keys them. */
export function storeCachedRead(args: string[], stdin: string | undefined): boolean {
  const a = args.filter((arg) => arg !== NO_INGEST);
  if (a[0] === "finops") return a.length === 3 && a[1] === "summary" && a[2] === "--query-stdin" && stdin !== undefined;
  if (stdin !== undefined) return false;
  if (a[0] === "session" && a[1] === "list") {
    // Origin depends on provider evidence outside the legacy document cache.
    if (a.includes("--workspace-view")) return false;
    return a.length === 2 || (a.length === 3 && a[2] === "--all") || (a.length === 4 && a[2] === "--state" && SESSION_STATES.has(a[3] ?? ""));
  }
  return a.length === 4 && a[0] === "timeline" && a[1] === "--session-ref" && a[3] === "--from-end";
}

/** The Rust reader; outside the app shell (fixtures, tests) it rejects and the CLI answers. */
export function readStoreDoc(args: string[], stdin: string | undefined): Promise<StoreRead> {
  return invoke<StoreRead>("read_store_doc", { args, stdin: stdin ?? null });
}

function isStoreRead(v: unknown): v is StoreRead {
  if (typeof v !== "object" || v === null) return false;
  const o = v as Record<string, unknown>;
  if (o.kind === "fallback") return typeof o.reason === "string";
  return o.kind === "document" && typeof o.body === "string" && typeof o.heartbeat_at_ms === "number" && typeof o.heartbeat_old === "boolean";
}

/**
 * A transport that answers cached reads from the store and everything else,
 * or any read the store cannot answer, from `inner`. After the app's own
 * write finishes at T, cached reads go to `inner` until the store reports a
 * heartbeat later than T: until then it has not seen the change.
 */
export function directReadTransport(inner: CliTransport, read: StoreReader, now: () => number = Date.now): CliTransport {
  /** When the app's latest write finished, until the store has ingested past it. */
  let writtenAt: number | null = null;
  let lastProblem: string | null = null;

  const note = (problem: string | null) => {
    if (problem !== null && problem !== lastProblem) console.info(`openbox: reading history through the CLI: ${problem}`);
    lastProblem = problem;
  };

  async function direct(args: string[], stdin: string | undefined): Promise<Extract<StoreRead, { kind: "document" }> | null> {
    let answer: unknown;
    try {
      answer = await read(args, stdin);
    } catch (cause) {
      note(`Catalyst couldn’t read its saved data (${cause instanceof Error ? cause.message : String(cause)}).`);
      return null;
    }
    // Store fallbacks are logged and counted by the Rust reader.
    if (!isStoreRead(answer) || answer.kind !== "document") {
      if (!isStoreRead(answer)) note("the local store answered something this app does not understand");
      return null;
    }
    if (writtenAt !== null) {
      if (answer.heartbeat_at_ms <= writtenAt) {
        note("Catalyst is still saving your last change.");
        return null;
      }
      writtenAt = null;
    }
    note(null);
    return answer;
  }

  return {
    async run(args, stdin, onLine, signal, registerCodeSubmission) {
      if (storeCachedRead(args, stdin)) {
        const doc = await direct(args, stdin);
        if (doc) {
          for (const line of splitLines(doc.body)) onLine(line);
          return { code: 0, stderr: "", ...(doc.heartbeat_old ? { indexStale: true } : {}) } satisfies CliExit;
        }
      }
      const exit = await inner.run(args, stdin, onLine, signal, registerCodeSubmission);
      if (exit.mutating) writtenAt = Math.max(writtenAt ?? Number.NEGATIVE_INFINITY, now());
      return exit;
    },
  };
}
