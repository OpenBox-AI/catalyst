import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const tauri = vi.hoisted(() => ({
  invoke: vi.fn<(command: string, payload?: Record<string, unknown>) => Promise<unknown>>(),
}));
vi.mock("@tauri-apps/api/core", () => ({
  invoke: tauri.invoke,
  Channel: class<T> {
    onmessage: (message: T) => void = () => undefined;
  },
}));

import { createBridge, tauriTransportFor, type CliExit, type CliTransport } from "./bridge";
import { createIndexRefresher, INDEX_REFRESH_ARGS, noIngestTransport } from "./index-freshness";
import { directReadTransport, readStoreDoc, storeCachedRead, type StoreRead, type StoreReader } from "./store-read";

const REF = `sref1_${"a".repeat(64)}`;
const LIST = ["session", "list"];
const LIST_ALL = [...LIST, "--all"];
const TIMELINE = ["timeline", "--session-ref", REF, "--from-end"];
const ANSWER = ["session", "answer", "--session-ref", REF, "Q-1", "continue"];
const FINOPS_QUERY = '{"start":"2026-11-20T17:00:00.000Z","end":"2026-11-21T17:00:00.000Z","timezone":"Asia/Saigon","group_by":"work_type","sort":"cost","provider":"","work_type":"","project":"","model":""}';
const STORE_DOC = { schema_version: 1, page: { number: 1 }, sessions: [{ session_ref: REF }], from: "store" };
const CLI_DOC = { schema_version: 1, page: { number: 1 }, sessions: [], from: "cli" };

const stored = (heartbeat_at_ms: number, heartbeat_old = false): StoreRead => ({
  kind: "document",
  body: `${JSON.stringify(STORE_DOC)}\n`,
  heartbeat_at_ms,
  heartbeat_old,
});

/** A scripted CLI: records each argv, answers a refresh, marks the answer write as mutating. */
function fakeCli(onRefresh?: () => Promise<void>) {
  const sent: string[][] = [];
  const transport: CliTransport = {
    async run(args, _stdin, onLine) {
      sent.push(args);
      if (args.join(" ") === INDEX_REFRESH_ARGS.join(" ")) {
        await onRefresh?.();
        onLine(JSON.stringify({ schema_version: 1, ran: true }));
        return { code: 0, stderr: "" };
      }
      if (args[1] === "answer") {
        onLine(JSON.stringify({ schema_version: 1, event: "result", ok: true }));
        return { code: 0, stderr: "", mutating: true } satisfies CliExit;
      }
      onLine(JSON.stringify(CLI_DOC));
      return { code: 0, stderr: "" };
    },
  };
  return { sent, transport };
}

const settle = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

beforeEach(() => {
  vi.spyOn(console, "info").mockImplementation(() => undefined);
});
afterEach(() => {
  vi.restoreAllMocks();
  tauri.invoke.mockReset();
});

describe("which reads the store caches", () => {
  it.each([
    [LIST, undefined],
    [[...LIST, "--no-ingest"], undefined],
    [[...LIST, "--all"], undefined],
    [[...LIST, "--state", "needs-you"], undefined],
    [[...LIST, "--state", "on-track"], undefined],
    [[...LIST, "--state", "released"], undefined],
    [TIMELINE, undefined],
    [["finops", "summary", "--query-stdin"], FINOPS_QUERY],
  ])("%j is cached", (args, stdin) => {
    expect(storeCachedRead(args, stdin)).toBe(true);
  });

  it.each([
    [[...LIST, "--state", "all"], undefined],
    [[...LIST, "--workspace-view", "all"], undefined],
    [[...LIST, "--workspace-view", "chats", "--workspace-agent", "muse", "--no-ingest"], undefined],
    [[...LIST, "--page", "2", "--as-of", "2026-11-20T00:00:00Z"], undefined],
    [[...LIST, "--query-stdin"], '{"query":"x"}'],
    [["timeline", "--session-ref", REF], undefined],
    [["timeline", "--session-ref", REF, "--snapshot", "s", "--from-end"], undefined],
    [["timeline", "--session-ref", REF, "--query-stdin"], "{}"],
    [["search", "--query-stdin"], "{}"],
    [["finops", "summary", "--query-stdin"], undefined],
    [["finops", "items", "--query-stdin"], "{}"],
    [["session", "show", "--session-ref", REF], undefined],
    [ANSWER, undefined],
    [INDEX_REFRESH_ARGS, undefined],
  ])("%j is not", (args, stdin) => {
    expect(storeCachedRead(args, stdin)).toBe(false);
  });
});

