import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import {
  CliProtocolError,
  SchemaMismatchError,
  createBridge,
  parseLine,
  splitLines,
  type CliTransport,
} from "./bridge";
import {
  isConfigGet,
  isConfigSchema,
  isDoctor,
  isReview,
  isSafetyShow,
  isSessionList,
  isStatus,
  isToday,
  isVersion,
  isTimeline,
} from "./types";

describe("timeline bridge", () => {
  it("preserves CLI documents and keeps search out of argv", async () => {
    for (const name of readdirSync(fixtureDir).filter((n) => n.startsWith("timeline__"))) {
      const transport = fakeTransport(splitLines(golden(name)));
      const args = ["timeline", "--session-ref", "sref1_" + "a".repeat(64), "--query-stdin"];
      const out = await createBridge(transport).runCli(args, { query: "private query" }).done;
      if (name.startsWith("timeline__error-")) {
        expect(out).toMatchObject({ kind: "error", code: JSON.parse(golden(name)).code });
      } else {
        expect(out.kind).toBe("document");
        if (out.kind === "document") expect(isTimeline(out.body), name).toBe(true);
      }
      expect(transport.calls).toEqual([{ args, stdin: '{"query":"private query"}' }]);
      expect(args.join(" ")).not.toContain("private query");
    }
  });
  it("returns typed overflow and upgrade states without a fallback command", async () => {
    const tooLarge: CliTransport = { async run() { throw new Error("response_too_large"); } };
    await expect(createBridge(tooLarge).runCli(["timeline"]).done).resolves.toMatchObject({ kind: "error", code: "response_too_large" });
    for (const [raw, code] of [['{"schema_version":1,"mode":"list"}', "upgrade_required"], ['{"schema_version":2}', "app_upgrade_required"]] as const) {
      const transport = fakeTransport([raw]);
      await expect(createBridge(transport).runCli(["timeline"]).done).resolves.toMatchObject({ kind: "error", code });
      expect(transport.calls).toHaveLength(1);
    }
    const old = fakeTransport([], 1, 'unknown command "timeline"');
    await expect(createBridge(old).runCli(["timeline"]).done).resolves.toMatchObject({ kind: "error", code: "upgrade_required" });
    expect(old.calls).toHaveLength(1);
    const invalid: CliTransport = { async run() { throw new Error("invalid timeline response"); } };
    await expect(createBridge(invalid).runCli(["timeline"]).done).resolves.toMatchObject({ kind: "error", code: "upgrade_required" });
  });
  it("tells the developer which side to update when the timeline projections differ", async () => {
    const list = listDoc([], []);
    const older = fakeTransport([JSON.stringify({ ...list, projection_version: 1 })]);
    const behind = await createBridge(older).runCli(["timeline", "--session-ref", list.session_ref]).done;
    // The older CLI's snapshot still opens Raw trace, whose projection both sides read.
    expect(behind).toEqual({ kind: "error", code: "upgrade_required", message: "Update Catalyst to see this chat’s history.", snapshot: list.snapshot, session_ref: list.session_ref });
    const newer = fakeTransport([JSON.stringify({ ...list, projection_version: 3 })]);
    await expect(createBridge(newer).runCli(["timeline"]).done).resolves.toMatchObject({ kind: "error", code: "app_upgrade_required", message: "Update Catalyst to see this chat’s history." });
    const newerRaw = fakeTransport([JSON.stringify({ ...JSON.parse(golden("timeline__raw.json.golden")), projection_version: 2 })]);
    await expect(createBridge(newerRaw).runCli(["timeline"]).done).resolves.toMatchObject({ kind: "error", code: "app_upgrade_required" });
    const unrelated = fakeTransport([JSON.stringify({ ...list, projection_version: 1, snapshot: "not a token!" })]);
    expect(await createBridge(unrelated).runCli(["timeline"]).done).toEqual({ kind: "error", code: "upgrade_required", message: "Update Catalyst to see this chat’s history." });
  });
});

