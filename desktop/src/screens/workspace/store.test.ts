import { expect, it, vi } from "vitest";
import type { WorkspaceReply, WorkspaceSession } from "../../platform/workspace";
import { WorkspaceStore } from "./store";

const folder = { kind: "project", path: "/app", project: "key" } as const;
const run = { kind: "started", run: "a", generation: 3 } as const;
const snapshot = { ...run, kind: "snapshot", sequence: 0, disconnected: false, events: [], gap: false } as const;
const catalog = { kind: "catalog", revision: "1", provider: "codex", project: "key", entries: [] } as const;

it("keeps one first send in flight and preserves a rejected draft across sessions", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "unsupported", reason: "busy" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "Review" });
  store.add(run, folder, "codex", { text: "Duplicate" });
  await store.send("a");
  store.add({ ...run, run: "b" }, folder, "claude-code", { text: "" });
  store.edit("b", { text: "Other" });
  expect(host).toHaveBeenCalledTimes(1);
  expect(store.snapshot().map(row => row.draft.text)).toEqual(["Other", "Review"]);
  expect(store.snapshot()[1]?.error).toContain("busy");
});

it("ignores stale reads during send and refreshes idle catalog revisions without a turn", async () => {
  let resolve!: (reply: WorkspaceReply) => void;
  const late = new Promise<WorkspaceReply>(done => { resolve = done; });
  const host = vi.fn<WorkspaceSession>().mockReturnValueOnce(late)
    .mockResolvedValueOnce({ kind: "accepted", turn: "first" })
    .mockResolvedValueOnce({ ...snapshot, events: [] })
    .mockResolvedValueOnce({ ...catalog, entries: [] })
    .mockResolvedValueOnce({ ...snapshot, events: [], catalogRevision: "2" })
    .mockResolvedValueOnce({ ...catalog, entries: [], revision: "2" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  const poll = store.refresh("a");
  store.edit("a", { text: "hello" });
  await store.send("a");
  resolve({ ...snapshot, events: [] });
  await poll;
  expect(store.snapshot()[0]?.turn).toBe("first");
  await store.refresh("a");
  await store.refresh("a");
  expect(store.snapshot()[0]?.catalog?.revision).toBe("2");
});

it("binds one permission to its run and turn and rejects cross-project catalogs", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ kind: "accepted", turn: "abc" })
    .mockResolvedValueOnce({ ...snapshot, events: [], turn: "abc", pendingActionId: "edit" })
    .mockResolvedValueOnce({ ...catalog, entries: [], project: "other" })
    .mockResolvedValueOnce({ kind: "accepted", turn: "abc" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "Update README" });
  await Promise.resolve();
  await store.refresh("a");
  expect(store.snapshot()[0]?.catalog).toBeUndefined();
  const decision = { generation: 3, turn: "abc", actionId: "edit", allow: true };
  await store.act("a", "permission", { ...decision, actionId: "expired" });
  expect(host).toHaveBeenCalledTimes(3);
  await Promise.all([store.act("a", "permission", decision), store.act("a", "permission", decision)]);
  expect(host).toHaveBeenCalledTimes(4);
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "permission", turn: "abc", actionId: "edit", allow: true, generation: 3 }));
});

it("reconnects only to the original run and prevents stale cancellations and permissions", async () => {
  const active = { ...snapshot, events: [], turn: "first", pendingActionId: "edit", providerSessionId: "native", sessionRef: "record" };
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ ...active, disconnected: true })
    .mockResolvedValueOnce({ ...active, generation: 4 })
    .mockResolvedValueOnce(active)
    .mockResolvedValueOnce({ ...catalog, entries: [] })
    .mockResolvedValueOnce({ kind: "accepted", turn: "first" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  await store.refresh("a");
  const current = { generation: 3, turn: "first" };
  await store.act("a", "cancel", current);
  await store.reconnect("a");
  expect(store.snapshot()[0]).toMatchObject({ disconnected: true, sessionRef: "record", providerSessionId: "native" });
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "reconnect", generation: 3, run: "a", after: 0 }));
  await store.reconnect("a");
  await store.act("a", "cancel", { ...current, turn: "old" });
  await store.act("a", "permission", { ...current, generation: 2, actionId: "edit", allow: true });
  expect(host).toHaveBeenCalledTimes(4);
  await store.act("a", "cancel", current);
  await store.act("a", "cancel", current);
  expect(host).toHaveBeenCalledTimes(5);
});