describe("the direct-read transport", () => {
  it("answers a cached read from the store without running the CLI", async () => {
    const cli = fakeCli();
    const read = vi.fn<StoreReader>(async () => stored(1_000));
    const { runCli } = createBridge(directReadTransport(cli.transport, read));
    expect(await runCli(LIST).done).toEqual({ kind: "document", body: STORE_DOC });
    expect(read).toHaveBeenCalledWith(LIST, undefined);
    expect(cli.sent).toEqual([]);
  });

  it("hands the stored stdout to the bridge line by line, as the CLI's", async () => {
    const cli = fakeCli();
    const lines: string[] = [];
    const exit = await directReadTransport(cli.transport, async () => stored(1_000)).run(TIMELINE, undefined, (line) => lines.push(line));
    expect(lines).toEqual([JSON.stringify(STORE_DOC)]);
    expect(exit).toEqual({ code: 0, stderr: "" });
    expect(cli.sent).toEqual([]);
  });

  it("sends the Costs query as the CLI would receive it", async () => {
    const cli = fakeCli();
    const read = vi.fn<StoreReader>(async () => stored(1_000));
    const { runCli } = createBridge(directReadTransport(cli.transport, read));
    const query = JSON.parse(FINOPS_QUERY) as Record<string, unknown>;
    await runCli(["finops", "summary", "--query-stdin"], query).done;
    expect(read).toHaveBeenCalledWith(["finops", "summary", "--query-stdin"], JSON.stringify(query));
  });

  it.each(["not_cached", "no_home", "store_missing", "open_failed", "read_contract", "no_document", "busy", "query_failed", "unknown_codec", "decode_failed", "too_large", "slow"])(
    "runs the CLI when the store answers %s",
    async (reason) => {
      const cli = fakeCli();
      const { runCli } = createBridge(directReadTransport(cli.transport, async () => ({ kind: "fallback", reason })));
      const outcome = await runCli(LIST).done;
      expect(outcome).toEqual({ kind: "document", body: CLI_DOC });
      expect(cli.sent).toEqual([LIST]);
    },
  );

  it("runs the CLI when the store cannot be asked or answers nonsense", async () => {
    for (const read of [
      async () => { throw new Error("no app shell"); },
      async () => ({ kind: "document", body: 3 }) as unknown as StoreRead,
    ] satisfies StoreReader[]) {
      const cli = fakeCli();
      const outcome = await createBridge(directReadTransport(cli.transport, read)).runCli(LIST).done;
      expect(outcome).toEqual({ kind: "document", body: CLI_DOC });
      expect(cli.sent).toEqual([LIST]);
    }
  });

  it("never asks the store for writes or reads it does not cache", async () => {
    const cli = fakeCli();
    const read = vi.fn<StoreReader>(async () => stored(1_000));
    const { runCli } = createBridge(directReadTransport(cli.transport, read));
    await runCli(ANSWER).done;
    await runCli(["session", "show", "--session-ref", REF]).done;
    await runCli(["search", "--query-stdin"], { text: "x" }).done;
    expect(read).not.toHaveBeenCalled();
    expect(cli.sent).toHaveLength(3);
  });

  it("starts one background refresh when the store's heartbeat is old", async () => {
    let finishRefresh = () => undefined as void;
    const cli = fakeCli(() => new Promise<void>((resolve) => { finishRefresh = resolve; }));
    const read = vi.fn<StoreReader>(async () => stored(1_000, true));
    const index = createIndexRefresher(createBridge(directReadTransport(cli.transport, read)).runCli);
    const refreshed = vi.fn();
    index.onRefreshed(refreshed);

    const first = await index.runCli(LIST).done;
    await settle();
    await index.runCli(TIMELINE).done;
    await index.runCli(["finops", "summary", "--query-stdin"], { timezone: "UTC" }).done;
    await settle();
    expect(first).toEqual({ kind: "document", body: STORE_DOC, indexStale: true });
    expect(cli.sent).toEqual([INDEX_REFRESH_ARGS]);

    finishRefresh();
    await settle();
    expect(refreshed).toHaveBeenCalledTimes(1);
    expect(cli.sent).toEqual([INDEX_REFRESH_ARGS]);
  });

  it("starts no refresh while the heartbeat is recent", async () => {
    const cli = fakeCli();
    const index = createIndexRefresher(createBridge(directReadTransport(cli.transport, async () => stored(1_000))).runCli);
    await index.runCli(LIST).done;
    await settle();
    expect(cli.sent).toEqual([]);
  });

  it("reads through the CLI after the app's own write until the store has ingested past it", async () => {
    const cli = fakeCli();
    let heartbeat = 900;
    let clock = 1_000;
    const read = vi.fn<StoreReader>(async () => stored(heartbeat));
    const { runCli } = createBridge(directReadTransport(cli.transport, read, () => clock));

    expect(await runCli(LIST).done).toEqual({ kind: "document", body: STORE_DOC });
    await runCli(ANSWER).done;
    clock = 5_000;

    // The store has not ingested since the write finished at 1000.
    heartbeat = 1_000;
    expect(await runCli(LIST).done).toEqual({ kind: "document", body: CLI_DOC });
    expect(await runCli(LIST_ALL).done).toEqual({ kind: "document", body: CLI_DOC });
    expect(cli.sent).toEqual([ANSWER, LIST, LIST_ALL]);

    heartbeat = 1_001;
    expect(await runCli(LIST).done).toEqual({ kind: "document", body: STORE_DOC });
    // Once it has, a later heartbeat is no longer compared with the write.
    heartbeat = 950;
    expect(await runCli(LIST_ALL).done).toEqual({ kind: "document", body: STORE_DOC });
    expect(cli.sent).toEqual([ANSWER, LIST, LIST_ALL]);
  });

  it("counts the latest of several writes", async () => {
    const cli = fakeCli();
    let clock = 1_000;
    const read = vi.fn<StoreReader>(async () => stored(1_500));
    const { runCli } = createBridge(directReadTransport(cli.transport, read, () => clock));
    await runCli(ANSWER).done;
    clock = 2_000;
    await runCli(ANSWER).done;
    expect(await runCli(LIST).done).toEqual({ kind: "document", body: CLI_DOC });
  });
});

