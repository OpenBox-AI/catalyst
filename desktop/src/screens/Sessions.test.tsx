// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { AS_OF, doc, fail, fakeCli, fakePlatform, mismatch, pageInfo, renderWith, sessionList } from "../testing/harness";
import { useApp } from "../app-context";
import type { WorkspaceSession } from "../platform/workspace";
import type { WorkspaceStore } from "./workspace/store";
import type { SessionListEntry } from "../cli/types";
import { sessionTree } from "./workspace/session-tree";
import { requestStart } from "./workspace/start-request";
import Sessions, { DEFAULT_SESSIONS_LIST_STATE, type SessionsListState } from "./Sessions";

const goal = (text: string, source = "cli") => ({ source, text, status: "active", revision: 1 });
const sessionRef = (n: number) => `sref1_${n.toString(16).padStart(64, "0")}`;
const session = (n: number) => ({
  session_id: `s-${n}`,
  session_ref: sessionRef(n + 1),
  tool: n % 2 === 0 ? "codex" : "claude-code",
  project_root: `/work/project-${n}`,
  updated_at: `2026-11-${String(13 - (n % 5)).padStart(2, "0")}T09:00:00Z`,
  goal: goal(`Goal ${n}`),
  active_constraints: n % 4,
  pending_extraction: false,
  pending_question: n % 7 === 0,
  recent_blocks: n % 9 === 0 ? 2 : 0,
  drifted: n % 11 === 0,
});

const projects = () => within(screen.getByRole("navigation", { name: "Projects" }));
const loadMore = () => fireEvent.click(projects().getByRole("button", { name: /Load more/i }));
const secondPage = `session list --page 2 --as-of ${AS_OF}`;
const rows = () => document.querySelectorAll("[data-session-row]");
const rowOf = (text: string) => projects().getByText(text).closest("[data-session-row]") as HTMLElement;
/** Chooses one of a segmented control's options. */
function choose(label: string, option: string) {
  fireEvent.click(within(screen.getByRole("radiogroup", { name: label })).getByRole("radio", { name: option }));
}

function Harness({ onOpen = vi.fn(), initial = DEFAULT_SESSIONS_LIST_STATE }: { onOpen?: Parameters<typeof Sessions>[0]["onOpen"]; initial?: SessionsListState }) {
  const [state, setState] = useState(initial);
  return <Sessions state={state} onStateChange={setState} onOpen={onOpen} />;
}

function NavigationHarness() {
  const [state, setState] = useState(DEFAULT_SESSIONS_LIST_STATE);
  const [entry, setEntry] = useState<SessionListEntry>();
  return <Sessions state={state} onStateChange={setState} selected={entry} onBack={() => setEntry(undefined)}
    onOpen={(_ref, _id, row) => setEntry(row)} />;
}

