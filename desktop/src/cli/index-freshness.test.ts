import { describe, expect, it, vi } from "vitest";
import type { CliExit, CliOutcome, CliRun, CliTransport } from "./bridge";
import { createIndexRefresher, indexStale, isIndexState, noIngestTransport, readsIndex } from "./index-freshness";

const SCOPE = `sref1_${"a".repeat(64)}`;
const STALE = { stale: true, as_of: "2026-11-20T01:00:00Z" };
const document = (body: Record<string, unknown>): CliOutcome => ({ kind: "document", body: { schema_version: 1, ...body } });

describe("reads that pass --no-ingest", () => {
  it.each([
    [["checks", "review"]],
    [["attention"]],
    [["attention", "--provider", "codex"]],
    [["attention", "notifications", "--after", "abc"]],
    [["activity", "--since", "today"]],
    [["today", "--as-of", "2026-11-20T01:00:00Z"]],
    [["review", "--since", "7d"]],
    [["status"]],
    [["status", "--summary"]],
    [["trace", "--list"]],
    [["trace", "sess-1"]],
    [["session", "list", "--state", "needs-you"]],
    [["session", "show", "--session-ref", SCOPE]],
    [["timeline", "--session-ref", SCOPE, "--from-end"]],
    [["timeline", "--session-ref", SCOPE, "--raw-fresh", "--page", "1", "--bodies"]],
    [["timeline", "--session-ref", SCOPE, "--query-stdin"]],
    [["search", "--query-stdin"]],
  ])("%j reads the index", (args) => {
    expect(readsIndex(args)).toBe(true);
  });

  it.each([
    [["index", "refresh"]],
    [["checks", "wrong", "abc"]],
    [["doctor"]],
    [["scan"]],
    [["version"]],
    [["config", "get"]],
    [["config", "set"]],
    [["finops", "status"]],
    [["session", "goal", "confirm"]],
    [["session", "answer", "--session-ref", SCOPE, "Q-1", "continue"]],
    [["session", "recover"]],
    [["rules", "set"]],
    [["init", "--provider", "codex"]],
    [[]],
  ])("%j does not", (args) => {
    expect(readsIndex(args)).toBe(false);
  });

  it("appends --no-ingest at the transport to reads only, once", async () => {
    const sent: string[][] = [];
    const inner: CliTransport = { run: async (args) => { sent.push(args); return { code: 0, stderr: "" } satisfies CliExit; } };
    const transport = noIngestTransport(inner);
    for (const args of [["status", "--summary"], ["trace", "sess-1"], ["session", "list", "--no-ingest"], ["index", "refresh"], ["session", "goal", "confirm"], ["doctor"]]) {
      await transport.run(args, undefined, () => undefined);
    }
    expect(sent).toEqual([
      ["status", "--summary", "--no-ingest"],
      ["trace", "sess-1", "--no-ingest"],
      ["session", "list", "--no-ingest"],
      ["index", "refresh"],
      ["session", "goal", "confirm"],
      ["doctor"],
    ]);
  });
});

describe("stale index reports", () => {
  it("reads the stale report from a document or any of several", () => {
    expect(indexStale(document({ index: STALE }))).toBe(true);
    expect(indexStale(document({ index: { stale: true } }))).toBe(true);
    expect(indexStale({ kind: "documents", bodies: [{ schema_version: 1 }, { schema_version: 1, index: STALE }] })).toBe(true);
    expect(indexStale(document({}))).toBe(false);
    expect(indexStale(document({ index: { stale: false } }))).toBe(false);
    expect(indexStale(document({ index: "stale" }))).toBe(false);
    expect(indexStale({ kind: "error", code: "cli_failed", message: "" })).toBe(false);
  });

  it("accepts only the documented shape", () => {
    expect(isIndexState(STALE)).toBe(true);
    expect(isIndexState({ stale: true })).toBe(true);
    expect(isIndexState({ stale: "yes" })).toBe(false);
    expect(isIndexState({ stale: true, as_of: "yesterday" })).toBe(false);
    expect(isIndexState(null)).toBe(false);
  });
});