it("reconciles uncertain delivery only with matching native evidence and never retries automatically", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ kind: "unsupported", reason: "ambiguous" })
    .mockResolvedValueOnce({ ...snapshot, events: [] })
    .mockResolvedValueOnce({ ...catalog, entries: [] });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "Inspect" });
  await Promise.resolve();
  const turn = host.mock.calls[0]![0].id;
  await store.refresh("a");
  await store.send("a");
  expect(store.snapshot()[0]?.uncertainTurn).toBe(turn);
  host.mockResolvedValueOnce({ ...snapshot, sequence: 1, events: [
    { run: "a", generation: 3, sequence: 1, turn, type: "completed", text: "" },
  ] });
  await store.refresh("a");
  expect(store.snapshot()[0]?.uncertainTurn).toBeUndefined();
  expect(store.snapshot()[0]?.draft.text).toBe("");
  expect(store.snapshot()[0]?.messages).toHaveLength(1);
  expect(host.mock.calls.map(([r]) => r.action)).toEqual(["send", "poll", "catalog", "poll"]);
});

it("requires a current snapshot after lost reads or a stale permission", async () => {
  const active = { ...snapshot, events: [], turn: "t", pendingActionId: "edit" };
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce(active)
    .mockResolvedValueOnce({ ...catalog, entries: [] })
    .mockRejectedValueOnce(new Error())
    .mockResolvedValueOnce(active)
    .mockResolvedValueOnce({ kind: "unsupported", reason: "stale" })
    .mockResolvedValueOnce({ ...snapshot, events: [] });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  await store.refresh("a");
  await store.refresh("a");
  const approve = () => store.act("a", "permission", { generation: 3, turn: "t", actionId: "edit", allow: true });
  await approve();
  expect(host).toHaveBeenCalledTimes(3);
  await store.refresh("a");
  await approve();
  await approve();
  expect(host).toHaveBeenCalledTimes(5);
  await store.refresh("a");
  expect(store.snapshot()[0]?.pending).toBeUndefined();
});

it("clears all transient data on account change and invalidates in-flight replies", async () => {
  let resolve!: (reply: WorkspaceReply) => void;
  const host = vi.fn<WorkspaceSession>().mockReturnValueOnce(new Promise(done => { resolve = done; }))
    .mockResolvedValueOnce({ kind: "unsupported", reason: "accountChanged" })
    .mockResolvedValue({ kind: "closed" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "private" });
  store.add({ ...run, run: "b" }, folder, "codex", { text: "also private" });
  await Promise.resolve();
  expect(store.snapshot()).toEqual([]);
  store.add({ ...run, generation: 4 }, folder, "codex", { text: "" });
  resolve({ kind: "accepted", turn: "late" });
  await Promise.resolve();
  expect(store.snapshot()[0]?.messages).toEqual([]);
});

it.each([{ providerSessionId: "different" }, { sessionRef: "different" }])(
  "preserves the last verified identifiers when reconnect returns %o", async mismatch => {
    const last = { ...snapshot, events: [], sessionRef: "record", providerSessionId: "native" };
    const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ ...last, disconnected: true })
      .mockResolvedValueOnce({ ...last, ...mismatch, sequence: 7, pendingActionId: "wrong" });
    const store = new WorkspaceStore(host);
    store.add(run, folder, "codex", { text: "" });
    await store.refresh("a");
    await store.reconnect("a");
    expect(store.snapshot()[0]).toMatchObject({ disconnected: true, sequence: 0, sessionRef: "record", providerSessionId: "native" });
    expect(store.snapshot()[0]?.pending).toBeUndefined();
  },
);

