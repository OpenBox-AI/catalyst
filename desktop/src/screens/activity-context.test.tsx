// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ActivityGroup } from "../cli/types";
import { AS_OF, doc, fakeCli, pageInfo, renderWith } from "../testing/harness";
import Activity from "./Activity";

beforeEach(() => { vi.spyOn(Date.prototype, "toISOString").mockReturnValue(AS_OF); });
afterEach(() => { cleanup(); vi.restoreAllMocks(); });
const groups: ActivityGroup[] = Array.from({ length: 7 }, (_, i) => ({
  session_id: `internal-session-${i}`, provider: "codex", cause: "drift", goal_revision: i + 1,
  goal_context: `Goal revision ${i + 1}`, goal_text: `Review task ${i + 1}`, count: 3,
  outcome_counts: { blocked: 1, warned: 0, resolved: 1, retried: 1 }, last_at: AS_OF,
  samples: [{ id: `internal-event-${i}`, at: AS_OF, outcome: "blocked" }],
}));
const activity = (items: ActivityGroup[], number = 1, total = 7) => ({ lines: [doc({
  since: "2026-11-09T00:00:00Z", groups: items, page: pageInfo(total, number, 6),
  summary: { blocked: 7, warned: 0, resolved: 7, retried: 7, history_gaps: 0 },
})] });
const emptyToday = { lines: [doc({ date: "2026-11-09", since: "2026-11-09T00:00:00Z", blocked: [], allowed: [], watched: [], acknowledged: [], scanner: "ready", model_service: "ready", blocked_page: pageInfo(0), allowed_page: pageInfo(0) })] };
const emptyRules = { lines: [doc({ window: "7d", since: "2026-11-02T00:00:00Z", rules: [], settings_file: "", page: pageInfo(0) })] };
const toolbar = () => document.querySelector('[data-slot="toolbar"]') as HTMLElement;
function choose(label: string, option: string) {
  fireEvent.pointerDown(within(toolbar()).getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
}

describe("Activity review context", () => {
  it("keeps each view's filters and page through tab changes and window focus", async () => {
    const cli = fakeCli({
      "activity --since today": activity(groups.slice(0, 6)),
      "activity --since 7d": activity(groups.slice(0, 6)),
      "activity --since 7d --provider codex": activity(groups.slice(0, 6)),
      [`activity --since 7d --provider codex --page 2 --as-of ${AS_OF}`]: activity(groups.slice(6), 2),
      [`today --as-of ${AS_OF}`]: emptyToday,
      [`review --since 7d --as-of ${AS_OF}`]: emptyRules,
      [`review --since 30d --as-of ${AS_OF}`]: emptyRules,
    });
    renderWith(<Activity onOpenFinding={() => undefined} />, cli);
    await screen.findByText("Review task 1");
    choose("Period", "Last 7 Days");
    choose("Agent", "Codex");
    await screen.findByText("Review task 1");
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(await screen.findByText("Review task 7")).toBeTruthy();
    const reads = cli.calls.length;
    fireEvent.focus(window);
    fireEvent(document, new Event("visibilitychange"));
    expect(cli.calls.length).toBe(reads);

    fireEvent.click(screen.getByRole("tab", { name: "Findings" }));
    await screen.findByText("Nothing blocked today");
    expect(screen.getAllByRole("tabpanel")).toHaveLength(1);
    fireEvent.click(screen.getByRole("tab", { name: "Rule Activity" }));
    await waitFor(() => expect(cli.argsOf()).toContain(`review --since 7d --as-of ${AS_OF}`));
    choose("Period", "Last 30 Days");
    await waitFor(() => expect(cli.argsOf()).toContain(`review --since 30d --as-of ${AS_OF}`));
    fireEvent.click(screen.getByRole("tab", { name: "Goal Checks" }));
    expect(within(toolbar()).getByRole("combobox", { name: "Period" }).textContent).toBe("Last 7 Days");
    expect(within(toolbar()).getByRole("combobox", { name: "Agent" }).textContent).toBe("Codex");
    expect(within(screen.getByRole("tabpanel")).getByText("Review task 7")).toBeTruthy();
    expect(within(screen.getByRole("tabpanel")).getByRole("button", { name: "2" }).getAttribute("aria-current")).toBe("page");
    // Back on Rule Activity, its own period is kept too.
    fireEvent.click(screen.getByRole("tab", { name: "Rule Activity" }));
    expect(within(toolbar()).getByRole("combobox", { name: "Period" }).textContent).toBe("Last 30 Days");
  });
});
