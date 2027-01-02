// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { TimelineListDoc, TimelineRawDoc } from "../cli/timeline-types";
import type { TimelineFilters } from "../cli/types";
import { fakeCli, renderWith, fail } from "../testing/harness";
import { action, activityDoc, activityId, captured, check as governance, listDoc, markerGroup, markerItem, TIMELINE_REF, TIMELINE_SNAPSHOT, turn } from "../testing/timeline-documents";
import SessionTimeline, { type TimelineView } from "./SessionTimeline";

/**
 * The timeline as the session page shows it: the toolbar owns the Show choice, the search and the
 * filters (neither on the raw trace) and passes them in. Stood in for here by native selects and a
 * search form; the toolbar itself passes the raw trace no filters, and so does this.
 */
function Host(props: { sessionRef: string; provider?: string; projectRoot?: string }) {
  const [view, setView] = useState<TimelineView>("all");
  const [draft, setDraft] = useState("");
  const [query, setQuery] = useState("");
  const [filters, setFilters] = useState<TimelineFilters>({});
  return (
    <>
      <select aria-label="Show" value={view} onChange={(event) => setView(event.target.value as TimelineView)}>
        <option value="all">All Activity</option>
        <option value="attention">Needs Attention</option>
        <option value="blocked">Blocked</option>
        <option value="changes">Changes</option>
        <option value="raw">Raw Trace</option>
      </select>
      <select aria-label="Kind" value={filters.kind ?? ""} onChange={(event) => setFilters(({ kind: _, ...rest }) => (event.target.value ? { ...rest, kind: "tool" } : rest))}>
        <option value="">All kinds</option>
        <option value="tool">Tool</option>
      </select>
      <select aria-label="Catalyst decision" value={filters.verdict ?? ""} onChange={(event) => setFilters(({ verdict: _, ...rest }) => (event.target.value ? { ...rest, verdict: "block" } : rest))}>
        <option value="">All Decisions</option>
        <option value="block">Blocked</option>
      </select>
      <form role="search" onSubmit={(event) => { event.preventDefault(); setQuery(draft); }}>
        <input type="search" value={draft} onChange={(event) => setDraft(event.target.value)} />
      </form>
      <SessionTimeline {...props} view={view} onViewChange={(next) => setView(next)} query={view === "raw" ? "" : query} filters={view === "raw" ? {} : filters} onClearFilters={() => setFilters({})} />
    </>
  );
}
const showView = (view: TimelineView) => fireEvent.change(screen.getByRole("combobox", { name: "Show" }), { target: { value: view } });
const pick = (filter: "Kind" | "Catalyst decision", value: string) => fireEvent.change(screen.getByRole("combobox", { name: filter }), { target: { value } });