it("pins the first verified record and clears every draft when foreground identity changes", async () => {
  const host = vi.fn<WorkspaceSession>()
    .mockResolvedValueOnce({ ...snapshot, events: [], providerSessionId: "confirmed" })
    .mockResolvedValueOnce({ ...catalog, entries: [] })
    .mockResolvedValueOnce({ kind: "unsupported", reason: "accountChanged" })
    .mockResolvedValue({ kind: "closed" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  await store.refresh("a");
  store.bind("a", 3, "wrong", "unverified");
  expect(store.snapshot()[0]?.sessionRef).toBeUndefined();
  store.bind("a", 3, "confirmed", "verified");
  store.bind("a", 3, "confirmed", "replacement");
  expect(store.snapshot()[0]?.sessionRef).toBe("verified");
  store.edit("a", { text: "Private draft" });
  await store.verifyAccounts();
  expect(store.snapshot()).toEqual([]);
  expect(host.mock.calls.map(([req]) => req.action)).toEqual(["poll", "catalog", "reconnect", "close"]);
});

it("rechecks a disconnected account", async () => {
  let release!: (value: WorkspaceReply) => void;
  const poll = new Promise<WorkspaceReply>(resolve => { release = resolve; });
  const host = vi.fn<WorkspaceSession>()
    .mockResolvedValueOnce({ ...snapshot, disconnected: true, events: [] })
    .mockReturnValueOnce(poll)
    .mockResolvedValueOnce({ kind: "unsupported", reason: "accountChanged" })
    .mockResolvedValue({ kind: "closed" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  await store.refresh("a");
  const verification = store.verifyAccounts();
  release({ kind: "unsupported", reason: "accountChanged" });
  await verification;
  expect(host.mock.calls[1]?.[0].action).toBe("reconnect");
  expect(store.snapshot()).toEqual([]);
});

it("does not skip the foreground check when a read is in flight", async () => {
  let release!: (value: WorkspaceReply) => void;
  const poll = new Promise<WorkspaceReply>(resolve => { release = resolve; });
  const host = vi.fn<WorkspaceSession>().mockReturnValueOnce(poll)
    .mockResolvedValueOnce({ kind: "unsupported", reason: "accountChanged" }).mockResolvedValue({ kind: "closed" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  const reading = store.refresh("a");
  await store.verifyAccounts();
  expect(host.mock.calls[1]?.[0].action).toBe("reconnect");
  release({ ...snapshot, events: [] });
  await reading;
  expect(store.snapshot()).toEqual([]);
});

it("rejects reordered, duplicate and foreign event batches before accepting a turn outcome", async () => {
  const first = { run: "a", generation: 3, turn: "t", sequence: 1, type: "text", text: "part" } as const;
  const last = { ...first, sequence: 2, type: "completed", text: "" } as const;
  for (const events of [[last, first], [first, first, last], [{ ...first, run: "b" }, last], [first]]) {
    const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ ...snapshot, sequence: 2, events });
    const store = new WorkspaceStore(host);
    store.add(run, folder, "codex", { text: "" });
    await store.refresh("a");
    expect(store.snapshot()[0]).toMatchObject({ sequence: 0, events: [], disconnected: true });
  }
});

it("replaces evicted history with the retained window and accepts coalesced text", async () => {
  const event = { run: "a", generation: 3, turn: "t", type: "text", text: "part" } as const;
  const first = { ...event, sequence: 1 };
  const retained = { ...event, sequence: 2 };
  const combined = { ...event, sequence: 8, text: "combined" };
  const host = vi.fn<WorkspaceSession>()
    .mockResolvedValueOnce({ ...snapshot, sequence: 2, events: [first, retained] })
    .mockResolvedValueOnce({ ...catalog, entries: [] })
    .mockResolvedValueOnce({ ...snapshot, gap: true, sequence: 8, events: [retained, combined] });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  await store.refresh("a");
  await store.refresh("a");
  expect(store.snapshot()[0]).toMatchObject({ gap: true, events: [retained, combined], sequence: 8 });
});

it.each(["claude-code", "codex", "muse"] as const)("keeps %s attachments intact through rejection and a deliberate retry", async provider => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ kind: "unsupported", reason: "invalid" })
    .mockResolvedValueOnce({ kind: "accepted", turn: "ok" });
  const store = new WorkspaceStore(host);
  const draft = { text: "", attachments: [{ name: "log.txt", mime: "text/plain" as const, data: "failed" }] };
  store.add(run, folder, provider, draft);
  await Promise.resolve();
  expect(store.snapshot()[0]?.draft).toEqual(draft);
  await store.send("a");
  expect(host).toHaveBeenCalledTimes(2);
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "send", ...draft }));
  expect(store.snapshot()[0]?.messages).toEqual([{ ...draft, turn: "ok", skill: false }]);
  expect(store.snapshot()[0]?.draft).toEqual({ text: "" });
});

const completion = { run: "a", generation: 3, sequence: 1, turn: "first", type: "completed", text: "" } as const;
const terminal = { ...snapshot, sequence: 1, events: [completion] };

async function queuedStore(provider: "codex" | "claude-code" | "muse" = "codex") {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ ...snapshot, turn: "first", events: [] })
    .mockResolvedValueOnce({ ...catalog, provider, entries: [] });
  const store = new WorkspaceStore(host);
  store.add(run, folder, provider, { text: "" });
  await store.refresh("a");
  const queue = (text: string) => {
    store.edit("a", { text });
    store.enqueue("a");
  };
  queue("next");
  queue("later");
  return { store, host, queue, row: () => store.snapshot()[0]! };
}