import { isScan } from "./scan";
import { listDoc } from "../testing/timeline-documents";

const fixtureDir = join(__dirname, "__fixtures__");

describe("rule compilation bridge", () => {
  it("preserves success, partial failure and cancellation receipts from CLI goldens", async () => {
    for (const name of ["batch-success", "batch-partial", "batch-cancelled"]) {
      const body = JSON.parse(golden(`rules-recovery__${name}.json.golden`));
      const transport = fakeTransport([JSON.stringify(body)], body.ok ? 0 : 1);
      const out = await createBridge(transport).runCli(["rules", "compile", "--all", "--repo", "/fixture/repo"]).done;
      expect(out).toEqual({kind: "result", ok: body.ok, body});
    }
    const body = JSON.parse(golden("rules-recovery__selected-preview.json.golden"));
    const out = await createBridge(fakeTransport([JSON.stringify(body)])).runCli(["rules", "compile", "--progress", "--repo", "/fixture/repo"], {rule:{id:"scoped"}}).done;
    expect(out).toEqual({kind:"document",body});
  });

  it("passes cancellation only to compilation and retains the final partial result", async () => {
    let observed: AbortSignal | undefined;
    const transport: CliTransport = { async run(_args, _stdin, onLine, signal) {
      observed = signal;
      await new Promise<void>(resolve => signal?.addEventListener("abort", () => resolve(), {once:true}));
      onLine(JSON.stringify({schema_version:1,event:"result",ok:false,kind:"rule_compilation",cancelled:true,files:[{compiled:["saved"]}]}));
      return {code:1,stderr:""};
    }};
    const run = createBridge(transport).runCli(["rules","compile","--all","--repo","/r"]);
    run.cancel?.();
    expect(observed?.aborted).toBe(true);
    await expect(run.done).resolves.toMatchObject({kind:"result",ok:false,body:{cancelled:true,files:[{compiled:["saved"]}]}});
    const read = createBridge(fakeTransport(['{"schema_version":1,"ready":true}'])).runCli(["status"]);
    expect(read.cancel).toBeUndefined();
    await read.done;
  });
});

function golden(name: string): string {
  return readFileSync(join(fixtureDir, name), "utf8");
}

function documentsOf(raw: string): unknown[] {
  return splitLines(raw).map((line) => {
    const ev = parseLine(line);
    expect(ev.event).toBe("document");
    return ev.event === "document" ? ev.body : undefined;
  });
}

// A transport that replays fixed stdout lines and an exit code, the way the
// Rust runner forwards a finished child.
function fakeTransport(lines: string[], code = 0, stderr = ""): CliTransport & { calls: unknown[] } {
  const calls: unknown[] = [];
  return {
    calls,
    async run(args, stdin, onLine) {
      calls.push({ args, stdin });
      for (const line of lines) onLine(line);
      return { code, stderr };
    },
  };
}

async function collect(it: AsyncIterable<unknown>): Promise<unknown[]> {
  const out: unknown[] = [];
  for await (const v of it) out.push(v);
  return out;
}

describe("goldens", () => {
  it("has every golden the CLI pins", () => {
    const names = readdirSync(fixtureDir).filter((n) => n.endsWith(".json.golden"));
    expect(names).toEqual(
      expect.arrayContaining([
        "today__busy.json.golden",
        "review__week.json.golden",
        "today__cloud-empty.json.golden",
        "today__many.json.golden",
        "review__many.json.golden",
        "safety__show.json.golden",
        "config__schema.json.golden",
      ]),
    );
  });

  it.each([
    ["today__busy.json.golden", isToday],
    ["review__week.json.golden", isReview],
    ["today__cloud-empty.json.golden", isToday],
    ["today__many.json.golden", isToday],
    ["review__many.json.golden", isReview],
    ["safety__show.json.golden", isSafetyShow],
    ["config__schema.json.golden", isConfigSchema],
  ])("%s is one versioned document that passes its type guard", (name, guard) => {
    const docs = documentsOf(golden(name));
    expect(docs).toHaveLength(1);
    expect(guard(docs[0])).toBe(true);
  });

  it("a guard rejects another verb's document", () => {
    const [today] = documentsOf(golden("today__busy.json.golden"));
    expect(isReview(today)).toBe(false);
    expect(isConfigSchema(today)).toBe(false);
  });
});

