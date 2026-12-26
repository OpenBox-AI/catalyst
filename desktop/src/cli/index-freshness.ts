// The desktop never makes a read wait for the CLI to ingest trace files into
// its read index: reads pass --no-ingest and answer from the index as it is.
// A read that finds the index stale says so (`"index":{"stale":true}`); the
// app then runs one `index refresh` in the background and re-reads what is on
// screen when it finishes.

import type { CliOutcome, CliRun, CliTransport } from "./bridge";

/** The report a `--no-ingest` read carries when the CLI has not ingested recently. */
export interface IndexState {
  stale: boolean;
  /** When the index last ingested; absent when it never has. */
  as_of?: string;
}

export const NO_INGEST = "--no-ingest";
export const INDEX_REFRESH_ARGS = ["index", "refresh"];
/**
 * After a refresh, stale reads start no other one for this long: the CLI's own
 * freshness window. A refresh that could not make the index fresh would
 * otherwise loop on the reads it triggers.
 */
export const REFRESH_COOLDOWN_MS = 10_000;

/** Whether these UI args name a verb that answers from the read index. */
export function readsIndex(args: string[]): boolean {
  const [verb, sub] = args;
  switch (verb) {
    case "attention":
    case "activity":
    case "today":
    case "review":
    case "status":
    case "trace":
    case "timeline":
    case "search":
      return true;
    case "checks":
      return sub === "review";
    case "session":
      return sub === "list" || sub === "show";
    default:
      return false;
  }
}

/** A transport that passes --no-ingest on every index read. */
export function noIngestTransport(inner: CliTransport): CliTransport {
  return {
    run(args, stdin, onLine, signal, registerCodeSubmission) {
      const argv = readsIndex(args) && !args.includes(NO_INGEST) ? [...args, NO_INGEST] : args;
      return inner.run(argv, stdin, onLine, signal, registerCodeSubmission);
    },
  };
}

export function isIndexState(v: unknown): v is IndexState {
  if (typeof v !== "object" || v === null) return false;
  const o = v as Record<string, unknown>;
  return typeof o.stale === "boolean" && (o.as_of === undefined || (typeof o.as_of === "string" && Number.isFinite(Date.parse(o.as_of))));
}

/** Whether a read's documents report a stale index. */
export function indexStale(outcome: CliOutcome): boolean {
  const bodies = outcome.kind === "document" ? [outcome.body] : outcome.kind === "documents" ? outcome.bodies : [];
  return bodies.some((body) => isIndexState(body.index) && body.index.stale);
}

/** Whether a read should start a background refresh: a stale index read, or a document from a store no ingest is keeping fresh. */
function needsRefresh(args: string[], outcome: CliOutcome): boolean {
  return (outcome.kind === "document" && outcome.indexStale === true) || (readsIndex(args) && indexStale(outcome));
}

type RunCli = (args: string[], stdin?: Record<string, unknown>) => CliRun;

/**
 * Wraps `runCli` so a read reporting a stale index starts one background
 * `index refresh`. Never two at once: a stale read arriving while one runs
 * starts nothing. Listeners hear when a refresh succeeded; a failed one is
 * logged and changes nothing on screen.
 */
export function createIndexRefresher(runCli: RunCli, now: () => number = Date.now, enabled = true) {
  const listeners = new Set<() => void>();
  let running = false;
  let finishedAt = Number.NEGATIVE_INFINITY;

  const finish = (refreshed: boolean) => {
    running = false;
    finishedAt = now();
    if (refreshed) for (const listener of [...listeners]) listener();
  };

  function refresh() {
    if (!enabled || running || now() - finishedAt < REFRESH_COOLDOWN_MS) return;
    running = true;
    runCli(INDEX_REFRESH_ARGS).done.then(
      (outcome) => {
        if (outcome.kind !== "document") console.warn(`openbox: index refresh failed: ${outcome.kind === "error" ? outcome.code : outcome.kind}`);
        finish(outcome.kind === "document");
      },
      (cause: unknown) => {
        console.warn(`openbox: index refresh failed: ${cause instanceof Error ? cause.message : String(cause)}`);
        finish(false);
      },
    );
  }

  const wrapped: RunCli = (args, stdin) => {
    const run = runCli(args, stdin);
    run.done.then((outcome) => { if (needsRefresh(args, outcome)) refresh(); }, () => undefined);
    return run;
  };

  return {
    runCli: wrapped,
    setEnabled(next: boolean) { enabled = next; },
    /** Calls back after each successful refresh; returns the unsubscribe. */
    onRefreshed(listener: () => void) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}