it.each(["claude-code", "codex", "muse"] as const)("sends each %s follow-up once after its own completion without replacing the draft", async provider => {
  const { store, host, row } = await queuedStore(provider);
  const draft = { text: "not queued", attachments: [{ name: "other", mime: "text/plain" as const, data: "unshared" }] };
  store.edit("a", draft);
  host.mockResolvedValueOnce(terminal).mockImplementationOnce(async request => ({ kind: "accepted", turn: request.id }));
  await Promise.all([store.refresh("a"), store.refresh("a")]);
  expect(host.mock.calls[3]?.[0]).toMatchObject({ action: "send", text: "next" });
  expect(host.mock.calls[3]?.[0]).not.toHaveProperty("attachments");
  expect(row().draft).toEqual(draft);
  expect(row().queue?.map(item => item.draft.text)).toEqual(["later"]);
  const turn = row().turn!;
  expect(row().lastQueuedTurn).toBe(turn);
  host.mockResolvedValueOnce({ ...terminal, turn, events: [] })
    .mockResolvedValueOnce({ ...terminal, sequence: 2, events: [{ ...completion, turn, sequence: 2 }] })
    .mockImplementationOnce(async request => ({ kind: "accepted", turn: request.id }));
  await store.refresh("a");
  await store.refresh("a");
  expect(host.mock.calls.filter(([r]) => r.action === "send")).toHaveLength(2);
  expect(row().messages.map(m => m.text)).toEqual(["next", "later"]);
  expect(row().queue).toEqual([]);
  expect(row().draft).toEqual(draft);
});

it("bounds queues per run and pauses editing while preserving the selected attachment", async () => {
  const { queue, store, host, row } = await queuedStore();
  const attachment = { name: "@a.txt:1", mime: "text/plain" as const, data: "chosen" };
  store.edit("a", { text: "review", attachments: [attachment] });
  store.enqueue("a");
  const id = row().queue![2]!.id;
  attachment.data = "replacement";
  store.changeQueued("a", id, "up");
  store.changeQueued("a", id, "up");
  store.changeQueued("a", row().queue![1]!.id, "remove");
  store.changeQueued("a", id, { text: "changed" });
  for (let i = 0; i < 7; ++i) queue("more " + i);
  expect(row().queue).toHaveLength(8);
  expect(row().draft.text).toBe("more 6");
  host.mockResolvedValueOnce(terminal);
  await store.refresh("a");
  expect(host).toHaveBeenCalledTimes(3);
  host.mockImplementationOnce(async request => ({ kind: "accepted", turn: request.id }));
  await Promise.all([store.resumeQueue("a"), store.resumeQueue("a")]);
  expect(host).toHaveBeenCalledTimes(4);
  expect(host.mock.calls[3]?.[0]).toMatchObject({ text: "changed", attachments: [{ data: "chosen" }] });
  expect(row().draft.text).toBe("more 6");
});

it("pauses on missing, conflicting or unsafe completion evidence", async () => {
  for (const reply of [
    { ...snapshot, events: [] }, { ...terminal, gap: true }, { ...terminal, disconnected: true },
    { ...terminal, pendingActionId: "edit" }, { ...terminal, generation: 4 },
    { ...terminal, events: [{ ...completion, turn: "other" }] },
    ...(["cancelled", "error", "permission", "completed"] as const).map(type => ({
      ...terminal, sequence: 2, events: [{ ...completion, type }, { ...completion, sequence: 2 }],
    })),
  ]) {
    const { store, host, row } = await queuedStore();
    host.mockResolvedValueOnce(reply);
    await store.refresh("a");
    expect(row().queuePaused).toBe(true);
    expect(row().queue).toHaveLength(2);
    expect(host).toHaveBeenCalledTimes(3);
  }
});

it("never replays a queued send after a lost acknowledgement or matching late evidence", async () => {
  const { store, host, row } = await queuedStore();
  host.mockResolvedValueOnce(terminal).mockRejectedValueOnce(new Error("lost"));
  await store.refresh("a");
  const turn = host.mock.calls[3]![0].id;
  expect(row().uncertainTurn).toBe(turn);
  expect(row().queue?.map(q => q.draft.text)).toEqual(["later"]);
  await store.resumeQueue("a");
  host.mockResolvedValueOnce({ ...terminal, sequence: 2, events: [{ ...completion, turn, sequence: 2 }] });
  await store.refresh("a");
  expect(row().uncertainTurn).toBeUndefined();
  expect(row().queuePaused).toBe(true);
  expect(host.mock.calls.filter(([r]) => r.action === "send")).toHaveLength(1);
});