describe("the Tauri side", () => {
  it("asks read_store_doc with the UI's args and stdin", async () => {
    tauri.invoke.mockResolvedValue(stored(1));
    await readStoreDoc(LIST, undefined);
    await readStoreDoc(["finops", "summary", "--query-stdin"], FINOPS_QUERY);
    expect(tauri.invoke.mock.calls).toEqual([
      ["read_store_doc", { args: LIST, stdin: null }],
      ["read_store_doc", { args: ["finops", "summary", "--query-stdin"], stdin: FINOPS_QUERY }],
    ]);
  });

  it("passes on whether the command was a write", async () => {
    tauri.invoke.mockImplementation(async (_command, payload) => {
      const channel = payload?.onEvent as { onmessage: (m: unknown) => void };
      channel.onmessage({ kind: "line", line: "{}" });
      channel.onmessage({ kind: "exit", code: 0, stderr: "", mutating: (payload?.args as string[])[1] === "answer" });
    });
    const transport = tauriTransportFor("run_cli");
    expect(await transport.run(ANSWER, undefined, () => undefined)).toEqual({ code: 0, stderr: "", mutating: true });
    expect(await transport.run(LIST, undefined, () => undefined)).toEqual({ code: 0, stderr: "" });
  });

  it("submits a Claude code to the live run handle separately from argv and initial stdin", async () => {
    const args = ["lms", "login", "--provider", "claude-code", "--require-bundled"];
    const handle = "fixture-run-handle";
    let channel: { onmessage: (message: unknown) => void };
    tauri.invoke.mockImplementation(async (command, payload) => {
      if (command === "prepare_cancellable_run") return handle;
      if (command === "run_cancellable") {
        channel = payload?.onEvent as typeof channel;
        channel.onmessage({ kind: "line", line: '{"schema_version":1,"event":"paste_code"}' });
      }
      if (command === "submit_claude_login_code") {
        channel.onmessage({ kind: "line", line: '{"schema_version":1,"event":"result","ok":true}' });
        channel.onmessage({ kind: "exit", code: 0, stderr: "" });
      }
    });
    const transport = directReadTransport(noIngestTransport(tauriTransportFor("run_cli")), readStoreDoc);
    const run = createBridge(transport).runCli(args);
    await expect(run.events[Symbol.asyncIterator]().next()).resolves.toMatchObject({ value: { event: "paste_code" } });
    expect(tauri.invoke).toHaveBeenCalledWith("run_cancellable", { handle, args, stdin: null, onEvent: expect.anything() });
    expect(run.submitAuthorizationCode).toBeTypeOf("function");
    await run.submitAuthorizationCode?.("fixture#state");
    expect(tauri.invoke).toHaveBeenCalledWith("submit_claude_login_code", { handle, code: "fixture#state" });
    await expect(run.done).resolves.toMatchObject({ kind: "result", ok: true });
    await expect(run.submitAuthorizationCode?.("fixture#state")).rejects.toThrow("no longer accepting");
  });
});