describe("splitLines", () => {
  it("splits on newlines, tolerates CRLF and drops blank lines", () => {
    expect(splitLines('{"a":1}\r\n\n{"b":2}\n')).toEqual(['{"a":1}', '{"b":2}']);
  });

  it("keeps a final line with no newline", () => {
    expect(splitLines('{"a":1}\n{"b":2}')).toEqual(['{"a":1}', '{"b":2}']);
  });
});

describe("parseLine", () => {
  it("surfaces an event line as that event", () => {
    const ev = parseLine('{"schema_version":1,"event":"step","name":"hooks","status":"ok"}');
    expect(ev).toEqual({ event: "step", schema_version: 1, name: "hooks", status: "ok" });
  });

  it("surfaces a line without an event as a document", () => {
    const ev = parseLine('{"schema_version":1,"health":"ok"}');
    expect(ev).toEqual({ event: "document", body: { schema_version: 1, health: "ok" } });
  });

  it("refuses a line with no schema_version", () => {
    expect(() => parseLine('{"event":"result","ok":true}')).toThrow(SchemaMismatchError);
    try {
      parseLine('{"event":"result","ok":true}');
    } catch (e) {
      expect((e as SchemaMismatchError).reported).toBeNull();
      expect((e as Error).message).toBe(
        "Parts of Catalyst are out of step. Update Catalyst, then reopen it.",
      );
    }
  });

  it("refuses another major schema version", () => {
    try {
      parseLine('{"schema_version":2,"event":"result","ok":true}');
      expect.unreachable();
    } catch (e) {
      expect(e).toBeInstanceOf(SchemaMismatchError);
      expect((e as SchemaMismatchError).reported).toBe(2);
      expect((e as Error).message).toBe("Parts of Catalyst are out of step. Update Catalyst, then reopen it.");
    }
  });

  it("refuses a schema_version that is not a number", () => {
    expect(() => parseLine('{"schema_version":"1","health":"ok"}')).toThrow(SchemaMismatchError);
  });

  it("refuses a line that is not a JSON object", () => {
    expect(() => parseLine("openbox: something went wrong")).toThrow(CliProtocolError);
    expect(() => parseLine("[1,2]")).toThrow(CliProtocolError);
    expect(() => parseLine("null")).toThrow(CliProtocolError);
  });
});