it("pauses on reconnect, stop, changed catalog or a rejected attachment", async () => {
  for (const signal of ["reconnect", "cancel", "revision", "projectChanged"]) {
    const { store, host, row } = await queuedStore();
    if (signal === "cancel") {
      host.mockResolvedValueOnce({ kind: "accepted", turn: "first" });
      await store.act("a", "cancel", { generation: 3, turn: "first" });
    }
    if (signal === "revision") host.mockResolvedValueOnce({ ...terminal, catalogRevision: "2" }).mockResolvedValueOnce({ ...catalog, revision: "2", entries: [] });
    else host.mockResolvedValueOnce(terminal);
    if (signal === "projectChanged") host.mockResolvedValueOnce({ kind: "unsupported", reason: "projectChanged" });
    await store.refresh("a", signal === "reconnect" ? "reconnect" : undefined);
    expect(row().queuePaused).toBe(true);
    expect(row().queue?.[0]?.draft.text).toBe("next");
    expect(host.mock.calls.filter(([r]) => r.action === "send")).toHaveLength(signal === "projectChanged" ? 1 : 0);
  }
});

it("uses the live queue after a slow poll and never sends a removed draft", async () => {
  const { store, host, row } = await queuedStore();
  let complete!: (result: WorkspaceReply) => void;
  host.mockReturnValueOnce(new Promise(done => { complete = done; }));
  const poll = store.refresh("a");
  store.changeQueued("a", row().queue![0]!.id, "remove");
  store.changeQueued("a", row().queue![0]!.id, { text: "editing" });
  complete(terminal);
  await poll;
  expect(host).toHaveBeenCalledTimes(3);
  expect(row().queuePaused).toBe(true);
  expect(row().queue?.map(item => item.draft.text)).toEqual(["editing"]);
});

it("retires a mismatched queued acknowledgement without treating it as accepted", async () => {
  const { store, host, row } = await queuedStore();
  host.mockResolvedValueOnce(terminal).mockResolvedValueOnce({ kind: "accepted", turn: "foreign" });
  await store.refresh("a");
  expect(row().queuePaused).toBe(true);
  expect(row().uncertainTurn).toBe(host.mock.calls[3]![0].id);
  expect(row().turn).toBeUndefined();
  expect(row().queue?.map(item => item.draft.text)).toEqual(["later"]);
});

it("cannot release another run’s queue or retain it after account invalidation", async () => {
  const { store, host, row } = await queuedStore();
  store.add({ ...run, run: "b" }, folder, "muse", { text: "" });
  host.mockResolvedValueOnce({ ...terminal, run: "b", events: [{ ...completion, run: "b" }] })
    .mockResolvedValueOnce({ ...catalog, provider: "muse", entries: [] });
  await store.refresh("b");
  expect(row().run).toBe("b");
  expect(store.snapshot()[1]?.queue).toHaveLength(2);
  expect(host.mock.calls.some(([r]) => r.action === "send")).toBe(false);
  host.mockResolvedValueOnce({ kind: "unsupported", reason: "accountChanged" }).mockResolvedValue({ kind: "closed" });
  await store.refresh("a");
  expect(store.snapshot()).toEqual([]);
});

async function planningStore() {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce({ kind: "accepted", turn: "first" })
    .mockResolvedValueOnce({ ...terminal, sequence: 3, events: [
      { ...completion, type: "text", text: "First " }, { ...completion, type: "text", sequence: 2, text: "plan" },
      { ...completion, sequence: 3 },
    ] }).mockResolvedValueOnce({ ...catalog, entries: [] });
  const store = new WorkspaceStore(host);
  store.add({ ...run, mode: "plan" }, folder, "codex", { text: "Propose" }, { account: "Test" });
  await Promise.resolve();
  await store.refresh("a");
  return { store, host };
}

it("executes only an explicitly approved current plan, once, under a new run", async () => {
  const { store, host } = await planningStore();
  host.mockResolvedValueOnce({ kind: "started", run: "b", generation: 4, mode: "execute" });
  await store.executePlan("a", "old", "obsolete");
  await store.executePlan("a", "first", " ");
  await store.executePlan("a", "first", "é".repeat(32769));
  expect(host).toHaveBeenCalledTimes(3);
  const text = "  Edited plan\nOnly this file.\n";
  const execute = () => store.executePlan("a", "first", text);
  await Promise.all([execute(), execute()]);
  await execute();
  expect(host).toHaveBeenCalledTimes(4);
  const request = host.mock.calls[3]![0];
  expect(request).toMatchObject({ action: "executePlan", turn: "first", run: "a", generation: 3, text });
  expect(store.snapshot()[0]).toMatchObject({ run: "b", generation: 4, mode: "execute", provider: "codex", folder, account: "Test",
    turn: request.id, messages: [{ turn: request.id, text, skill: false }] });
  expect(store.snapshot()[1]?.executedPlan).toEqual({ turn: "first", run: "b" });
});

