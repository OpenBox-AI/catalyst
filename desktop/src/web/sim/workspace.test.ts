// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { isSession, isAttention, isTimelineList } from "../../cli/types";
import { finopsRequest } from "../../cli/finops-client";
import { sessionList } from "./sample-story";
import { simMode } from "./mode";
import { fixturesMode } from "../fixtures";
import { browserPlatform } from "../platform";

async function start(provider: "codex" | "claude-code", platform = simMode(new URLSearchParams()).platform, runId = "start") {
  expect(platform.workspaceSimulation).toBe(true);
  const call = platform.workspaceSession;
  const project = await call({ action: "selectProject", sessionRef: sessionList[0]!.session_ref, id: "project" });
  if (project.kind !== "project") throw new Error(project.kind);
  const disclosure = await call({ action: "inspect", id: "inspect", project: project.project, provider });
  if (disclosure.kind !== "disclosure") throw new Error(disclosure.kind);
  const started = await call({ action: "start", id: runId, ticket: disclosure.ticket, trust: true, consent: false });
  if (started.kind !== "started") throw new Error(started.kind);
  const run = { run: started.run, generation: started.generation };
  const catalog = await call({ action: "catalog", id: "catalog", ...run });
  if (catalog.kind !== "catalog") throw new Error(catalog.kind);
  return { call, run, catalog };
}

describe("offline Workspace", () => {
  it("restricts simulation to explicit modes and binds commands to each run", async () => {
    expect(await browserPlatform().workspaceSession({ action: "pickProject", id: "pick" })).toEqual({ kind: "unsupported", reason: "browser" });
    const { call, run, catalog } = await start("codex");
    expect(catalog.project).toBe(sessionList[0]!.project_root);
    expect(catalog.entries.map((e) => e.trigger)).toEqual(["/", "$", "$"]);
    const other = fixturesMode().platform;
    expect(await other.workspaceSession({ action: "catalog", id: "catalog", ...run })).toMatchObject({ reason: "closed" });
    expect((await start("claude-code", other)).catalog.entries.every((e) => e.trigger === "/")).toBe(true);
    expect(await call({ action: "inspect", id: "inspect-muse", project: catalog.project, provider: "muse" })).toMatchObject({ reason: "unknownBilling" });
    const invoke = { action: "invoke", entry: catalog.entries[1]!.id, text: "$review", ...run } as const;
    expect(await call({ ...invoke, id: "old", revision: "old" })).toMatchObject({ reason: "stale" });
    expect(await call({ ...invoke, id: "turn", revision: catalog.revision })).toMatchObject({ kind: "accepted" });
    expect(await call({ action: "poll", id: "poll", after: 0, ...run })).toMatchObject({ events: [{ text: expect.stringContaining("$review") }] });
    await call({ action: "cancel", id: "stop", turn: "turn", ...run });
    expect(await call({ action: "reconnect", id: "again", after: 1, ...run })).toMatchObject({ events: [{ type: "cancelled" }], turn: undefined });
    await call({ action: "close", id: "close", ...run });
    expect(await call({ action: "poll", id: "end", after: 0, ...run })).toMatchObject({ reason: "closed" });
  });

  it.each([true, false])("only shows a simulated patch after permission (allow=%s)", async (allow) => {
    const { call, run } = await start("claude-code");
    const turn = "change";
    await call({ action: "send", text: "Update README", id: turn, ...run });
    for (let i = 0; i < 15; i++) {
      const snapshot = await call({ action: "poll", id: String(i), after: 0, ...run });
      if (snapshot.kind !== "snapshot") throw new Error(snapshot.kind);
      if (snapshot.pendingActionId) {
        const permission = { action: "permission", turn, allow, ...run } as const;
        expect(await call({ ...permission, id: "wrong", actionId: "wrong" })).toMatchObject({ reason: "stale" });
        await call({ ...permission, id: "answer", actionId: snapshot.pendingActionId });
      }
      if (!snapshot.turn) {
        const { events } = snapshot;
        expect(events.map((event) => event.type)).toContain("permission");
        expect(events.find((e) => e.type === "toolStart")!.actionId).toEqual(events.find((e) => e.type === "toolResult")!.actionId);
        expect(events.some((e) => e.type === "patch")).toBe(allow);
        return;
      }
    }
    throw new Error("Turn never completed");
  });
});

it("binds each protected decision to a fresh run across Workspace and Decisions", async () => {
  const { platform, runCli } = simMode(new URLSearchParams());
  async function read(args: string[]) {
    const result = await runCli(args).done;
    if (result.kind !== "document") throw new Error(JSON.stringify(result));
    return result.body;
  }
  async function protect(provider: "claude-code" | "codex") {
    const { call, run, catalog } = await start(provider, platform, provider);
    await call({ action: "send", text: "Review protected README", id: "review", ...run });
    const snapshot = await call({ action: "poll", id: "read", after: 0, ...run });
    if (snapshot.kind !== "snapshot" || !snapshot.providerSessionId) throw new Error("Missing live session");
    const doc = await read(["session", "show", "--session", snapshot.providerSessionId]);
    if (!isSession(doc) || !doc.questions?.[0]) throw new Error("Missing decision");
    expect(doc).toMatchObject({ tool: provider, project_root: catalog.project, session_id: snapshot.providerSessionId });
    expect(sessionList.some(s => s.session_ref === doc.session_ref)).toBe(false);
    return { run, call, ref: doc.session_ref, item: doc.questions[0] };
  }
  const a = await protect("codex");
  const b = await protect("claude-code");
  expect(a.ref).not.toBe(b.ref);
  const pending = await read(["attention"]);
  if (!isAttention(pending)) throw new Error("Invalid Decisions response");
  expect(pending.groups.find(g => g.session_ref === a.ref)?.items).toEqual([a.item]);
  const show = ["session", "show", "--session-ref", a.ref];
  expect(await read(show)).toMatchObject({ questions: [a.item] });
  const answer = (ref: string) => runCli(["session", "answer", "--session-ref", ref, a.item.question_id, "stop"]).done;
  expect(await answer(b.ref)).not.toMatchObject({ kind: "result", ok: true });
  expect(await answer(a.ref)).toMatchObject({ kind: "result", ok: true });
  expect(await answer(a.ref)).not.toMatchObject({ kind: "result", ok: true });
  expect(await read(show)).toMatchObject({ questions: [] });
  const after = await read(["attention"]);
  if (!isAttention(after)) throw new Error("Invalid Decisions response");
  expect(after.groups.some(g => g.session_ref === a.ref)).toBe(false);
  expect(after.groups.find(g => g.session_ref === b.ref)?.items).toEqual([b.item]);
  const timeline = await read(["timeline", "--session-ref", a.ref, "--from-end"]);
  expect(isTimelineList(timeline)).toBe(true);
  expect(timeline).toMatchObject({ session_ref: a.ref, items: [], groups: [] });
  expect(await finopsRequest(runCli, "receipt", { session_ref: a.ref })).toMatchObject({ units: [], total: 0 });
  expect(await a.call({ ...a.run, action: "poll", id: "next", after: 1 })).toMatchObject({ events: [{ text: expect.stringContaining("blocked") }] });
  expect(await a.call({ ...a.run, action: "poll", id: "last", after: 2 })).toMatchObject({ turn: undefined });
});