const golden = (name: string) => JSON.parse(readFileSync(join(__dirname, `../cli/__fixtures__/timeline__${name}.json.golden`), "utf8"));
const at = (minute: number) => `2026-11-18T16:${String(minute).padStart(2, "0")}:00Z`;
const listing = action(1, at(1), "Bash", '{"command":"ls /repo/src"}', "ok");
const whereami = action(2, at(2), "Bash", '{"command":"pwd"}', "ok");
const blocked = action(3, at(3), "Write", '{"file_path":"/repo/x.ts"}', "blocked");
const compact = markerItem(4, at(9), { kind: "compact", trigger: "auto" });
const list: TimelineListDoc = listDoc([
  turn([listing, whereami, blocked], { goal: "Tidy up", model: "claude-opus-5-5", entries: [{ kind: "reply", at: at(5), activity_id: activityId(20), text: "All tidy." }], summary: { blocked: 1 } }),
  markerGroup(compact),
], [listing, whereami, blocked, compact]);
const detailOf = (item: typeof listing) => activityDoc(item, { input: captured(item.preview ?? "") });
const check = { ...golden("snapshot"), session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT };
const base = `timeline --session-ref ${TIMELINE_REF}`;
const frozen = `${base} --snapshot ${TIMELINE_SNAPSHOT}`;
// The conversation opens on its newest page; a fresh read takes a snapshot, a filtered one reuses it.
const newest = `${base} --from-end`;
const frozenNewest = `${frozen} --from-end`;
const detailKey = (item: typeof listing) => `${frozen} --activity-id ${item.activity_id}`;
const reply = (value: unknown) => ({ lines: [JSON.stringify(value)] });
const rowOf = (name: RegExp) => screen.findByRole("button", { name });
/** A row that needs a look opens in place; its Open Full Detail opens the detail, with focus to come back to the row. */
function openFull(row: HTMLElement) {
  fireEvent.click(row);
  fireEvent.click(within(row.closest('[data-slot="problem"]') as HTMLElement).getByRole("button", { name: "Open full detail" }));
}
// What scrolling would report: the conversation's top edge coming into view.
let watching: { callback: IntersectionObserverCallback; target: Element }[] = [];
beforeEach(() => {
  watching = [];
  vi.stubGlobal("IntersectionObserver", class {
    readonly callback: IntersectionObserverCallback;
    constructor(callback: IntersectionObserverCallback) { this.callback = callback; }
    observe(target: Element) { watching.push({ callback: this.callback, target }); }
    disconnect() { watching = watching.filter((w) => w.callback !== this.callback); }
    unobserve() {}
    takeRecords() { return []; }
  });
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });
/** The part of the timeline that scrolls; the view tabs and search sit above it. */
function scrollRegion() {
  return screen.getByLabelText("Session activity timeline").querySelector<HTMLElement>('[data-slot="timeline-scroll"]')!;
}
/** The watcher on the log's top edge, not the ones on rows that load their reason as they come into view. */
const topEdge = () => watching.filter((w) => w.target.matches('[data-slot="timeline-older"]')).at(-1);
async function reachTop() {
  await waitFor(() => expect(topEdge()).toBeTruthy());
  await act(async () => { topEdge()!.callback([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver); });
}
// The timeline listens for window focus from an effect that runs only once its rows have rendered, so
// a row can be on screen before the listener exists. The app provider registers its own focus
// listener at mount, before render() returns; any focus registration after that is the timeline's.
function timelineListening() {
  const added = vi.spyOn(window, "addEventListener");
  return async () => {
    try {
      await waitFor(() => expect(added.mock.calls.some(([type]) => type === "focus")).toBe(true));
    } finally {
      added.mockRestore();
    }
  };
}
const show = (cli: ReturnType<typeof fakeCli>, provider = "claude-code") => renderWith(<Host sessionRef={TIMELINE_REF} provider={provider} projectRoot="/repo" />, cli);
async function dismiss(dialog: HTMLElement, how: string) {
  await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
  if (how === "Escape") fireEvent.keyDown(dialog, { key: "Escape" });
  else {
    const overlay = document.querySelector<HTMLElement>('[data-slot="dialog-overlay"]')!;
    fireEvent.pointerDown(overlay, { button: 0, pointerType: "mouse" });
    fireEvent.pointerUp(overlay, { button: 0, pointerType: "mouse" });
    fireEvent.click(overlay);
  }
}

describe("session timeline", () => {
  it("opens the session review without retrying an uncertain transfer", async () => {
    const onOpenGoal = vi.fn();
    const cli = fakeCli({ [newest]: reply(list) });
    renderWith(<SessionTimeline sessionRef={TIMELINE_REF} onOpenGoal={onOpenGoal}
      transferReview={{ status: "uncertain", expires_at: "2000-01-01T00:00:00Z" }} />, cli);
    const review = await screen.findByRole("region", { name: "Transfer review" });
    expect(review.textContent).toContain("Do not retry");
    expect(within(review).getAllByRole("button")).toHaveLength(1);
    fireEvent.click(within(review).getByRole("button", { name: "Open Goal & rules" }));
    expect(onOpenGoal).toHaveBeenCalledOnce();
    expect(cli.argsOf()).toEqual([newest]);
  });

  it("reads the conversation, loads a detail by identity, and sends search through stdin", async () => {
    const cli = fakeCli({ [newest]: reply(list), [detailKey(blocked)]: reply(detailOf(blocked)), [`${frozenNewest} --query-stdin`]: reply(list) });
    show(cli);
    openFull(await rowOf(/x\.ts/));
    const dialog = await screen.findByRole("dialog", { name: "Write" });
    await within(dialog).findByRole("heading", { name: "Input and output" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close detail" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "private-search-tail" } });
    fireEvent.submit(screen.getByRole("search"));
    await waitFor(() => expect(cli.calls.at(-1)?.stdin).toBe('{"query":"private-search-tail"}'));
    expect(cli.argsOf().join(" ")).not.toContain("private-search-tail");
    expect(cli.argsOf().some((a) => a.startsWith("trace "))).toBe(false);
  });

  it("fills the page content width with one conversation column, with its controls left to the session toolbar", async () => {
    show(fakeCli({ [newest]: reply(list) }));
    await rowOf(/x\.ts/);
    const timeline = screen.getByRole("region", { name: "Session activity timeline" });
    const column = timeline.querySelector('[data-slot="timeline-panels"] > div')!;
    expect(column.classList.contains("w-full")).toBe(true);
    // No view tabs, switch, search or pop-up of its own: the toolbar's Show and search drive it.
    expect(timeline.querySelector('[data-slot="timeline-controls"]')).toBeNull();
    for (const role of ["tab", "switch", "searchbox", "combobox"] as const) expect(within(timeline).queryAllByRole(role)).toEqual([]);
    expect(screen.queryByText("Advanced")).toBeNull();
    for (const text of ["Evidence coverage", "Frozen view", "activities", "Usage", "evidence records"]) expect(timeline.textContent, text).not.toContain(text);
    // Oldest first: the turn, then the compaction after it.
    expect(screen.getByText(/Tidy the timeline/).compareDocumentPosition(screen.getByText("Earlier conversation summarized")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    // A log, not a chat: the agent's prose stays in the detail.
    expect(screen.queryByText("All tidy.")).toBeNull();
    expect(screen.getByText("3 actions · 1 blocked")).toBeTruthy();
  });

  it("names the session's own agent", async () => {
    const denied = action(5, at(4), "Bash", '{"command":"git push"}', "denied");
    const doc = listDoc([turn([denied], { entries: [{ kind: "stop", at: at(6), activity_id: activityId(21), question: "the push", reached: true }] })], [denied]);
    const view = show(fakeCli({ [newest]: reply(doc) }), "muse");
    expect((await screen.findAllByText(/Denied by Muse Code/)).length).toBeGreaterThan(0);
    expect(screen.getByText("Catalyst stopped the turn")).toBeTruthy();
    expect(screen.getByText(/It asked: “the push”/)).toBeTruthy();
    view.unmount();
    show(fakeCli({ [newest]: reply(doc) }), "claude-code");
    expect((await screen.findAllByText(/Denied by Claude Code/)).length).toBeGreaterThan(0);
  });

  it("asks the CLI for what needs attention and shows only those rows", async () => {
    const attention = listDoc([turn([blocked], { summary: { actions: 3, blocked: 1 } })], [blocked]);
    const cli = fakeCli({ [newest]: reply(list), [`${frozenNewest} --attention`]: reply(attention), [`${frozenNewest} --attention --query-stdin`]: reply(attention) });
    show(cli);
    await rowOf(/x\.ts/);
    showView("attention");
    await waitFor(() => expect(cli.argsOf()).toContain(`${frozenNewest} --attention`));
    await waitFor(() => expect(screen.queryByText("Earlier conversation summarized")).toBeNull());
    expect(screen.queryByText("All tidy.")).toBeNull();
    expect(screen.getByRole("button", { name: /x\.ts/ })).toBeTruthy();
    expect(screen.getByText("3 actions · 1 blocked")).toBeTruthy();
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "x.ts" } });
    fireEvent.submit(screen.getByRole("search"));
    await waitFor(() => expect(cli.calls.at(-1)).toEqual({ args: `${frozenNewest} --attention --query-stdin`.split(" "), stdin: '{"query":"x.ts"}' }));
  });

  it("returns focus to the clicked row even when activation did not pre-focus it", async () => {
    const cli = fakeCli({ [newest]: reply(list), [detailKey(blocked)]: reply(detailOf(blocked)) });
    show(cli);
    const row = await rowOf(/x\.ts/);
    expect(document.activeElement).not.toBe(row);
    openFull(row);
    const dialog = await screen.findByRole("dialog", { name: "Write" });
    await within(dialog).findByRole("heading", { name: "Input and output" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Close detail" }));
    await waitFor(() => expect(document.activeElement).toBe(row));
    expect(row.isConnected).toBe(true);
  });

  it.each(["Escape", "a click outside"])("opens a row inside a folded run and returns focus to it on %s", async (how) => {
    const cli = fakeCli({ [newest]: reply(list), [detailKey(whereami)]: reply(detailOf(whereami)) });
    show(cli);
    fireEvent.click(await screen.findByRole("button", { name: /2 other actions: running commands/ }));
    // The row inside the fold, not the fold's own line, which names pwd among its targets.
    const row = screen.getAllByRole("button", { name: /pwd/ }).at(-1)!;
    fireEvent.click(row);
    const dialog = await screen.findByRole("dialog", { name: "Bash" });
    await within(dialog).findByRole("heading", { name: "Input and output" });
    await dismiss(dialog, how);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(document.activeElement).toBe(row));
    expect(row.getAttribute("aria-expanded")).toBe("false");
  });

  it("keeps the conversation behind the modal out of reach until it closes", async () => {
    const first = { ...list, page: { ...list.page, previous_cursor: "cursor_older", total: 30 } };
    const cli = fakeCli({ [newest]: reply(first), [detailKey(blocked)]: reply(detailOf(blocked)) });
    show(cli);
    openFull(await rowOf(/x\.ts/));
    const dialog = await screen.findByRole("dialog", { name: "Write" });
    expect(screen.queryByRole("button", { name: "Load earlier activity" })).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close detail" }));
    expect(await screen.findByRole("button", { name: "Load earlier activity" })).toBeTruthy();
  });

  it.each([false, true])("keeps rows and optional detail stable until New activity is activated (detail=%s)", async (open) => {
    const next = { ...list, snapshot: "fresh_snapshot" };
    const cli = fakeCli({ [newest]: [reply(list), reply(next)], [`${base} --check-snapshot ${TIMELINE_SNAPSHOT}`]: reply({ ...check, has_new_evidence: true }), [detailKey(blocked)]: reply(detailOf(blocked)) });
    show(cli);
    const listening = timelineListening();
    const row = await rowOf(/x\.ts/);
    await listening();
    if (open) { openFull(row); await screen.findByRole("heading", { name: "Input and output" }); }
    const container = scrollRegion();
    container.scrollTop = 140;
    fireEvent.focus(window);
    if (open) {
      // The modal stays on the activity it opened; the conversation behind it does not change.
      await waitFor(() => expect(cli.argsOf()).toContain(`${base} --check-snapshot ${TIMELINE_SNAPSHOT}`));
      expect(screen.getByRole("heading", { name: "Input and output" })).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Close detail" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    }
    const refresh = await screen.findByRole("button", { name: "Show new activity" });
    expect(screen.getByRole("button", { name: /x\.ts/ })).toBe(row);
    expect(container.scrollTop).toBe(140);
    expect(cli.argsOf().filter((a) => a === newest)).toHaveLength(1);
    fireEvent.click(refresh);
    await waitFor(() => expect(cli.argsOf().filter((a) => a === newest)).toHaveLength(2));
  });

  it("never reads Raw Trace against an old boundary while a fresh snapshot is loading", async () => {
    const fresh = { ...list, snapshot: "fresh_snapshot" };
    const raw = { ...golden("raw"), session_ref: TIMELINE_REF, snapshot: fresh.snapshot };
    const freshRaw = `${base} --snapshot ${fresh.snapshot} --raw`;
    const cli = fakeCli({
      [newest]: [reply(list), reply(fresh)],
      [`${base} --check-snapshot ${TIMELINE_SNAPSHOT}`]: reply({ ...check, has_new_evidence: true }),
      [freshRaw]: reply(raw),
    });
    const releaseFresh = cli.holdCall(newest, 1);
    show(cli);
    const listening = timelineListening();
    await rowOf(/x\.ts/);
    await listening();
    fireEvent.focus(window);
    fireEvent.click(await screen.findByRole("button", { name: "Show new activity" }));
    await waitFor(() => expect(cli.argsOf().filter((args) => args === newest)).toHaveLength(2));
    // Raw Trace chosen mid-refresh reads the newest conversation for its own snapshot first.
    showView("raw");
    await waitFor(() => expect(cli.argsOf()).toContain(freshRaw));
    expect(await screen.findByRole("table", { name: "Technical log" })).toBeTruthy();
    releaseFresh();
    expect(cli.argsOf()).not.toContain(`${frozen} --raw`);
    expect(cli.argsOf()).not.toContain(`${base} --raw`);
  });

  it("shows the coding agent's final allowance and the original workflow denial without claiming execution", async () => {
    const approved = action(30, at(12), "Bash", '{"command":"printf reviewed"}', "allowed", {
      governance: [governance("deny", { source: "catalyst" })], execution: "prevented",
      hold_outcome: { source: "catalyst", final_decision: "allow", decision: { actor: "coding_agent", outcome: "agent_proceed_once" }, retry_execution: "not_observed" },
    });
    const cli = fakeCli({
      [newest]: reply(listDoc([turn([approved])], [approved])),
      [detailKey(approved)]: reply(activityDoc(approved, { reason: captured("Outside the current workflow.") })),
    });
    show(cli, "codex");
    fireEvent.click(await rowOf(/printf reviewed.*Retry allowed · Coding agent/));
    const detail = await screen.findByRole("dialog");
    expect(await within(detail).findByText("Catalyst denied the original attempt.")).toBeTruthy();
    expect(within(detail).getByText("Reason: Outside the current workflow.")).toBeTruthy();
    expect(within(detail).getByText("The agent hasn’t tried again yet.")).toBeTruthy();
    expect(within(detail).queryByText("Allowed and succeeded")).toBeNull();
  });

  it("does not credit you with a chat reply that nobody confirmed", async () => {
    const released = action(32, at(16), "Bash", '{"command":"printf unconfirmed"}', "allowed", {
      governance: [governance("deny", { source: "catalyst" })], execution: "prevented",
      hold_outcome: { source: "catalyst", final_decision: "allow", decision: { actor: "developer", outcome: "developer_allow_once", confirmation: "unverified_chat" }, retry_execution: "succeeded" },
    });
    const cli = fakeCli({
      [newest]: reply(listDoc([turn([released])], [released])),
      [detailKey(released)]: reply(activityDoc(released)),
    });
    show(cli, "codex");
    fireEvent.click(await rowOf(/printf unconfirmed.*Retry allowed · Chat reply/));
    const detail = await screen.findByRole("dialog");
    expect((await within(detail).findAllByText("A chat reply allowed one retry")).length).toBeGreaterThan(0);
    expect(within(detail).getAllByText(/Not confirmed. Catalyst can’t tell who typed the reply/).length).toBeGreaterThan(0);
    expect(within(detail).queryByText("You allowed one retry in the chat")).toBeNull();
  });

  it("shows a hold the developer allowed once in chat, marking a protection bypass", async () => {
    const released = action(30, at(12), "Bash", '{"command":"printf released"}', "allowed", {
      governance: [governance("deny", { source: "catalyst" })], execution: "prevented",
      hold_outcome: { source: "catalyst", final_decision: "allow", decision: { actor: "developer", outcome: "developer_allow_once", protection_bypass: true }, retry_execution: "succeeded" },
    });
    const declined = action(31, at(14), "Bash", '{"command":"printf declined"}', "blocked", {
      governance: [governance("deny", { source: "catalyst" })], execution: "prevented",
      hold_outcome: { source: "catalyst", decision: { actor: "developer", outcome: "developer_declined" }, retry_execution: "not_observed" },
    });
    const cli = fakeCli({
      [newest]: reply(listDoc([turn([released, declined])], [released, declined])),
      [detailKey(released)]: reply(activityDoc(released)),
      [detailKey(declined)]: reply(activityDoc(declined)),
    });
    show(cli, "codex");
    fireEvent.click(await rowOf(/printf released.*Retry allowed · You/));
    const detail = await screen.findByRole("dialog");
    expect((await within(detail).findAllByText("You allowed one retry in the chat")).length).toBeGreaterThan(0);
    expect(within(detail).getAllByText("This allowed retry bypassed a Catalyst protection.").length).toBeGreaterThan(0);
    expect(within(detail).queryByText("Decision reason unavailable.")).toBeNull();
    fireEvent.keyDown(detail, { key: "Escape" });
    fireEvent.click(await rowOf(/printf declined/));
    expect((await screen.findAllByText("Declined in chat · Developer")).length).toBeGreaterThan(0);
  });

  it("keeps historical holds outside Blocked and preserves six decision submissions in Raw Trace", async () => {
    const proceed = { actor: "coding_agent", outcome: "agent_proceed_once" } as const;
    const stopped = { actor: "coding_agent", outcome: "agent_stopped" } as const;
    const holds = Array.from({ length: 8 }, (_, i) => action(30 + i, at(10 + i * 3), "Bash", `{"command":"printf hold-${i + 1}"}`, "held", {
      governance: [governance("block", { source: "personal_warn" })], execution: "prevented",
      hold_outcome: i < 6 ? { decision: i === 2 ? stopped : proceed, retry_execution: i === 0 ? "succeeded" : "not_observed" } : { retry_execution: "not_observed" },
    }));
    const matched = holds[0]!;
    const missing = holds[1]!;
    const stop = holds[2]!;
    const matchedRetry = action(40, at(12), "Bash", matched.preview, "ok");
    const unrelated = action(41, at(14), "Bash", '{"command":"printf unrelated"}', "ok");
    const items = [...holds, matchedRetry, unrelated];
    const all = listDoc([turn(items)], items);
    const filtered = listDoc([], []);
    const raw: TimelineRawDoc = {
      schema_version: 1, projection_version: 1, mode: "raw", session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT,
      rows: Array.from({ length: 6 }, (_, i) => ({
        evidence_id: `e1_${String(i + 1).padStart(64, "0")}`,
        record: { ts: at(11 + i * 3), stage: "decision.response", provider: "codex" },
        representation: { truncated: false, body_limit: 8192 },
      })),
      page: { size: 25, total: 6, next_cursor: "" }, coverage: { completeness: "complete", gaps: [] },
    };
    const cli = fakeCli({
      [newest]: reply(all), [`${frozenNewest} --verdict block`]: reply(filtered), [`${frozen} --raw`]: reply(raw),
      [detailKey(matched)]: reply(activityDoc({ ...matched, hold_outcome: { decision: { ...proceed, reason: "The command only printed a label." }, retry_execution: "succeeded" } }, {
        reason: captured("The action followed external content."), input: captured(matched.preview!),
      })),
      [detailKey(missing)]: reply(activityDoc(missing)), [detailKey(stop)]: reply(activityDoc(stop)),
    });
    show(cli, "codex");
    const missingInAll = await rowOf(/Waiting for you.*printf hold-2/);
    expect(missingInAll.querySelector('[data-slot="next-after"]')).toBeNull();
    expect(await rowOf(/printf unrelated/)).toBeTruthy();
    expect(screen.getAllByRole("button", { name: /Waiting for you.*Tried to run.*printf hold-/ })).toHaveLength(8);

    fireEvent.click(await rowOf(/Waiting for you.*printf hold-1/));
    expect(await screen.findAllByText("The action followed external content.")).toHaveLength(2);
    expect(screen.getByText("Allow once · Coding agent")).toBeTruthy();
    expect(screen.getByText("The command only printed a label.")).toBeTruthy();
    expect(screen.getByText("The matching retry succeeded.")).toBeTruthy();
    fireEvent.click(await rowOf(/Waiting for you.*printf hold-2/));
    fireEvent.click(await rowOf(/Waiting for you.*printf hold-3/));
    expect(await screen.findAllByText("The agent hasn’t tried again yet.")).toHaveLength(2);
    expect(screen.getByText("Stop · Coding agent")).toBeTruthy();

    showView("blocked");
    expect(await screen.findByText("No confirmed Catalyst blocks in the activity loaded so far.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /printf hold-/ })).toBeNull();

    fireEvent.click(screen.getByRole("button", { name: "Technical log" }));
    const trace = await screen.findByRole("table", { name: "Technical log" });
    expect(within(trace).getAllByText("decision.response")).toHaveLength(6);
    expect(screen.getByText(/6 records/)).toBeTruthy();
  });

  it("reads Raw Trace at the conversation's snapshot, with no search", async () => {
    const raw = { ...golden("raw"), session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT };
    const cli = fakeCli({ [newest]: reply(list), [`${frozen} --raw`]: reply(raw), [frozenNewest]: reply(list) });
    show(cli);
    await rowOf(/x\.ts/);
    showView("raw");
    expect(await screen.findByRole("table", { name: "Technical log" })).toBeTruthy();
    expect(cli.argsOf()).toEqual([newest, `${frozen} --raw`]);
    showView("all");
    expect(await rowOf(/x\.ts/)).toBeTruthy();
  });

  it("reads only tool calls for Changed Files, at the log's snapshot, and shows only the edits", async () => {
    const cli = fakeCli({ [newest]: reply(list), [`${frozenNewest} --kind tool`]: reply(list), [frozenNewest]: reply(list) });
    show(cli);
    await rowOf(/x\.ts/);
    showView("changes");
    // Only the files the agent changed: the edit, not the commands.
    await waitFor(() => expect(screen.queryByRole("button", { name: /pwd/ })).toBeNull());
    expect(cli.argsOf()).toEqual([newest, `${frozenNewest} --kind tool`]);
    expect(screen.getByRole("button", { name: /x\.ts/ })).toBeTruthy();
    showView("all");
    expect(await rowOf(/x\.ts/)).toBeTruthy();
  });

  it("distinguishes a failed reason lookup from a successful read with no recorded reason", async () => {
    const cli = fakeCli({ [newest]: reply(list), [detailKey(blocked)]: [
      fail("evidence_unreadable", "unreadable"), reply(activityDoc(blocked, { reason: { state: "not_recorded" } })),
    ] });
    show(cli);
    fireEvent.click(await rowOf(/x\.ts/));
    const retry = await screen.findByRole("button", { name: "Retry details" });
    expect(screen.queryByText("No reason was recorded for this one.")).toBeNull();
    fireEvent.click(retry);
    expect(await screen.findByText("No reason was recorded for this one.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Retry details" })).toBeNull();
  });

  it("shows the recorded protection category in the row and detail when the reason was private", async () => {
    const reason = "Catalyst reserves this command for the developer.";
    const item = { ...blocked, check_reason: reason };
    const history = listDoc([turn([item])], [item]);
    show(fakeCli({ [newest]: reply(history), [detailKey(item)]: reply(activityDoc(item, { reason: { state: "not_recorded" } })) }));
    const row = await rowOf(/x\.ts/);
    fireEvent.click(row);
    expect(await screen.findByText(reason, { selector: '[data-slot="problem-story"] span' })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Open full detail" }));
    expect(await within(await screen.findByRole("dialog")).findByText(`Reason: ${reason}`)).toBeTruthy();
  });

  it("reads a blocked row's recorded reason when it is opened, and shows it on the row", async () => {
    const reasoned = activityDoc(blocked, { input: captured(blocked.preview ?? ""), reason: captured("Writes outside the session's goal") });
    const cli = fakeCli({ [newest]: reply(list), [detailKey(blocked)]: reply(reasoned) });
    show(cli);
    const row = await rowOf(/x\.ts/);
    fireEvent.click(row);
    await waitFor(() => expect(cli.argsOf()).toContain(detailKey(blocked)));
    const problem = row.closest('[data-slot="problem"]') as HTMLElement;
    await waitFor(() => expect(problem.querySelector('[data-slot="why"]')?.textContent).toBe("Writes outside the session's goal"));
    expect(within(problem).getByText("Writes outside the session's goal", { selector: '[data-slot="problem-story"] span' })).toBeTruthy();
    // Read once: opening it again asks for nothing more.
    fireEvent.click(row);
    fireEvent.click(row);
    expect(cli.argsOf().filter((args) => args === detailKey(blocked))).toHaveLength(1);
  });

  it.each([
    ["local_constraints", "work/pr318 is outside the area the goal covers."],
    ["per_call", "Changing invoices does not help fix the login page."],
  ])("shows the %s warning reason in the row and its full detail", async (source, reason) => {
    const item = action(7, at(4), "Bash", "git archive HEAD", "warning", {
      governance: [{ source, verdict: "notify", applied: "", emitted: false, refused: false }],
    });
    const history = listDoc([turn([item])], [item]);
    const detail = activityDoc(item, { reason: captured(reason) });
    show(fakeCli({ [newest]: reply(history), [detailKey(item)]: reply(detail) }));
    const row = await rowOf(/git archive HEAD/);
    fireEvent.click(row);
    const story = within(row.closest('[data-slot="problem"]') as HTMLElement);
    expect(await story.findByText(reason, { selector: '[data-slot="problem-story"] span' })).toBeTruthy();
    fireEvent.click(story.getByRole("button", { name: "Open full detail" }));
    expect(await within(await screen.findByRole("dialog")).findByText(`Reason: ${reason}`)).toBeTruthy();
  });

  describe("as one continuous conversation", () => {
    const opening = action(1, at(1), "Bash", '{"command":"git status"}', "ok");
    const split = [action(2, at(2), "Bash", '{"command":"one"}', "ok"), action(3, at(3), "Bash", '{"command":"two"}', "ok")];
    const last = action(4, at(6), "Bash", '{"command":"three"}', "ok");
    const entries = [
      { kind: "message" as const, at: at(4), activity_id: activityId(10), text: "Between pages" },
      { kind: "reply" as const, at: at(8), activity_id: activityId(11), text: "Final answer" },
    ];
    const olderPage = listDoc([turn([opening], { turn_id: "turn-0", prompt: { state: "captured", text: "Start here" } }), turn(split, { entries, continued_after: true, summary: { actions: 3 } })],
      [opening, ...split], { page: { size: 25, total: 4, next_cursor: "cursor_newer" } });
    const newestPage = listDoc([turn([last], { entries, continued_before: true, summary: { actions: 3 } })], [last], { page: { size: 25, total: 4, next_cursor: "", previous_cursor: "cursor_older" } });
    const olderKey = `${frozen} --cursor cursor_older`;
    /** The timeline with its own scrolling region made to grow 100px per turn. */
    function showScrolling(cli: ReturnType<typeof fakeCli>) {
      renderWith(<Host sessionRef={TIMELINE_REF} provider="claude-code" projectRoot="/repo" />, cli);
      const pane = scrollRegion();
      Object.defineProperty(pane, "scrollHeight", { configurable: true, get: () => pane.querySelectorAll('[data-slot="timeline-log"] > *').length * 100 });
      return pane;
    }

    it("opens on the newest turn and reads older activity in above it when the top is reached", async () => {
      const cli = fakeCli({ [newest]: reply(newestPage), [olderKey]: reply(olderPage) });
      const pane = showScrolling(cli);
      expect(await rowOf(/three/)).toBeTruthy();
      expect(pane.scrollTop).toBe(100);
      expect(screen.queryByText(/Tidy the timeline/)).toBeNull();
      pane.scrollTop = 30;
      await reachTop();
      expect(await screen.findByText(/Tidy the timeline/)).toBeTruthy();
      // Everything read in went above the reader, so they are still on what they were reading.
      expect(pane.scrollTop).toBe(30 + pane.scrollHeight - 100);
      expect(document.querySelectorAll('[data-slot="turn"]')).toHaveLength(2);
      expect(screen.getByText(/Start here/)).toBeTruthy();
      expect(screen.getByText("Start of session")).toBeTruthy();
      expect(screen.getByText("Loaded earlier activity")).toBeTruthy();
      expect(screen.queryByRole("navigation", { name: "Timeline pages" })).toBeNull();
      expect(document.body.textContent).not.toMatch(/Continue[sd] (on next|from previous) page|Next page|Previous page/);
      expect(cli.argsOf()).toEqual([newest, olderKey]);
    });

    it("keeps what is shown and offers Retry when older activity cannot be read", async () => {
      const cli = fakeCli({ [newest]: reply(newestPage), [olderKey]: [fail("evidence_unreadable", "unreadable"), reply(olderPage)] });
      showScrolling(cli);
      await rowOf(/three/);
      await reachTop();
      expect(await screen.findByText("Couldn't load earlier activity.")).toBeTruthy();
      expect(screen.getByRole("button", { name: /three/ })).toBeTruthy();
      fireEvent.click(screen.getByRole("button", { name: "Retry" }));
      expect(await screen.findByText(/Tidy the timeline/)).toBeTruthy();
      expect(screen.queryByText("Couldn't load earlier activity.")).toBeNull();
    });

    it("starts a search at its newest match and drops an older page still loading for the view before", async () => {
      const match = action(9, at(7), "Grep", '{"pattern":"needle"}', "ok");
      const cli = fakeCli({ [newest]: reply(newestPage), [olderKey]: reply(olderPage), [`${frozenNewest} --query-stdin`]: reply(listDoc([turn([match])], [match])) });
      const release = cli.hold(olderKey);
      showScrolling(cli);
      await rowOf(/three/);
      await reachTop();
      await waitFor(() => expect(cli.argsOf()).toContain(olderKey));
      fireEvent.change(screen.getByRole("searchbox"), { target: { value: "needle" } });
      fireEvent.submit(screen.getByRole("search"));
      expect(await rowOf(/needle/)).toBeTruthy();
      release();
      await act(async () => {});
      expect(screen.queryByText(/Start here/)).toBeNull();
      expect(screen.queryByRole("button", { name: /three/ })).toBeNull();
      expect(screen.getByText("Start of session")).toBeTruthy();
    });

    it("reads older activity under the same filter", async () => {
      const cli = fakeCli({ [newest]: reply(list), [`${frozenNewest} --attention`]: reply(newestPage), [`${olderKey} --attention`]: reply(olderPage) });
      showScrolling(cli);
      await rowOf(/x\.ts/);
      showView("attention");
      await waitFor(() => expect(cli.argsOf()).toContain(`${frozenNewest} --attention`));
      await reachTop();
      await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${olderKey} --attention`));
    });

    it("sends a chosen decision on the newest read and on older ones, and drops it once cleared", async () => {
      const blockedNewest = `${frozenNewest} --verdict block`;
      const cli = fakeCli({ [newest]: reply(list), [blockedNewest]: reply(newestPage), [`${olderKey} --verdict block`]: reply(olderPage), [frozenNewest]: reply(list) });
      showScrolling(cli);
      await rowOf(/x\.ts/);
      pick("Catalyst decision", "block");
      await waitFor(() => expect(cli.argsOf().at(-1)).toBe(blockedNewest));
      await reachTop();
      await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${olderKey} --verdict block`));
      pick("Catalyst decision", "");
      await waitFor(() => expect(cli.argsOf().at(-1)).toBe(frozenNewest));
      expect(cli.argsOf()).toEqual([newest, blockedNewest, `${olderKey} --verdict block`, frozenNewest]);
    });
  });

  it("combines filters with each other, with Needs Attention and with search, and shows only the rows they matched", async () => {
    const both = `${frozenNewest} --kind tool --verdict block`;
    // What the CLI sends for a block filter: the turn's one blocked row, its group fields (prose
    // included) computed over the whole turn, and no marker, since none was blocked.
    const blockedOnly = listDoc([turn([blocked], { goal: "Tidy up", model: "claude-opus-5-5", entries: list.groups[0]!.kind === "turn" ? list.groups[0]!.entries : [], summary: { actions: 3, blocked: 1 } })], [blocked]);
    const cli = fakeCli({
      [newest]: reply(list), [`${frozenNewest} --verdict block`]: reply(blockedOnly), [both]: reply(blockedOnly),
      [`${frozenNewest} --attention --kind tool --verdict block`]: reply(blockedOnly), [`${frozenNewest} --attention --kind tool --verdict block --query-stdin`]: reply(blockedOnly),
    });
    show(cli);
    await rowOf(/x\.ts/);
    pick("Catalyst decision", "block");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${frozenNewest} --verdict block`));
    // Each turn keeps its prompt and the matched rows.
    await waitFor(() => expect(screen.queryByText("Earlier conversation summarized")).toBeNull());
    expect(screen.queryByRole("button", { name: /pwd/ })).toBeNull();
    expect(screen.getByRole("button", { name: /x\.ts/ })).toBeTruthy();
    expect(screen.getByText(/Tidy the timeline/)).toBeTruthy();
    pick("Kind", "tool");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(both));
    showView("attention");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${frozenNewest} --attention --kind tool --verdict block`));
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "x.ts" } });
    fireEvent.submit(screen.getByRole("search"));
    await waitFor(() => expect(cli.calls.at(-1)).toEqual({ args: `${frozenNewest} --attention --kind tool --verdict block --query-stdin`.split(" "), stdin: '{"query":"x.ts"}' }));
  });

  it("shows what a filtered read sent as sent, alone, with Needs Attention and with search", async () => {
    // A Kind filter's answer: a quiet marker and a turn the CLI picked with no row of its own, beside
    // a turn whose OpenBox stop the filter did not match.
    const prompted = turn([], { turn_id: "t-prompt", prompt: { state: "captured", text: "Plan the release" }, entries: [{ kind: "reply", at: at(6), activity_id: activityId(21), text: "Here is the plan" }] });
    const stopped = turn([blocked], { turn_id: "t-stop", entries: [{ kind: "stop", at: at(7), activity_id: activityId(22), reached: true }], summary: { blocked: 1, stops: 1 } });
    const sent = listDoc([prompted, markerGroup(compact), stopped], [compact, blocked]);
    const cli = fakeCli({
      [newest]: reply(list), [`${frozenNewest} --kind tool`]: reply(sent),
      [`${frozenNewest} --attention --kind tool`]: reply(sent), [`${frozenNewest} --attention --kind tool --query-stdin`]: reply(sent),
    });
    show(cli);
    await rowOf(/x\.ts/);
    async function expectAsSent() {
      expect(await screen.findByText(/Plan the release/)).toBeTruthy();
      expect(screen.getAllByRole("separator").filter((s) => s.textContent?.includes("Earlier conversation summarized"))).toHaveLength(1);
      expect(screen.getByRole("button", { name: /x\.ts/ })).toBeTruthy();
      expect(screen.queryByText("Here is the plan")).toBeNull();
      // A stop is OpenBox's own review record, which a Kind = Tool filter never matched.
      expect(screen.queryByText("Catalyst stopped the turn")).toBeNull();
      expect(screen.queryByText(/No activities match/)).toBeNull();
    }
    pick("Kind", "tool");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${frozenNewest} --kind tool`));
    await expectAsSent();
    // Needs Attention alone would drop the quiet marker and the row-less turn; with filters it does not.
    showView("attention");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${frozenNewest} --attention --kind tool`));
    await expectAsSent();
    // Nor does a search, which alone would drop a turn whose prompt does not contain it.
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "x.ts" } });
    fireEvent.submit(screen.getByRole("search"));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${frozenNewest} --attention --kind tool --query-stdin`));
    await expectAsSent();
  });

  it("sends Raw Trace no filters, and reads the conversation with them again after it", async () => {
    const raw = { ...golden("raw"), session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT };
    const blockedNewest = `${frozenNewest} --verdict block`;
    const cli = fakeCli({ [newest]: reply(list), [blockedNewest]: reply(list), [`${frozen} --raw`]: reply(raw) });
    show(cli);
    await rowOf(/x\.ts/);
    pick("Catalyst decision", "block");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(blockedNewest));
    showView("raw");
    expect(await screen.findByRole("table", { name: "Technical log" })).toBeTruthy();
    expect(cli.argsOf().at(-1)).toBe(`${frozen} --raw`);
    showView("all");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(blockedNewest));
    expect(cli.argsOf().filter((args) => args.includes("--raw")).every((args) => !args.includes("--verdict"))).toBe(true);
  });

  it("says when nothing matches the filters, and clears them in one press", async () => {
    const cli = fakeCli({ [newest]: reply(list), [`${frozenNewest} --verdict block`]: reply(listDoc([], [])), [frozenNewest]: reply(list) });
    show(cli);
    await rowOf(/x\.ts/);
    pick("Catalyst decision", "block");
    expect(await screen.findByText("No activities match these filters.")).toBeTruthy();
    expect(screen.queryByText(/empty view does not mean/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Clear filters" }));
    expect(await rowOf(/x\.ts/)).toBeTruthy();
    expect(cli.argsOf().at(-1)).toBe(frozenNewest);
    expect((screen.getByRole("combobox", { name: "Catalyst decision" }) as HTMLSelectElement).value).toBe("");
  });

  it("ignores an obsolete canonical provider response after a session switch", async () => {
    const otherRef = `sref1_${"b".repeat(64)}`;
    const read = action(9, at(1), "Read", '{"file_path":"/repo/other.ts"}', "ok");
    const other = { ...listDoc([turn([read])], [read]), session_ref: otherRef };
    const otherNewest = `timeline --session-ref ${otherRef} --from-end`;
    const cli = fakeCli({ [newest]: reply(list), [otherNewest]: reply(other) });
    const releaseOld = cli.hold(newest);
    function SwitchSession() {
      const [sessionRef, setSessionRef] = useState(TIMELINE_REF);
      return <><button onClick={() => setSessionRef(otherRef)}>Switch provider session</button><SessionTimeline sessionRef={sessionRef} provider="claude-code" /></>;
    }
    renderWith(<SwitchSession />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Switch provider session" }));
    expect(await rowOf(/Read/)).toBeTruthy();
    releaseOld();
    await act(async () => {});
    expect(screen.queryByRole("button", { name: /x\.ts/ })).toBeNull();
    expect(cli.argsOf()).toEqual([newest, otherNewest]);
  });

  it("lets only the latest search response replace the visible result", async () => {
    const olderItem = action(7, at(1), "Grep", '{"pattern":"older"}', "ok"), newerItem = action(8, at(1), "Glob", '{"pattern":"newer"}', "ok");
    const older = listDoc([turn([olderItem])], [olderItem]);
    const newer = listDoc([turn([newerItem])], [newerItem]);
    const searchKey = `${frozenNewest} --query-stdin`;
    const cli = fakeCli({ [newest]: reply(list), [searchKey]: [reply(older), reply(newer)] });
    show(cli);
    await rowOf(/x\.ts/);
    const releaseOlder = cli.holdCall(searchKey, 0);
    const input = screen.getByRole("searchbox");
    fireEvent.change(input, { target: { value: "older" } });
    fireEvent.submit(screen.getByRole("search"));
    await waitFor(() => expect(cli.calls.filter((call) => call.args.join(" ") === searchKey)).toHaveLength(1));
    fireEvent.change(input, { target: { value: "newer" } });
    fireEvent.submit(screen.getByRole("search"));
    expect(await rowOf(/newer/)).toBeTruthy();
    releaseOlder();
    await act(async () => {});
    expect(screen.queryByRole("button", { name: /older/ })).toBeNull();
    expect(cli.calls.filter((call) => call.args.join(" ") === searchKey).map((call) => call.stdin)).toEqual(['{"query":"older"}', '{"query":"newer"}']);
  });

  it("pauses hidden polling and allows only one visible snapshot check in flight", async () => {
    const checkKey = `${base} --check-snapshot ${TIMELINE_SNAPSHOT}`;
    const cli = fakeCli({ [newest]: reply(list), [checkKey]: reply(check) });
    show(cli);
    const listening = timelineListening();
    await rowOf(/x\.ts/);
    await listening();
    const visibility = vi.spyOn(document, "visibilityState", "get");
    visibility.mockReturnValue("hidden");
    fireEvent.focus(window);
    fireEvent(document, new Event("visibilitychange"));
    expect(cli.argsOf()).not.toContain(checkKey);
    visibility.mockReturnValue("visible");
    const release = cli.hold(checkKey);
    fireEvent.focus(window);
    fireEvent.focus(window);
    fireEvent(document, new Event("visibilitychange"));
    await waitFor(() => expect(cli.argsOf().filter((args) => args === checkKey)).toHaveLength(1));
    release();
    await act(async () => {});
    visibility.mockRestore();
  });

  it.each([
    ["snapshot_expired", "This is out of date", "Refresh"],
    ["evidence_unreadable", "The stored evidence could not be read", "Retry"],
    ["response_too_large", "There’s too much to show at once", "Retry"],
  ])("renders typed %s recovery without raw fallback", async (code, message, actionLabel) => {
    show(fakeCli({ [newest]: fail(code, code) }));
    expect((await screen.findByRole("alert")).textContent).toContain(message);
    expect(screen.getByRole("button", { name: actionLabel })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Show technical log" })).toBeNull();
  });

  it("asks for an updated CLI when the CLI is older, and still opens its Raw trace", async () => {
    const older = { ...list, projection_version: 1, usage: { scope: "reported", completeness: "unknown" } };
    const raw = { ...golden("raw"), session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT };
    const cli = fakeCli({ [newest]: reply(older), [`${frozen} --raw`]: reply(raw) });
    show(cli);
    expect((await screen.findByRole("alert")).textContent).toContain("Update Catalyst to see this chat’s history");
    expect(screen.queryByRole("button", { name: /Retry|Refresh|diagnostics/ })).toBeNull();
    showView("raw");
    expect(await screen.findByRole("table", { name: "Technical log" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(cli.argsOf()).toEqual([newest, `${frozen} --raw`]);
    // Raw trace keeps its pager; only the conversation scrolls.
    expect(screen.getByRole("navigation", { name: "Timeline pages" })).toBeTruthy();
  });

  it("asks for an updated app when the CLI is newer", async () => {
    for (const newer of [{ ...list, projection_version: 3 }, { ...list, schema_version: 2 }]) {
      const view = show(fakeCli({ [newest]: reply(newer) }));
      expect((await screen.findByRole("alert")).textContent).toContain("Update the Catalyst app");
      expect(screen.queryByRole("button", { name: /Retry|Refresh|diagnostics/ })).toBeNull();
      view.unmount();
    }
  });

  it("offers fresh diagnostics only explicitly after an index failure, with Raw Trace's coverage kept", async () => {
    const fresh = { ...golden("raw-fresh"), session_ref: TIMELINE_REF };
    const cli = fakeCli({ [newest]: fail("index_unavailable", "unavailable"), [`${base} --raw-fresh --page 1 --bodies`]: reply(fresh) });
    show(cli);
    const button = await screen.findByRole("button", { name: "Show technical log" });
    expect(cli.calls).toHaveLength(1);
    fireEvent.click(button);
    await screen.findByText(/Technical log ·/);
    fireEvent.click(screen.getByRole("button", { name: /Inspect evidence/ }));
    expect(cli.calls).toHaveLength(2);
    expect(within(screen.getByRole("table", { name: "Technical log" })).getByRole("region", { name: "Evidence record" })).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Recorded" })).getByText(/Shows exactly what Catalyst recorded/)).toBeTruthy();
  });

  it("explains an empty timeline and an empty filter", async () => {
    const empty = listDoc([], []);
    const view = show(fakeCli({ [newest]: reply(empty) }));
    expect(await screen.findByText("Nothing new yet.")).toBeTruthy();
    expect(screen.getByText(/An empty list doesn’t mean the agent did nothing/)).toBeTruthy();
    view.unmount();
    const cli = fakeCli({ [newest]: reply(list), [`${frozenNewest} --attention`]: reply(empty) });
    show(cli);
    await rowOf(/x\.ts/);
    showView("attention");
    expect(await screen.findByText("Nothing in this view needs attention.")).toBeTruthy();
  });

  it("shows a turn whose agent's words matched a search, and says so when a search shows nothing", async () => {
    // The CLI returns a matched turn as a group with no items; its matching reply is what shows.
    const hit = listDoc([turn([], { entries: [{ kind: "reply", at: at(5), activity_id: activityId(20), text: "All tidy." }, { kind: "message", at: at(4), activity_id: activityId(21), text: "Working on it" }] })], []);
    const miss = listDoc([turn([], { prompt: { state: "captured", text: "Something else" } })], []);
    const cli = fakeCli({ [newest]: reply(list), [`${frozenNewest} --query-stdin`]: [reply(hit), reply(miss)] });
    show(cli);
    await rowOf(/x\.ts/);
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "tidy" } });
    fireEvent.submit(screen.getByRole("search"));
    // The words themselves stay in the detail; the turn they are in shows.
    expect(await screen.findByText(/Tidy the timeline/)).toBeTruthy();
    expect(screen.queryByText("Working on it")).toBeNull();
    fireEvent.change(screen.getByRole("searchbox"), { target: { value: "absent words" } });
    fireEvent.submit(screen.getByRole("search"));
    expect(await screen.findByText("No activities match this search.")).toBeTruthy();
  });

  it("cleans up the poll timer on unmount", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    const cli = fakeCli({ [newest]: reply(list), [`${base} --check-snapshot ${TIMELINE_SNAPSHOT}`]: reply(check) });
    const view = show(cli);
    await rowOf(/x\.ts/);
    await act(async () => { vi.advanceTimersByTime(15000); });
    expect(cli.argsOf().filter((a) => a.includes("--check-snapshot"))).toHaveLength(1);
    view.unmount();
    const count = cli.calls.length;
    await act(async () => { vi.advanceTimersByTime(30000); });
    expect(cli.calls).toHaveLength(count);
  });
});

it("opens a decision's linked activity by ID even when its row is on an earlier page", async () => {
  const opened = vi.fn();
  const newestPage = listDoc([turn([whereami, blocked])], [whereami, blocked]);
  const cli = fakeCli({
    [newest]: reply(newestPage),
    [detailKey(listing)]: reply(detailOf(listing)),
  });
  renderWith(<SessionTimeline sessionRef={TIMELINE_REF} provider="claude-code" initialActivity={{ id: listing.activity_id, at: at(1), label: "Linked decision", status: null }} onInitialActivityOpened={opened} />, cli);
  const detail = await screen.findByRole("dialog", { name: "Linked decision" });
  expect(await within(detail).findByText(/ls \/repo\/src/)).toBeTruthy();
  expect(opened).toHaveBeenCalled();
});

it("keeps the session timeline available when a linked activity has expired", async () => {
  const cli = fakeCli({
    [newest]: reply(list),
    [detailKey(listing)]: fail("activity_not_found", "Expired"),
  });
  renderWith(<SessionTimeline sessionRef={TIMELINE_REF} initialActivity={{ id: listing.activity_id, at: at(1), label: "Earlier decision", status: null }} />, cli);
  const detail = await screen.findByRole("dialog", { name: "Earlier decision" });
  expect(await within(detail).findByText("This activity is no longer available in the current view.")).toBeTruthy();
  fireEvent.click(within(detail).getByRole("button", { name: "Close detail" }));
  expect(await screen.findByLabelText("Session activity timeline")).toBeTruthy();
});