it("blocks a previous revision when a new turn starts or the execution reply is uncertain", async () => {
  const { store, host } = await planningStore();
  host.mockResolvedValueOnce({ kind: "accepted", turn: "second" });
  store.edit("a", { text: "Revise" });
  await store.send("a");
  await store.executePlan("a", "first", "obsolete");
  expect(host).toHaveBeenCalledTimes(4);
  const second = await planningStore();
  second.host.mockRejectedValueOnce(new Error("lost"));
  await second.store.executePlan("a", "first", "approved");
  await second.store.executePlan("a", "first", "approved");
  expect(second.store.snapshot()[0]?.uncertainPlan).toBe("first");
  expect(second.host).toHaveBeenCalledTimes(4);
});

it("cleans up a late execution acknowledgement after account disposal", async () => {
  const { store, host } = await planningStore();
  let finish!: (result: WorkspaceReply) => void;
  host.mockReturnValueOnce(new Promise(resolve => { finish = resolve; })).mockResolvedValue({ kind: "closed" });
  const approval = store.executePlan("a", "first", "approved");
  store.dispose();
  finish({ kind: "started", run: "new", generation: 4 });
  await approval;
  expect(store.snapshot()).toEqual([]);
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "close", run: "new", generation: 4 }));
});

it.each(["claude-code", "codex", "muse"] as const)("binds a revision to the %s run and preserves the unsent draft", async provider => {
  const host = vi.fn<WorkspaceSession>(async request => ({ kind: "accepted", turn: request.id }));
  const store = new WorkspaceStore(host);
  store.add(run, folder, provider, { text: "" });
  store.edit(run.run, { text: "Unsent" });
  const input = { version: "snapshot", line: 2, side: "after" as const, text: "Revise this", path: "src/notes.ts" };
  expect(await store.requestRevision(run.run, input)).toBe(true);
  expect(await store.requestRevision(run.run, input)).toBe(false);
  expect(host).toHaveBeenCalledTimes(1);
  expect(host).toHaveBeenCalledWith(expect.objectContaining({ action: "requestRevision", run: run.run, generation: run.generation, ...input }));
  expect(store.snapshot()[0]?.draft.text).toBe("Unsent");
  expect(store.snapshot()[0]?.messages.at(-1)?.turn).toBe(host.mock.calls[0]![0].id);
});

it("prevents duplicate comments after a lost revision acknowledgement", async () => {
  const host = vi.fn<WorkspaceSession>().mockRejectedValue(new Error("Disconnected"));
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "" });
  const input = { version: "snapshot", line: 1, side: "before" as const, text: "Check", path: "notes.ts" };
  expect(await store.requestRevision(run.run, input)).toBe(false);
  expect(store.snapshot()[0]?.uncertainTurn).toBe(host.mock.calls[0]![0].id);
  expect(await store.requestRevision(run.run, input)).toBe(false);
  expect(host).toHaveBeenCalledTimes(1);
});

it("allows explicit approval again after a definite launch refusal", async () => {
  const { store, host } = await planningStore();
  host.mockResolvedValueOnce({ kind: "unsupported", reason: "busy" })
    .mockResolvedValueOnce({ kind: "started", run: "b", generation: 4, mode: "execute" });
  await store.executePlan("a", "first", "approved");
  expect(host).toHaveBeenCalledTimes(4);
  expect(await store.executePlan("a", "first", "revised")).toBe("b");
  expect(host).toHaveBeenCalledTimes(5);
});

it.each(["claude-code", "codex", "muse"] as const)("keeps the %s queue when the window comes back to the same account", async provider => {
  const { store, host, row } = await queuedStore(provider);
  host.mockResolvedValueOnce({ ...snapshot, turn: "first", events: [] });
  await store.verifyAccounts();
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "reconnect" }));
  expect(row()).toMatchObject({ queuePaused: false, busy: false });
  // The check can also be the read that sees the agent finish.
  host.mockResolvedValueOnce(terminal).mockImplementationOnce(async request => ({ kind: "accepted", turn: request.id }));
  const check = store.verifyAccounts();
  host.mockImplementationOnce(async () => ({ ...snapshot, sequence: 1, turn: row().turn, events: [] }));
  await store.verifyAccounts(); // a second return to the window while the first check runs
  await check;
  await vi.waitFor(() => expect(row().busy).toBe(false));
  expect(host.mock.calls.filter(([r]) => r.action === "send").map(([r]) => "text" in r && r.text)).toEqual(["next"]);
  expect(row()).toMatchObject({ queuePaused: false, queue: [{ draft: { text: "later" } }] });
});

