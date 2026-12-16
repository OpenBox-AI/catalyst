// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { AS_OF, fail, fakeCli, mismatch, pageInfo, renderWith, sessionList } from "../testing/harness";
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

const rows = () => document.querySelectorAll("[data-session-row]");
const rowOf = (text: string) => screen.getByText(text).closest("[data-session-row]") as HTMLElement;
/** Opens a toolbar pop-up and chooses one of its items. */
function choose(label: string, option: string) {
  fireEvent.pointerDown(screen.getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
}

function Harness({ onOpen = vi.fn(), initial = DEFAULT_SESSIONS_LIST_STATE }: { onOpen?: Parameters<typeof Sessions>[0]["onOpen"]; initial?: SessionsListState }) {
  const [state, setState] = useState(initial);
  return <Sessions state={state} onStateChange={setState} onOpen={onOpen} />;
}

function NavigationHarness() {
  const [state, setState] = useState(DEFAULT_SESSIONS_LIST_STATE);
  const [detail, setDetail] = useState(false);
  if (detail) return <button onClick={() => setDetail(false)}>Back to sessions</button>;
  return <Sessions state={state} onStateChange={setState} onOpen={() => setDetail(true)} />;
}

describe("Sessions", () => {
  it("puts its title, views, agent pop-up and search in the window toolbar, with no page subtitle", async () => {
    renderWith(<Harness />, fakeCli({ "session list": sessionList([session(0)]) }));
    await screen.findByText("Goal 0");
    const toolbar = document.querySelector('[data-slot="toolbar"]') as HTMLElement;
    expect(within(toolbar).getByRole("heading", { name: "Sessions" })).toBeTruthy();
    expect(within(toolbar).getAllByRole("tab").map((tab) => tab.textContent)).toEqual(["All", "Waiting on You", "On Track", "Released"]);
    expect(within(toolbar).getByRole("combobox", { name: "Agent" }).textContent).toBe("All Agents");
    expect(within(toolbar).getByRole("searchbox")).toBeTruthy();
    expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    expect(screen.queryByText("Sessions stay on this Mac.")).toBeNull();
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
      expect(screen.getByText("Goal 14")).toBeTruthy();
      expect(screen.getByText("Goal updated")).toBeTruthy();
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
      const secondPage = `session list --page 2 --as-of ${AS_OF}`;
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

      await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Next" })); });
      await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
      expect(cli.argsOf().slice(3)).toEqual([secondPage]);
      expect(screen.getByText("Goal 10")).toBeTruthy();

      await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Previous" })); });
      view.unmount();
      await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
      expect(cli.argsOf().slice(3)).toEqual([secondPage, "session list"]);
    } finally {
      visibility.mockRestore();
      vi.useRealTimers();
    }
  });

  it("keeps a 48-session index to ten one-line rows a page and opens by composite reference", async () => {
    const onOpen = vi.fn();
    const first = Array.from({ length: 10 }, (_, index) => session(index));
    const last = Array.from({ length: 8 }, (_, index) => session(index + 40));
    const cli = fakeCli({
      "session list": sessionList(first, pageInfo(48)),
      [`session list --page 5 --as-of ${AS_OF}`]: sessionList(last, pageInfo(48, 5)),
    });
    renderWith(<Harness onOpen={onOpen} />, cli);
    await screen.findByText("Goal 0");
    expect(rows()).toHaveLength(10);
    expect(screen.getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    // The pager's page numbers say where you are; there is no "Page 1 of 5" line.
    expect(screen.queryByText(/Page 1 of 5/)).toBeNull();
    // The session id and the absolute path stay off the row.
    expect(rowOf("Goal 0").textContent).not.toContain("s-0");
    expect(rowOf("Goal 0").textContent).not.toContain("/work/project-0");

    fireEvent.click(within(rowOf("Goal 0")).getByText("project-0"));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "s-0", expect.objectContaining({ project_root: "/work/project-0" }));

    fireEvent.click(screen.getByRole("button", { name: "5" }));
    expect(await screen.findByText("Goal 47")).toBeTruthy();
    expect(rows()).toHaveLength(8);
    expect(cli.argsOf()).toContain(`session list --page 5 --as-of ${AS_OF}`);
  });

  it("restores page and keyboard focus after ordinary detail navigation", async () => {
    const first = Array.from({ length: 10 }, (_, index) => session(index));
    const last = Array.from({ length: 8 }, (_, index) => session(index + 40));
    const cli = fakeCli({
      "session list": sessionList(first, pageInfo(48)),
      [`session list --page 5 --as-of ${AS_OF}`]: sessionList(last, pageInfo(48, 5)),
    });
    renderWith(<NavigationHarness />, cli);
    await screen.findByText("Goal 0");
    fireEvent.click(screen.getByRole("button", { name: "5" }));
    fireEvent.click(await screen.findByText("Goal 40"));
    fireEvent.click(screen.getByRole("button", { name: "Back to sessions" }));
    await screen.findByText("Goal 40");
    expect(screen.getByRole("button", { name: "5" }).getAttribute("aria-current")).toBe("page");
    await waitFor(() => expect(document.activeElement).toBe(rowOf("Goal 40")));
  });

  it("has no global Questions feed or whole-status request", async () => {
    const cli = fakeCli({ "session list": sessionList([session(0)]) });
    renderWith(<Harness />, cli);
    await screen.findByText("Goal 0");
    expect(screen.queryByText("Questions")).toBeNull();
    expect(cli.argsOf()).toEqual(["session list"]);
  });

  it("applies server-side state views and resets paging metadata", async () => {
    const needs = { ...session(7), pending_question: true };
    const cli = fakeCli({
      [`session list --page 2 --as-of ${AS_OF}`]: sessionList([session(10)], pageInfo(11, 2)),
      "session list --state needs-you": sessionList([needs]),
    });
    renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, page: 2, asOf: AS_OF }} />, cli);
    await screen.findByText("Goal 10");
    fireEvent.click(screen.getByRole("tab", { name: "Waiting on You" }));
    expect(await screen.findByText("Goal 7")).toBeTruthy();
    expect(rows()).toHaveLength(1);
    expect(screen.getByRole("tab", { name: "Waiting on You" }).getAttribute("aria-selected")).toBe("true");
    expect(cli.argsOf()).toContain("session list --state needs-you");
  });

  it("filters by agent over the whole list and pages it ten at a time", async () => {
    const all = Array.from({ length: 30 }, (_, index) => session(index));
    const cli = fakeCli({
      "session list": sessionList(all.slice(0, 10), pageInfo(30)),
      "session list --all": sessionList(all, { ...pageInfo(30), size: 30, pages: 1 }),
    });
    renderWith(<Harness />, cli);
    await screen.findByText("Goal 0");
    choose("Agent", "Codex");
    // Codex holds the even sessions: 15 of them, ten on the first page.
    expect(await screen.findByText("Goal 18")).toBeTruthy();
    expect(rows()).toHaveLength(10);
    expect(screen.queryByText("Goal 1")).toBeNull();
    expect(cli.argsOf()).toContain("session list --all");
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(await screen.findByText("Goal 28")).toBeTruthy();
    expect(rows()).toHaveLength(5);
    // A new filter goes back to page 1.
    choose("Agent", "Claude Code");
    expect(await screen.findByText("Goal 1")).toBeTruthy();
    expect(screen.getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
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
    await screen.findByText("Goal 0");
    fireEvent.change(screen.getByRole("searchbox", { name: "Search Sessions" }), { target: { value: "payments" } });
    expect(await screen.findByText("Fix payments")).toBeTruthy();
    expect(cli.argsOf()).toContain("session list --query-stdin");
    expect(cli.argsOf().every((args) => !args.includes("payments"))).toBe(true);
    expect(cli.calls.find((call) => call.args.includes("--query-stdin"))?.stdin).toBe(JSON.stringify({ query: "payments" }));
  });

  it("badges only a state that is not the default, and counts rules under the project", async () => {
    const entries = [
      { ...session(1), active_constraints: 1, recent_blocks: 2, pending_question: false, drifted: false },
      { ...session(2), recent_blocks: 0, drifted: true, pending_question: false },
      { ...session(3), recent_blocks: 0, drifted: false, pending_question: true },
      { ...session(5), recent_blocks: 0, drifted: false, pending_question: false, goal: { ...goal("Ship the release"), status: "released" } },
    ];
    renderWith(<Harness />, fakeCli({ "session list": sessionList(entries) }));
    await screen.findByText("Goal 1");
    const onTrack = rowOf("Goal 1");
    expect(onTrack.textContent).toContain("project-1, Claude Code · 1 rule");
    expect(within(onTrack).queryByText(/Blocked|On track/)).toBeNull();
    expect(within(rowOf("Goal 2")).getByText("Off Goal")).toBeTruthy();
    expect(within(rowOf("Goal 3")).getByText("Waiting on You")).toBeTruthy();
    expect(within(rowOf("Ship the release")).getByText("Released")).toBeTruthy();
  });

  it("shows empty, CLI error, and schema mismatch states", async () => {
    const first = renderWith(<Harness />, fakeCli({ "session list": sessionList([]) }));
    expect(await screen.findByText("No sessions")).toBeTruthy();
    first.unmount();

    const second = renderWith(<Harness />, fakeCli({ "session list": fail("failed", "session store unreadable") }));
    expect((await screen.findByRole("alert")).textContent).toContain("session store unreadable");
    second.unmount();

    renderWith(<Harness />, fakeCli({ "session list": mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
  });

  it("names an empty view and an empty search", async () => {
    const cli = fakeCli({ "session list --state released": sessionList([]), "session list --query-stdin": sessionList([]) });
    const view = renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, filter: "released" }} />, cli);
    expect(await screen.findByText("No released sessions")).toBeTruthy();
    view.unmount();
    renderWith(<Harness initial={{ ...DEFAULT_SESSIONS_LIST_STATE, query: "zebra" }} />, cli);
    expect(await screen.findByText('No sessions match "zebra"')).toBeTruthy();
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
      const input = screen.getByRole("searchbox", { name: "Search Sessions" });
      fireEvent.change(input, { target: { value: "debounced" } });
      expect(cli.argsOf()).toEqual(["session list"]);
      await act(async () => { await vi.advanceTimersByTimeAsync(249); });
      expect(cli.argsOf()).toEqual(["session list"]);
      await act(async () => { await vi.advanceTimersByTimeAsync(1); });
      expect(cli.argsOf()).toEqual(["session list", "session list --query-stdin"]);
      expect(screen.getByText("Debounced result")).toBeTruthy();
    } finally {
      vi.useRealTimers();
    }
  });
});