describe("runCli", () => {
  it("streams events in order and ends with the result", async () => {
    const t = fakeTransport([
      '{"schema_version":1,"event":"step","name":"hooks","status":"ok"}',
      '{"schema_version":1,"event":"result","ok":true,"pending_admin":[]}',
    ]);
    const run = createBridge(t).runCli(["init", "--provider", "codex"]);
    const events = await collect(run.events);
    expect(events.map((e) => (e as { event: string }).event)).toEqual(["step", "result"]);
    await expect(run.done).resolves.toEqual({
      kind: "result",
      ok: true,
      body: { event: "result", schema_version: 1, ok: true, pending_admin: [] },
    });
  });

  it("passes stdin through to the transport untouched", async () => {
    const t = fakeTransport(['{"schema_version":1,"event":"result","ok":true}']);
    const run = createBridge(t).runCli(["auth"], { token: "secret" });
    await run.done;
    expect(t.calls).toEqual([{ args: ["auth"], stdin: '{"token":"secret"}' }]);
  });

  it("ends with the document of a single-document verb", async () => {
    const t = fakeTransport([golden("today__busy.json.golden").trimEnd()]);
    const run = createBridge(t).runCli(["today"]);
    const done = await run.done;
    expect(done.kind).toBe("document");
    if (done.kind === "document") expect(isToday(done.body)).toBe(true);
  });

  it("collects every document of a multi-document verb", async () => {
    const t = fakeTransport([
      '{"schema_version":1,"session_id":"a","first":"x","last":"y","count":1}',
      '{"schema_version":1,"session_id":"b","first":"x","last":"y","count":2}',
    ]);
    const run = createBridge(t).runCli(["trace", "--list"]);
    const done = await run.done;
    expect(done).toMatchObject({ kind: "documents" });
    if (done.kind === "documents") expect(done.bodies).toHaveLength(2);
  });

  it("turns an error event into an error outcome", async () => {
    const t = fakeTransport(
      ['{"schema_version":1,"event":"error","code":"invalid_config","message":"dev.json does not parse"}'],
      1,
    );
    const done = await createBridge(t).runCli(["config", "set"], {}).done;
    expect(done).toEqual({
      kind: "error",
      code: "invalid_config",
      message: "dev.json does not parse",
      body: { event: "error", schema_version: 1, code: "invalid_config", message: "dev.json does not parse" },
    });
  });

  it("reports a failed exit without an error event using stderr", async () => {
    const t = fakeTransport([], 2, "openbox: unknown flag\n");
    const done = await createBridge(t).runCli(["status"]).done;
    expect(done).toEqual({ kind: "error", code: "cli_failed", message: "openbox: unknown flag", exitCode: 2 });
  });

  it("reports a clean exit with no output as an error", async () => {
    const done = await createBridge(fakeTransport([], 0)).runCli(["status"]).done;
    expect(done).toMatchObject({ kind: "error", code: "no_output" });
  });

  it("stops at a schema mismatch and rejects with it", async () => {
    const t = fakeTransport([
      '{"schema_version":2,"event":"step","name":"hooks"}',
      '{"schema_version":1,"event":"result","ok":true}',
    ]);
    const run = createBridge(t).runCli(["init", "--provider", "codex"]);
    await expect(collect(run.events)).rejects.toBeInstanceOf(SchemaMismatchError);
    await expect(run.done).rejects.toBeInstanceOf(SchemaMismatchError);
  });

  it("rejects when the transport refuses the command", async () => {
    const t: CliTransport = {
      run: async () => {
        throw new Error("argv: unknown verb");
      },
    };
    const run = createBridge(t).runCli(["admin-apply"]);
    await expect(run.done).rejects.toThrow("argv: unknown verb");
    await expect(collect(run.events)).rejects.toThrow("argv: unknown verb");
  });
});