it("still pauses when the check finds a problem, and keeps a pause", async () => {
  const problems: (WorkspaceReply | Error)[] = [new Error("lost"), { ...snapshot, turn: "first", events: [], gap: true },
    { ...snapshot, turn: "first", events: [], disconnected: true }, { ...snapshot, turn: "first", events: [], pendingActionId: "edit" },
    { kind: "unsupported", reason: "unavailable" }, { ...snapshot, sequence: 1, events: [{ ...completion, type: "error" }] }];
  for (const problem of problems) {
    const { store, host, row } = await queuedStore();
    if (problem instanceof Error) host.mockRejectedValueOnce(problem);
    else host.mockResolvedValueOnce(problem);
    await store.verifyAccounts();
    expect(row()).toMatchObject({ queuePaused: true, queue: [{}, {}] });
    expect(host).toHaveBeenCalledTimes(3);
  }
  const { store, host, row } = await queuedStore();
  store.pauseQueue("a");
  host.mockResolvedValueOnce(terminal);
  await store.verifyAccounts();
  expect(row().queuePaused).toBe(true);
  expect(host).toHaveBeenCalledTimes(3);
});

it("sends queued messages while their conversations are not on screen", async () => {
  vi.useFakeTimers();
  try {
    const { store, host, row } = await queuedStore();
    store.changeQueued("a", row().queue![1]!.id, "remove");
    host.mockResolvedValueOnce({ ...snapshot, run: "b", turn: "first", events: [] }).mockResolvedValueOnce({ ...catalog, entries: [] });
    store.add({ ...run, run: "b" }, folder, "codex", { text: "" });
    await store.refresh("b");
    store.edit("b", { text: "for b" });
    store.enqueue("b");
    let done = false, serving = false;
    const sent: unknown[] = [];
    // Like the native host: one request at a time, and a busy reply to the rest.
    host.mockImplementation(async request => {
      const own = "run" in request ? request.run! : "";
      if (serving) return { kind: "unsupported", reason: "busy" };
      serving = true;
      await new Promise(resolve => setTimeout(resolve, 100));
      serving = false;
      if (request.action === "send") { sent.push([own, request.text]); return { kind: "accepted", turn: request.id }; }
      return done ? { ...terminal, run: own, events: [{ ...completion, run: own }] } : { ...snapshot, run: own, turn: "first", events: [] };
    });
    host.mockClear();
    await vi.advanceTimersByTimeAsync(2100);
    expect(host).toHaveBeenCalledTimes(2);
    done = true;
    // Another conversation keeps the host busy when the reads and the sends come.
    await vi.advanceTimersByTimeAsync(1390);
    serving = true;
    await vi.advanceTimersByTimeAsync(300);
    serving = false;
    await vi.advanceTimersByTimeAsync(1750);
    serving = true;
    await vi.advanceTimersByTimeAsync(700);
    serving = false;
    await vi.advanceTimersByTimeAsync(2000);
    expect(store.snapshot().some(r => r.queuePaused || r.error || r.refreshingFailed)).toBe(false);
    expect(sent.sort()).toEqual([["a", "next"], ["b", "for b"]]);
    // Nothing is left to release, so nothing is read.
    host.mockClear();
    await vi.advanceTimersByTimeAsync(9000);
    expect(host).not.toHaveBeenCalled();
    store.edit("a", { text: "again" });
    store.enqueue("a");
    store.pauseQueue("a");
    await vi.advanceTimersByTimeAsync(9000);
    expect(host).not.toHaveBeenCalled();
    store.dispose();
    await vi.advanceTimersByTimeAsync(100);
    expect(vi.getTimerCount()).toBe(0);
  } finally { vi.useRealTimers(); }
});

it("keeps the queue when the host is busy as the features are read", async () => {
  vi.useFakeTimers();
  try {
    const { store, host, row } = await queuedStore();
    host.mockResolvedValueOnce({ ...terminal, sequence: 2, events: [{ ...completion, type: "capabilities", sequence: 1 }, { ...completion, sequence: 2 }] })
      .mockResolvedValueOnce({ kind: "unsupported", reason: "busy" })
      .mockResolvedValueOnce({ kind: "unsupported", reason: "busy" }).mockImplementationOnce(async request => ({ kind: "accepted", turn: request.id }));
    await store.refresh("a");
    // Both requests found the host busy. The message is tried again, and a click goes first.
    expect(row()).toMatchObject({ busy: false, queuePaused: false, queue: [{}, {}] });
    await vi.advanceTimersByTimeAsync(500);
    expect(host.mock.calls.filter(([r]) => r.action === "send")).toHaveLength(2);
    expect(row()).toMatchObject({ queuePaused: false, queue: [{ draft: { text: "later" } }] });
  } finally { vi.useRealTimers(); }
});