describe("Workspace", () => {
  it("keeps a live send reachable before its first recorded turn", async () => {
    const cli = fakeCli({
      "session list --workspace-view chats": { lines: [doc({ workspace_view: "chats", origin_version: 1, sessions: [], page: pageInfo(0) })] },
    });
    let store!: WorkspaceStore;
    function Workspace() {
      store = useApp().workspace;
      return <Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, view: "chats" }} />;
    }
    renderWith(<Workspace />, cli);
    await projects().findByRole("button", { name: "See unconfirmed" });
    act(() => {
      store.add({ kind: "started", run: "live", generation: 1 }, { kind: "project", path: "/work/new", project: "key" },
        "codex", { text: "" }, { execution: { turn: "turn", text: "My first request" } });
    });
    expect(await projects().findByText("My first request")).toBeTruthy();
    expect(projects().queryByText("No activity in this view.")).toBeNull();
  });

  it("keeps selected history open without injecting it when switching to Chats", async () => {
    const row = { ...session(1), origin: "unknown", origin_reason: "missing_evidence" };
    const cli = fakeCli({
      "session list": sessionList([row]),
      [`session show --session-ref ${row.session_ref}`]: { lines: [doc({ ...row, prompt_revision: 1, constraints: [], questions: [] })] },
      "session list --workspace-view chats": { lines: [doc({ workspace_view: "chats", origin_version: 1, sessions: [], page: pageInfo(0) })] },
    });
    renderWith(<NavigationHarness />, cli);
    fireEvent.click(await projects().findByText("Goal 1"));
    fireEvent.keyDown(projects().getByRole("combobox", { name: "Workspace view" }), { key: "Enter" });
    const options = within(screen.getByRole("listbox"));
    expect(options.getAllByRole("option").map(item => item.textContent)).toEqual(["Legacy list", "Chats", "Unconfirmed", "Background", "All activity"]);
    fireEvent.click(options.getByRole("option", { name: "Chats" }));
    await projects().findByRole("button", { name: "See all activity" });
    expect(projects().queryByText("Goal 1")).toBeNull();
    expect(screen.getByText("Catalyst checks this agent’s actions as it works.")).toBeTruthy();
  });

  it("counts only direct matches while exposing the full parent path", () => {
    const parent = { ...session(1), origin: "user" as const };
    const child = { ...session(3), origin: "subagent" as const, parent_session_ref: parent.session_ref };
    const tree = sessionTree([parent, child], { ...DEFAULT_SESSIONS_LIST_STATE, query: "Goal 3", view: "chats" }, undefined, [parent]);
    expect(tree.projects[0]?.items.map(item => item.depth)).toEqual([0, 1]);
    expect(tree.projects[0]?.total).toBe(1);
  });

  it.each(["claude-code", "codex", "muse"])("requests the %s view before paging and keeps recovery views available", async tool => {
    const view = (name: string) => "session list --workspace-view " + name + " --workspace-agent " + tool;
    const unknown = { ...session(2), tool, origin: "unknown", origin_reason: "missing_evidence" };
    const cli = fakeCli({
      [view("chats")]: { lines: [doc({ workspace_view: "chats", origin_version: 1, sessions: [], page: pageInfo(0) })] },
      [view("unconfirmed")]: { lines: [doc({ workspace_view: "unconfirmed", origin_version: 1, sessions: [unknown], page: pageInfo(1) })] },
    });
    renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, view: "chats", agent: tool }} />, cli);
    expect(projects().getByRole("combobox", { name: "Workspace view" }).textContent).toBe("Chats");
    fireEvent.click(await projects().findByRole("button", { name: "See unconfirmed" }));
    await projects().findByText("Goal 2");
    expect(cli.argsOf()).toEqual([view("chats"), view("unconfirmed")]);
  });

  it("offers the legacy list instead of presenting unversioned activity as Chats", async () => {
    const cli = fakeCli({
      "session list --workspace-view chats": sessionList([session(3)]),
      "session list": sessionList([session(1)]),
    });
    renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, view: "chats" }} />, cli);
    fireEvent.click(await projects().findByRole("button", { name: "Use legacy list" }));
    await projects().findByText("Goal 1");
    expect(screen.queryByText("Goal 3")).toBeNull();
  });

  it("keeps the dragged share of the whole window when resized while collapsed", async () => {
    const original = window.innerWidth;
    const resize = (width: number) => {
      window.innerWidth = width;
      fireEvent(window, new Event("resize"));
    };
    try {
      resize(1200);
      renderWith(<Harness />, fakeCli({ "session list": sessionList([session(1)]) }));
      await projects().findByText("Goal 1");
      const divider = () => screen.getByRole("separator", { name: "Resize chat list" });
      const width = () => Number(divider().getAttribute("aria-valuenow"));
      const before = width();
      fireEvent.pointerDown(divider(), { pointerId: 1, button: 0, clientX: 500 });
      fireEvent.pointerMove(divider(), { pointerId: 1, clientX: 560 });
      fireEvent.pointerUp(divider(), { pointerId: 1, clientX: 560 });
      expect(width()).toBe(before + 60);
      const toggle = screen.getByRole("button", { name: "Hide chat list", expanded: true });
      expect(toggle.closest("header")).toBeNull();
      toggle.focus();
      fireEvent.click(toggle);
      resize(1600);
      const reopen = screen.getByRole("button", { name: "Show chat list", expanded: false });
      expect(document.activeElement).toBe(reopen);
      fireEvent.click(reopen);
      expect(width()).toBe(Math.round((before + 60) * 1600 / 1200));
      fireEvent.keyDown(divider(), { key: "Home" });
      expect(width()).toBe(Number(divider().getAttribute("aria-valuemin")));
      fireEvent.keyDown(divider(), { key: "End" });
      expect(width()).toBe(Number(divider().getAttribute("aria-valuemax")));
    } finally {
      resize(original);
    }
  });

  it.each(["claude-code", "codex", "muse"])("restores the resized chat list and search for %s", async tool => {
    const initial = { ...DEFAULT_SESSIONS_LIST_STATE, filter: "needs-you" as const, query: "Goal" };
    renderWith(<Harness initial={initial} />, fakeCli({
      "session list --state needs-you --query-stdin": sessionList([{ ...session(7), tool }]),
    }));
    await projects().findByText("Goal 7");
    const divider = () => screen.getByRole("separator", { name: "Resize chat list" });
    const width = () => Number(divider().getAttribute("aria-valuenow"));
    const before = width();
    fireEvent.keyDown(divider(), { key: "ArrowRight" });
    const resized = width();
    expect(resized).toBeGreaterThan(before);
    fireEvent.click(screen.getByRole("button", { name: "Hide chat list" }));
    expect(screen.queryByRole("navigation", { name: "Projects" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Show chat list" }));
    expect(width()).toBe(resized);
    expect(projects().getByRole("searchbox")).toHaveProperty("value", "Goal");
    expect(projects().getByRole("radio", { name: "Waiting", checked: true })).toBeTruthy();
    expect(projects().getByText("Goal 7")).toBeTruthy();
  });

  it.each(["claude-code", "codex", "muse"])("groups %s worktrees and reveals background records on demand", async tool => {
    const parent = { ...session(1), tool };
    const child = { ...session(2), tool, origin: "subagent" as const, parent_session_ref: parent.session_ref };
    const nested = { ...child, ...session(3), tool, parent_session_ref: child.session_ref };
    const background = { ...session(4), tool, origin: "background" as const };
    const waiting = { ...session(7), tool, origin: "background" as const };
    renderWith(<Harness />, fakeCli({ "session list": sessionList([nested, child, parent, background, waiting]) }));
    await projects().findByText("Goal 1");
    expect(screen.queryByText("Goal 2")).toBeNull();
    expect(screen.queryByText("Goal 4")).toBeNull();
    expect(rowOf("Goal 7").textContent).toContain("Waiting for you");
    fireEvent.click(projects().getByRole("button", { name: "Expand subagents for Goal 1" }));
    expect(projects().getByText("Goal 2")).toBeTruthy();
    expect(screen.queryByText("Goal 3")).toBeNull();
    fireEvent.click(projects().getByRole("button", { name: "Expand subagents for Goal 2" }));
    expect(rowOf("Goal 3").textContent).toContain("Subagent");
    fireEvent.click(projects().getByRole("switch", { name: "Show background chats" }));
    expect(rowOf("Goal 4").textContent).toContain("Background");
    fireEvent.click(projects().getByRole("button", { name: "Collapse subagents for Goal 1" }));
    expect(screen.queryByText("Goal 3")).toBeNull();
  });

  it("lists the sessions waiting for you first in each project, the rest latest first", () => {
    const at = (n: number, day: string, waiting = false) => ({ ...session(n), project_root: "/work/one", updated_at: `2026-11-${day}T09:00:00Z`, pending_question: waiting });
    const order = sessionTree([at(1, "13"), at(2, "12"), at(3, "11", true)], DEFAULT_SESSIONS_LIST_STATE).projects[0]!.items.map(i => i.row.goal.text);
    expect(order).toEqual(["Goal 3", "Goal 1", "Goal 2"]);
  });

  it("keeps orphans and invalid links visible and opens paths to selected, matching and waiting children", () => {
    const parent = session(1);
    const child = { ...session(3), origin: "subagent" as const, parent_session_ref: parent.session_ref };
    const visible = (entries: SessionListEntry[], selected?: string, query = "") =>
      sessionTree(entries, { ...DEFAULT_SESSIONS_LIST_STATE, query }, selected).projects.flatMap(p => p.items.map(i => i.depth));
    expect(visible([child])).toEqual([0]);
    expect(visible([parent, child])).toEqual([0]);
    expect(visible([parent, child], child.session_ref)).toEqual([0, 1]);
    expect(visible([parent, child], undefined, "Goal")).toEqual([0, 1]);
    expect(visible([parent, { ...child, pending_question: true }])).toEqual([0, 1]);
    expect(visible([parent, { ...child, archived: true, backup_id: "backup" }])).toEqual([0, 0]);
    expect(visible([parent, { ...child, tool: "muse" }])).toEqual([0, 0]);
    expect(visible([{ ...parent, origin: "subagent", parent_session_ref: child.session_ref }, child])).toEqual([0, 0]);
  });

  it.each(["claude-code", "codex", "muse"] as const)("returns to the running %s conversation from project rows and activity", async tool => {
    const live = { ...session(1), tool, project_root: tool === "muse" ? "C:\\work\\project-1" : "/work/project-1" };
    const archived = { ...live, session_ref: sessionRef(9), archived: true, backup_id: "backup", goal: goal("Archived") };
    const cli = fakeCli({ "session list": sessionList([live, session(2), archived]) });
    const host = vi.fn<WorkspaceSession>(async request => {
      if (request.action === "poll") return {
        kind: "snapshot", run: request.run, generation: request.generation, sequence: 0, events: [],
        turn: "turn", providerSessionId: live.session_id, disconnected: false, gap: false,
      };
      if (request.action === "catalog") return { kind: "catalog", provider: tool, project: "key", revision: "1", entries: [] };
      return { kind: "unsupported", reason: "closed" };
    });
    let store!: WorkspaceStore;
    function Workspace() {
      store = useApp().workspace;
      return <NavigationHarness />;
    }
    renderWith(<Workspace />, cli, fakePlatform(cli, { workspaceSession: host }));
    await projects().findByText("Goal 1");
    await act(async () => {
      store.add({ kind: "started", run: "live", generation: 1 }, { kind: "project", path: live.project_root, project: "key" },
        tool, { text: "Follow up" }, { execution: { turn: "turn", text: "Original request" } });
      await store.refresh("live");
    });
    // The running chat is its own row under the project, not a second entry: no "Open conversations".
    expect(projects().queryByText("Original request")).toBeNull();
    expect(projects().queryByText("Open conversations")).toBeNull();
    fireEvent.click(rowOf("Goal 1"));
    expect(rowOf("Goal 1").getAttribute("aria-current")).toBe("page");
    expect(screen.getByDisplayValue("Follow up")).toBeTruthy();
    fireEvent.click(rowOf("Goal 2"));
    expect(await screen.findByText(/Read-only history/)).toBeTruthy();
    fireEvent.click(rowOf("Goal 1"));
    expect((screen.getByLabelText("Message") as HTMLTextAreaElement).disabled).toBe(false);
    expect(screen.getByDisplayValue("Follow up")).toBeTruthy();
    act(() => store.bind("live", 1, live.session_id, live.session_ref));
    fireEvent.click(projects().getByRole("button", { name: "Open project project-1" }));
    fireEvent.click(screen.getAllByText("Goal 1").find(el => !el.closest("nav"))!);
    expect(screen.getByDisplayValue("Follow up")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Stop" })).toBeTruthy();
    expect(store.snapshot().map(row => row.turn)).toEqual(["turn"]);
    expect(host.mock.calls.every(([req]) => req.action === "poll" || req.action === "catalog")).toBe(true);
    fireEvent.click(rowOf("Archived"));
    expect(await screen.findByText(/Read-only history/)).toBeTruthy();
    expect(screen.queryByLabelText("Message")).toBeNull();
    await act(async () => store.act("live", "close"));
    expect(store.snapshot()).toHaveLength(0);
    fireEvent.click(rowOf("Goal 1"));
    expect(await screen.findByText(/Read-only history/)).toBeTruthy();
    expect(screen.queryByLabelText("Message")).toBeNull();
  });

  it("starts from the start card while there is no chat yet", async () => {
    renderWith(<Harness />, fakeCli({ "session list": sessionList([]) }));
    expect(await screen.findByRole("heading", { name: "Start a new chat" })).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Recent chats" })).toBeNull();
  });

  it("shows the usual Workspace once there are chats: recent chats, with one New chat in the project list, not the start card", async () => {
    renderWith(<Harness />, fakeCli({ "session list": sessionList([session(0)]) }));
    const recent = await screen.findByRole("region", { name: "Recent chats" });
    expect(within(recent).getByText("Goal 0")).toBeTruthy();
    expect(within(recent).queryByRole("button", { name: "New chat" })).toBeNull();
    expect(screen.getAllByRole("button", { name: "New chat" })).toHaveLength(1);
    expect(screen.queryByRole("heading", { name: "Start a new chat" })).toBeNull();
  });

  it("opens New chat as an empty chat in place, with the project and agent as menus, not the start card or a dialog", async () => {
    renderWith(<Harness />, fakeCli({ "session list": sessionList([session(0)]) }));
    await screen.findByRole("region", { name: "Recent chats" });
    fireEvent.click(projects().getByRole("button", { name: "New chat" }));
    expect(await screen.findByRole("heading", { name: "What would you like to work on?" })).toBeTruthy();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Start a new chat" })).toBeNull();
    expect(screen.getByRole("button", { name: /^Project: / })).toBeTruthy();
    expect(screen.getByRole("button", { name: /^Agent: / })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(await screen.findByRole("region", { name: "Recent chats" })).toBeTruthy();
  });

  it("keeps an open chat reachable before its record is listed, and while a filter hides its row, and never brings the start card back", async () => {
    const live = { ...session(1), tool: "claude-code" as const };
    const cli = fakeCli({ "session list": sessionList([]), "session list --state needs-you": sessionList([]) });
    const host = vi.fn<WorkspaceSession>(async request => {
      if (request.action === "poll") return {
        kind: "snapshot", run: request.run, generation: request.generation, sequence: 0, events: [],
        turn: "turn", providerSessionId: live.session_id, disconnected: false, gap: false,
      };
      if (request.action === "catalog") return { kind: "catalog", provider: "claude-code", project: "key", revision: "1", entries: [] };
      return { kind: "unsupported", reason: "closed" };
    });
    let store!: WorkspaceStore;
    function Workspace() {
      store = useApp().workspace;
      return <Harness />;
    }
    renderWith(<Workspace />, cli, fakePlatform(cli, { workspaceSession: host }));
    expect(await screen.findByRole("heading", { name: "Start a new chat" })).toBeTruthy();
    await act(async () => {
      store.add({ kind: "started", run: "first", generation: 1 }, { kind: "project", path: live.project_root, project: "key" },
        "claude-code", { text: "" }, { execution: { turn: "turn", text: "Read the README" } });
    });
    // Back from the first chat: the usual Workspace, with the chat in it, not the start card.
    expect(await screen.findByRole("region", { name: "Recent chats" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Start a new chat" })).toBeNull();
    expect(projects().getByText("Read the README")).toBeTruthy();
    choose("Chat status", "Waiting");
    expect(await projects().findByText("Read the README")).toBeTruthy();
  });

  it("brings the start card back when an Open button asks for a chat", async () => {
    requestStart({ provider: "claude-code", text: "Read the README" });
    renderWith(<Harness />, fakeCli({ "session list": sessionList([session(0)]) }));
    await projects().findByText("Goal 0");
    expect(screen.getByRole("heading", { name: "Start a new chat" })).toBeTruthy();
  });

  it("offers New chat, search and the chat status filter in the project explorer", async () => {
    renderWith(<Harness />, fakeCli({ "session list": sessionList([session(0)]) }));
    await projects().findByText("Goal 0");
    expect(screen.getByRole("heading", { name: "Workspace" })).toBeTruthy();
    expect(screen.getByText("Projects and chats")).toBeTruthy();
    expect(projects().getByRole("button", { name: "New chat" })).toBeTruthy();
    expect(projects().getByRole("searchbox", { name: "Search chats" })).toBeTruthy();
    expect(within(projects().getByRole("radiogroup", { name: "Chat status" })).getAllByRole("radio").map(item => item.textContent)).toEqual(["All", "Waiting", "On track", "Done"]);
  });

  it.each([
    { filter: "all", query: "", command: "session list" },
    { filter: "needs-you", query: "Goal", command: "session list --state needs-you --query-stdin" },
  ] as const)("refreshes the visible $filter list every five seconds without moving focus", async ({ filter, query, command }) => {
    vi.useFakeTimers();
    try {
      const existing = session(7);
      const initial = { ...DEFAULT_SESSIONS_LIST_STATE, filter, query, focusedSessionRef: existing.session_ref };
      const cli = fakeCli({ [command]: [
        sessionList([existing]),
        sessionList([session(14), { ...existing, goal: goal("Goal updated") }]),
      ] });
      renderWith(<Harness initial={initial} />, cli);
      await act(async () => {});
      expect(document.activeElement).toBe(rowOf("Goal 7"));
      const search = screen.getByRole("searchbox");
      search.focus();
      await act(async () => { await vi.advanceTimersByTimeAsync(4_999); });
      expect(cli.argsOf()).toEqual([command]);

      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      expect(projects().getByText("Goal 14")).toBeTruthy();
      expect(projects().getByText("Goal updated")).toBeTruthy();
      expect(cli.calls[1]).toEqual(cli.calls[0]);
      expect(document.activeElement).toBe(search);

      await act(async () => { await vi.advanceTimersByTimeAsync(55_000); });
      expect(cli.calls).toHaveLength(13); // Initial read and twelve polls, including the minute boundary.
    } finally {
      vi.useRealTimers();
    }
  });

  it("pauses list polling while hidden, on a later page, and after leaving Sessions", async () => {
    vi.useFakeTimers();
    const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    try {
      const cli = fakeCli({
        "session list": sessionList([session(0)], pageInfo(11)),
        [secondPage]: sessionList([session(10)], pageInfo(11, 2)),
      });
      const view = renderWith(<Harness />, cli);
      await act(async () => {});
      visibility.mockReturnValue("hidden");
      fireEvent(document, new Event("visibilitychange"));
      await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
      expect(cli.argsOf()).toEqual(["session list"]);

      const finishRead = cli.holdCall("session list", 1);
      visibility.mockReturnValue("visible");
      await act(async () => { fireEvent(document, new Event("visibilitychange")); });
      await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
      expect(cli.argsOf()).toEqual(["session list", "session list"]);
      await act(async () => finishRead());
      await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
      expect(cli.argsOf()).toEqual(["session list", "session list", "session list"]);

      await act(async () => { loadMore(); });
      await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
      expect(cli.argsOf().slice(3)).toEqual([secondPage]);
      expect(projects().getByText("Goal 10")).toBeTruthy();

      expect(projects().getByText("Goal 0")).toBeTruthy();
      view.unmount();
      await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
      expect(cli.argsOf().slice(3)).toEqual([secondPage]);
    } finally {
      visibility.mockRestore();
      vi.useRealTimers();
    }
  });

  it("adds bounded pages by session reference and opens the chosen session", async () => {
    const onOpen = vi.fn();
    const first = Array.from({ length: 10 }, (_, index) => session(index));
    const cli = fakeCli({
      "session list": sessionList(first, pageInfo(12)),
      [secondPage]: sessionList([session(9), session(10)], pageInfo(12, 2)),
    });
    renderWith(<Harness onOpen={onOpen} />, cli);
    await projects().findByText("Goal 0");
    expect(rows()).toHaveLength(10);
    expect(rowOf("Goal 0").textContent).not.toContain("s-0");
    expect(rowOf("Goal 0").textContent).not.toContain("/work/project-0");
    loadMore();
    fireEvent.click(await projects().findByText("Goal 10"));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(11), "s-10", expect.objectContaining({ project_root: "/work/project-10" }));
    expect(rows()).toHaveLength(11);
    expect(cli.argsOf()).toEqual(["session list", secondPage]);
  });

  it("keeps loaded pages and returns keyboard focus after detail navigation", async () => {
    const cli = fakeCli({
      "session list": sessionList([session(0)], pageInfo(11)),
      [secondPage]: sessionList([session(10)], pageInfo(11, 2)),
    });
    renderWith(<NavigationHarness />, cli);
    await projects().findByText("Goal 0");
    loadMore();
    fireEvent.click(await projects().findByText("Goal 10"));
    fireEvent.click(screen.getByRole("button", { name: /Back/i }));
    expect(projects().getByText("Goal 0")).toBeTruthy();
    await waitFor(() => expect(document.activeElement).toBe(rowOf("Goal 10")));
    expect(cli.argsOf().filter(command => command.startsWith("session list"))).toEqual(["session list", secondPage]);
  });

  it("has no global Questions feed or whole-status request", async () => {
    const cli = fakeCli({ "session list": sessionList([session(0)]) });
    renderWith(<Harness />, cli);
    await projects().findByText("Goal 0");
    expect(screen.queryByText("Questions")).toBeNull();
    expect(cli.argsOf()).toEqual(["session list"]);
  });

  it("applies server-side state views and resets paging metadata", async () => {
    const needs = { ...session(7), pending_question: true };
    const cli = fakeCli({
      "session list": sessionList([session(0)], pageInfo(11)),
      [secondPage]: sessionList([session(10)], pageInfo(11, 2)),
      "session list --state needs-you": sessionList([needs]),
    });
    renderWith(<Harness />, cli);
    await projects().findByText("Goal 0");
    loadMore();
    await projects().findByText("Goal 10");
    choose("Chat status", "Waiting");
    expect(await projects().findByText("Goal 7")).toBeTruthy();
    expect(rows()).toHaveLength(1);
    expect(cli.argsOf()).toEqual(["session list", secondPage, "session list --state needs-you"]);
  });

  it("keeps an agent filter from earlier, and Clear filters resets it", async () => {
    const all = Array.from({ length: 10 }, (_, index) => session(index));
    renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, agent: "codex" }} />, fakeCli({ "session list": sessionList(all) }));
    await projects().findByText("Goal 0");
    expect(rows()).toHaveLength(5);
    fireEvent.click(projects().getByRole("button", { name: "Clear filters" }));
    await waitFor(() => expect(rows()).toHaveLength(10));
  });

  it("searches as you type, through stdin and never argv", async () => {
    const cli = fakeCli({
      "session list": sessionList([session(0)]),
      "session list --query-stdin": (stdin) => {
        const query = (JSON.parse(stdin ?? "{}") as { query?: string }).query;
        return sessionList(query === "payments" ? [{ ...session(12), goal: goal("Fix payments") }] : []);
      },
    });
    renderWith(<Harness />, cli);
    await projects().findByText("Goal 0");
    fireEvent.change(screen.getByRole("searchbox", { name: "Search chats" }), { target: { value: "payments" } });
    expect(await projects().findByText("Fix payments")).toBeTruthy();
    expect(cli.argsOf()).toContain("session list --query-stdin");
    expect(cli.argsOf().every((args) => !args.includes("payments"))).toBe(true);
    expect(cli.calls.find((call) => call.args.includes("--query-stdin"))?.stdin).toBe(JSON.stringify({ query: "payments" }));
  });

  it("opens a project with its counts and sessions, each with its state and rules", async () => {
    const entries = [
      { ...session(1), active_constraints: 1, recent_blocks: 2, pending_question: false, drifted: false },
      { ...session(2), recent_blocks: 0, drifted: true, pending_question: false },
      { ...session(3), recent_blocks: 0, drifted: false, pending_question: true },
      { ...session(5), recent_blocks: 0, drifted: false, pending_question: false, goal: { ...goal("Ship the release"), status: "released" } },
    ];
    renderWith(<Harness />, fakeCli({ "session list": sessionList(entries.map(row => ({ ...row, project_root: "/work/shared" }))) }));
    await projects().findByText("Goal 1");
    fireEvent.click(projects().getByRole("button", { name: /^Open project/ }));
    const card = (name: string) => within(screen.getByRole("button", { name: new RegExp(name + ".*rules?") }));
    expect(card("Goal 1").getByText(/1 rule/)).toBeTruthy();
    expect(card("Goal 1").getByText("On track")).toBeTruthy();
    expect(card("Goal 2").getByText("Off goal")).toBeTruthy();
    expect(card("Goal 3").getByText("Waiting for you")).toBeTruthy();
    expect(card("Ship the release").getByText("Done")).toBeTruthy();
    expect(within(rowOf("Goal 3")).getByText("Waiting for you")).toBeTruthy();
    expect(screen.getByText("Project · 4 chats")).toBeTruthy();
  });

  it("selects same-named projects by path independently of folding their session rows", async () => {
    const entries = [{ ...session(1), project_root: "/one/app" }, { ...session(2), project_root: "/two/app" }];
    renderWith(<Harness />, fakeCli({ "session list": sessionList(entries) }));
    await projects().findByText("Goal 1");
    fireEvent.click(projects().getByRole("button", { name: "Collapse /one/app" }));
    expect(projects().queryByText("Goal 1")).toBeNull();
    fireEvent.click(projects().getByRole("button", { name: "Open project /one/app" }));
    expect(screen.getByRole("heading", { name: "/one/app" })).toBeTruthy();
    fireEvent.click(projects().getByRole("button", { name: "Open project /two/app" }));
    expect(screen.getByRole("heading", { name: "/two/app" })).toBeTruthy();
    expect(screen.queryByText("Goal 1")).toBeNull();
    fireEvent.click(projects().getByRole("button", { name: "Expand /one/app" }));
    expect(projects().getByText("Goal 1")).toBeTruthy();
  });

  it("shows empty, CLI error, and schema mismatch states", async () => {
    const first = renderWith(<Harness />, fakeCli({ "session list": sessionList([]) }));
    expect(await screen.findByText("No chats yet. Your first chat appears here.")).toBeTruthy();
    first.unmount();

    const second = renderWith(<Harness />, fakeCli({ "session list": fail("failed", "session store unreadable") }));
    expect((await screen.findByRole("alert")).textContent).toContain("session store unreadable");
    second.unmount();

    renderWith(<Harness />, fakeCli({ "session list": mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step");
  });

  it("names an empty view and an empty search", async () => {
    const cli = fakeCli({ "session list --state released": sessionList([]), "session list --query-stdin": sessionList([]) });
    const view = renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, filter: "released" }} />, cli);
    expect(await screen.findByText("No chats match.")).toBeTruthy();
    view.unmount();
    renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, query: "zebra" }} />, cli);
    expect(await screen.findByText("No chats match.")).toBeTruthy();
  });

  it("debounces ordinary typing", async () => {
    vi.useFakeTimers();
    try {
      const cli = fakeCli({
        "session list": sessionList([session(0)]),
        "session list --query-stdin": sessionList([{ ...session(4), goal: goal("Debounced result") }]),
      });
      renderWith(<Harness />, cli);
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      const input = screen.getByRole("searchbox", { name: "Search chats" });
      fireEvent.change(input, { target: { value: "debounced" } });
      expect(cli.argsOf()).toEqual(["session list"]);
      await act(async () => { await vi.advanceTimersByTimeAsync(249); });
      expect(cli.argsOf()).toEqual(["session list"]);
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      expect(cli.argsOf()).toEqual(["session list", "session list --query-stdin"]);
      expect(projects().getByText("Debounced result")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });

  it("opens a chat's checks panel, with Goal & rules first and Timeline beside it", async () => {
    const row = session(1);
    const show = { lines: [doc({ ...row, schema_version: 1, prompt_revision: 1, constraints: [], questions: [] })] };
    renderWith(<NavigationHarness />, fakeCli({ "session list": sessionList([row]), [`session show --session-ref ${row.session_ref}`]: show }));
    fireEvent.click(await projects().findByText("Goal 1"));
    expect(await screen.findByText(/Read-only history|No recorded conversation|Loading recorded history/)).toBeTruthy();
    expect(screen.getByText("Catalyst checks this agent’s actions as it works.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "What Catalyst checked" }));
    // A window narrower than 1200px shows the panel as a sheet.
    const panel = await screen.findByRole("dialog", { name: "Checks" });
    expect(await within(panel).findByText("Main goal")).toBeTruthy();
    expect(within(panel).getByRole("button", { name: "Goal & rules" }).getAttribute("aria-current")).toBe("page");
    fireEvent.click(within(panel).getByRole("button", { name: "Timeline" }));
    expect(within(panel).getByRole("heading", { name: "Checked actions" })).toBeTruthy();
  });
});