/** A scripted CLI whose every call finishes when the test says so. */
function scriptedCli() {
  const calls: { args: string[]; finish: (outcome: CliOutcome) => void; fail: (e: Error) => void }[] = [];
  const runCli = vi.fn((args: string[]): CliRun => {
    let finish!: (outcome: CliOutcome) => void;
    let fail!: (e: Error) => void;
    const done = new Promise<CliOutcome>((resolve, reject) => { finish = resolve; fail = reject; });
    done.catch(() => undefined);
    calls.push({ args, finish, fail });
    return { events: { async *[Symbol.asyncIterator]() {} }, done };
  });
  const refreshes = () => calls.filter((c) => c.args.join(" ") === "index refresh");
  return { runCli, calls, refreshes };
}
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
const REFRESHED = document({ ran: true, took_ms: 12, heartbeat_at: "2026-11-20T01:00:05Z" });

describe("background index refresh", () => {
  it("starts one refresh however many stale reads arrive, and tells listeners once it finishes", async () => {
    const cli = scriptedCli();
    const index = createIndexRefresher(cli.runCli);
    const refreshed = vi.fn();
    index.onRefreshed(refreshed);
    for (const args of [["status", "--summary"], ["session", "list"], ["attention"]]) {
      const run = index.runCli(args);
      cli.calls.at(-1)!.finish(document({ index: STALE }));
      await run.done;
    }
    await settle();
    expect(cli.refreshes()).toHaveLength(1);
    expect(refreshed).not.toHaveBeenCalled();

    cli.refreshes()[0]!.finish(REFRESHED);
    await settle();
    expect(refreshed).toHaveBeenCalledTimes(1);
    expect(cli.refreshes()).toHaveLength(1);
  });

  it("starts nothing for a fresh read, a write or a failed read", async () => {
    const cli = scriptedCli();
    const index = createIndexRefresher(cli.runCli);
    index.runCli(["status", "--summary"]);
    cli.calls.at(-1)!.finish(document({}));
    index.runCli(["session", "goal", "confirm"]);
    cli.calls.at(-1)!.finish(document({ index: STALE }));
    index.runCli(["session", "list"]);
    cli.calls.at(-1)!.fail(new Error("transport closed"));
    await settle();
    expect(cli.refreshes()).toHaveLength(0);
  });

  it("logs a failed refresh, re-fetches nothing, and does not retry inside the freshness window", async () => {
    let clock = 1_000_000;
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const cli = scriptedCli();
    const index = createIndexRefresher(cli.runCli, () => clock);
    const refreshed = vi.fn();
    index.onRefreshed(refreshed);
    const staleRead = async () => {
      const run = index.runCli(["status", "--summary"]);
      cli.calls.at(-1)!.finish(document({ index: STALE }));
      await run.done;
      await settle();
    };

    await staleRead();
    cli.refreshes()[0]!.finish({ kind: "error", code: "cli_failed", message: "index is locked" });
    await settle();
    expect(refreshed).not.toHaveBeenCalled();
    expect(warn).toHaveBeenCalledTimes(1);

    clock += 5_000;
    await staleRead();
    expect(cli.refreshes()).toHaveLength(1);

    clock += 10_000;
    await staleRead();
    expect(cli.refreshes()).toHaveLength(2);
    cli.refreshes()[1]!.fail(new Error("spawn failed"));
    await settle();
    expect(refreshed).not.toHaveBeenCalled();
    expect(warn).toHaveBeenCalledTimes(2);
    warn.mockRestore();
  });

  it("stops telling a listener once it unsubscribes", async () => {
    const cli = scriptedCli();
    const index = createIndexRefresher(cli.runCli);
    const refreshed = vi.fn();
    index.onRefreshed(refreshed)();
    index.runCli(["today"]);
    cli.calls.at(-1)!.finish(document({ index: STALE }));
    await settle();
    cli.refreshes()[0]!.finish(REFRESHED);
    await settle();
    expect(refreshed).not.toHaveBeenCalled();
  });
});