// A host for a project that holds README.md alone.
function projectHost() {
  return vi.fn<WorkspaceSession>().mockImplementation(async request => request.action === "checkFiles"
    ? { kind: "files", present: request.paths.map(path => path === "README.md") }
    : request.action === "send" ? { kind: "accepted", turn: request.id } : { kind: "unsupported", reason: "busy" });
}
const sentTexts = (host: ReturnType<typeof projectHost>) => host.mock.calls.flatMap(([r]) => r.action === "send" ? [r.text] : []);
const settled = () => new Promise(resolve => setTimeout(resolve));

it.each(["claude-code", "codex", "muse"] as const)("holds a %s message only for words that name a project file", async provider => {
  const host = projectHost();
  const store = new WorkspaceStore(host);
  const plain = ["Update @types/node to version 22", "Add @Injectable to the user service", "Fix the @media query in app.css",
    "Install @tanstack/react-query and use it", "Add @Injectable() to the user service", "Ask @dana about the release"];
  for (const [i, text] of plain.entries()) store.add({ ...run, run: "r" + i }, folder, provider, { text });
  await settled();
  expect(sentTexts(host)).toEqual(plain);

  store.add(run, folder, provider, { text: "Check @README.md:1-2" });
  await settled();
  const row = () => store.snapshot().find(r => r.run === "a")!;
  expect(sentTexts(host)).toEqual(plain);
  expect(row()).toMatchObject({ busy: false, draft: { text: "Check @README.md:1-2" }, error: expect.stringContaining("README.md is a file in this project") });
  store.edit("a", { ...row().draft, asText: ["@README.md:1-2"] });
  expect(row().error).toBeUndefined();
  await store.send("a");
  expect(sentTexts(host).at(-1)).toBe("Check @README.md:1-2");

  store.add({ ...run, run: "b" }, folder, provider, { text: "Check @READ.md:1-2" });
  await settled();
  expect(store.snapshot()[0]?.error).toContain("READ.md wasn’t found in this project");
});

it("keeps a message it couldn’t check, and says why", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "unsupported", reason: "projectChanged" });
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "Update @types/node" });
  await settled();
  expect(host).toHaveBeenCalledTimes(1);
  expect(store.snapshot()[0]).toMatchObject({ busy: false, draft: { text: "Update @types/node" }, error: expect.stringContaining("project changed") });
  host.mockRejectedValue(new Error("lost"));
  await store.send("a");
  // Nothing was sent, so delivery is not in doubt.
  expect(store.snapshot()[0]?.uncertainTurn).toBeUndefined();
});

it("checks a queued message while the developer is there, and again after an edit", async () => {
  const host = projectHost();
  const store = new WorkspaceStore(host);
  store.add(run, folder, "codex", { text: "First" });
  await settled();
  const row = () => store.snapshot()[0]!;
  store.edit("a", { text: "Read @README.md" });
  await store.enqueue("a");
  expect(row().queue ?? []).toHaveLength(0);
  expect(row().error).toContain("README.md is a file");
  store.edit("a", { text: "Update @types/node" });
  await store.enqueue("a");
  expect(row()).toMatchObject({ busy: false, draft: { text: "" }, queue: [{ draft: { text: "Update @types/node" } }], queuePaused: false });

  const id = row().queue![0]!.id;
  store.changeQueued("a", id, { text: "Update @README.md" });
  await store.resumeQueue("a");
  expect(row()).toMatchObject({ busy: false, queuePaused: true, error: expect.stringContaining("README.md is a file") });
  store.changeQueued("a", id, { text: "Update @README.md", asText: ["@README.md"] });
  store.changeQueued("a", id, { text: "Please update @README.md" });
  await store.resumeQueue("a");
  expect(row()).toMatchObject({ queuePaused: false, error: undefined });
  const turn = row().turn!;
  host.mockResolvedValueOnce({ ...snapshot, sequence: 1, events: [{ run: "a", generation: 3, sequence: 1, turn, type: "completed", text: "" }] });
  host.mockResolvedValueOnce({ kind: "unsupported", reason: "busy" });
  await store.refresh("a");
  expect(sentTexts(host)).toEqual(["First", "Please update @README.md"]);
});