describe("type guards", () => {
  it("status", () => {
    const body = {
      schema_version: 1,
      cli_version: "1.2.3",
      cli_path: "/Users/x/.local/bin/openbox",
      hook_cli_path: "/Users/x/.local/bin/openbox",
      mode: "standalone",
      tools: [{ provider: "codex", installed: true, selected: true, governed: true }],
      lanes: [{ lane: "codex-model", addr: "127.0.0.1:1", up: true }],
      admin_pending: false,
      health: "ok",
      counts: { blocked_today: 0, findings_today: 0 },
      recent_findings: [],
      health_reasons: [],
    };
    expect(isStatus(body)).toBe(true);
    expect(isStatus({ ...body, tools: "codex" })).toBe(false);
  });

  it("version", () => {
    const body = { schema_version: 1, version: "1.2.3", build_channel: "release", os: "darwin", arch: "arm64", helper_team_id: true };
    expect(isVersion(body)).toBe(true);
    expect(isVersion({ schema_version: 1 })).toBe(false);
  });

  it("doctor", () => {
    const body = {
      schema_version: 1,
      findings: [
        { id: "hooks.codex_missing", severity: "error", area: "hooks", summary: "x", fix: { argv: ["init", "--provider", "codex"], needs_admin: false } },
      ],
    };
    expect(isDoctor(body)).toBe(true);
    expect(isDoctor({ schema_version: 1, findings: [{ id: 1 }] })).toBe(false);
  });

  it("config get", () => {
    const body = {
      schema_version: 1,
      provider: "codex",
      env_visibility: "app_only",
      values: [{ key: "findings", value: true, source: "default", read_only: false }],
    };
    expect(isConfigGet(body)).toBe(true);
    expect(isConfigGet({ ...body, values: [{ key: "findings" }] })).toBe(false);
  });

  it("validates Workspace origins, context and requested view while preserving legacy lists", async () => {
    const body = {
      schema_version: 1,
      sessions: [
        {
          session_id: "s1",
          session_ref: `sref1_${"a".repeat(64)}`,
          tool: "claude-code",
          project_root: "/r",
          updated_at: "2026-11-10T00:00:00Z",
          goal: { text: "", status: "open", revision: 0 },
          active_constraints: 0,
          pending_extraction: false,
          pending_question: false,
        },
      ],
      page: { number: 1, size: 10, total: 1, pages: 1, as_of: "2026-11-10T00:00:00Z" },
    };
    expect(isSessionList(body)).toBe(true);
    expect(isSessionList({ schema_version: 1, sessions: null })).toBe(false);
    const row = { ...body.sessions[0], origin: "user", origin_reason: "provider_user", extra: true };
    const projected = { ...body, sessions: [row], workspace_view: "chats", origin_version: 1 };
    const args = ["session", "list", "--workspace-view", "chats"];
    const read = (response: unknown) => createBridge(fakeTransport([JSON.stringify(response)])).runCli(args).done;
    await expect(read(projected)).resolves.toEqual({ kind: "document", body: projected });
    for (const invalid of [body, { ...projected, workspace_view: "all" }, { ...projected, origin_version: 2 },
      { ...projected, ancestors: [{ ...row, origin: "other" }] }, { ...projected, sessions: [{ ...row, origin_reason: "unsupported" }] }]) {
      await expect(read(invalid)).resolves.toMatchObject({ kind: "error", code: "unsupported_workspace_view" });
    }
    const old = fakeTransport([], 2, "flag provided but not defined: -workspace-view");
    await expect(createBridge(old).runCli(args).done).resolves.toMatchObject({ kind: "error", code: "unsupported_workspace_view" });
  });
});

describe("scan stream", () => {
  const steps = [
    '{"schema_version":1,"event":"step","name":"discover","status":"running"}',
    '{"schema_version":1,"event":"step","name":"evaluate","status":"running"}',
    '{"schema_version":1,"event":"step","name":"complete","status":"ok"}',
  ];

  it("streams progress and one Scan document without a result event", async () => {
    const transport = fakeTransport([...steps, ...splitLines(golden("scan__partial.json.golden"))]);
    const run = createBridge(transport).runCli(["scan"]);
    const events = await collect(run.events);
    expect(events.map((e) => (e as { event: string }).event)).toEqual(["step", "step", "step", "document"]);
    const out = await run.done;
    expect(out.kind === "document" && isScan(out.body)).toBe(true);
    expect(transport.calls).toEqual([{ args: ["scan"], stdin: undefined }]);
  });

  it("treats a nonzero scan exit or an error event as fatal even after a document", async () => {
    const report = splitLines(golden("scan__clean.json.golden"));
    const exited = createBridge(fakeTransport([...steps, ...report], 1)).runCli(["scan"]);
    await expect(exited.done).resolves.toMatchObject({ kind: "error", code: "cli_failed" });
    const failed = createBridge(fakeTransport([
      ...steps,
      ...report,
      '{"schema_version":1,"event":"error","code":"scan_failed","message":"The system scan could not produce a report."}',
    ])).runCli(["scan"]);
    await expect(failed.done).resolves.toMatchObject({ kind: "error", code: "scan_failed" });
  });
});
