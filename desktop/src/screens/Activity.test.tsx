// @vitest-environment jsdom
import { fireEvent, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { ActivityDoc, ActivityGroup } from "../cli/types";
import { AS_OF, doc, fail, fakeCli, fakeShell, inShell, pageInfo, renderWith, sessionList } from "../testing/harness";
import Activity from "./Activity";

const REF = "sref1_" + "a".repeat(64);

function group(overrides: Partial<ActivityGroup> = {}): ActivityGroup {
  return {
    session_ref: REF,
    session_id: "session-hidden",
    provider: "codex",
    project: "openbox-desktop",
    project_root: "/work/openbox-desktop",
    cause: "drift",
    goal_revision: 3,
    goal_context: "Goal revision 3",
    goal_text: "Ship the Activity redesign",
    count: 3,
    outcome_counts: { blocked: 1, warned: 0, resolved: 1, retried: 1 },
    last_at: "2026-11-09T15:04:00Z",
    samples: [
      { id: "event-hidden", at: "2026-11-09T15:04:00Z", outcome: "blocked" },
      { id: "response-hidden", at: "2026-11-09T15:03:00Z", outcome: "resolved" },
    ],
    route: { type: "open_session", session_ref: REF },
    ...overrides,
  };
}

function activity(groups: ActivityGroup[], number = 1, total = groups.length): ActivityDoc {
  return {
    schema_version: 1,
    since: "2026-11-09T00:00:00Z",
    summary: { blocked: 1, warned: 1204, resolved: 1, retried: 0, history_gaps: 0 },
    groups,
    page: pageInfo(total, number, 6),
  };
}
const reply = (value: ActivityDoc) => ({ lines: [doc(value as unknown as Record<string, unknown>)] });

const today = {
  date: "2026-11-09",
  since: "2026-11-09T00:00:00Z",
  blocked: [],
  allowed: [],
  watched: [{ category: "context-exfiltration", count: 2 }],
  acknowledged: [],
  scanner: "running",
  model_service: "available",
  blocked_page: pageInfo(0),
  allowed_page: pageInfo(0),
};
const review = {
  window: "7 days",
  since: "2026-11-02T00:00:00Z",
  rules: [
    { rule: "dangerous_commands/curl-pipe-shell", title: "Pipe to a shell", kind: "safety", category: "dangerous_commands", blocked: 2, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: AS_OF },
    { rule: "no-backend", title: "No backend edits", kind: "rule", category: "rule", blocked: 1, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: AS_OF },
  ],
  settings_file: "",
  page: pageInfo(2),
};

afterEach(() => vi.restoreAllMocks());
const toolbar = () => document.querySelector('[data-slot="toolbar"]') as HTMLElement;
function choose(label: string, option: string) {
  fireEvent.pointerDown(within(toolbar()).getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
}
function show(cli: ReturnType<typeof fakeCli>) {
  vi.spyOn(Date.prototype, "toISOString").mockReturnValue(AS_OF);
  const shell = fakeShell();
  const onOpenFinding = vi.fn();
  renderWith(inShell(<Activity onOpenFinding={onOpenFinding} />, shell), cli);
  return { onOpenFinding, onOpenSession: vi.mocked(shell.openSession), onOpenSettings: vi.mocked(shell.openSettings), onOpenRule: vi.mocked(shell.openRule) };
}

describe("Activity", () => {
  it("puts its views and filters in the toolbar, each view with its own", async () => {
    show(fakeCli({ "activity --since today": reply(activity([group()])), [`today --as-of ${AS_OF}`]: { lines: [doc(today)] }, [`review --since 7d --as-of ${AS_OF}`]: { lines: [doc(review)] } }));
    expect(within(toolbar()).getByRole("heading", { name: "Activity" })).toBeTruthy();
    expect(within(toolbar()).getAllByRole("tab").map((tab) => tab.textContent)).toEqual(["Goal Checks", "Findings", "Rule Activity"]);
    expect(screen.getByRole("tab", { name: "Goal Checks" }).getAttribute("aria-selected")).toBe("true");
    expect(within(toolbar()).getAllByRole("combobox").map((box) => box.getAttribute("aria-label"))).toEqual(["Period", "Agent"]);
    expect(within(toolbar()).getByRole("combobox", { name: "Period" }).textContent).toBe("Today");
    fireEvent.click(screen.getByRole("tab", { name: "Findings" }));
    expect(within(toolbar()).queryAllByRole("combobox")).toEqual([]);
    fireEvent.click(screen.getByRole("tab", { name: "Rule Activity" }));
    expect(within(toolbar()).getAllByRole("combobox").map((box) => box.textContent)).toEqual(["Last 7 Days"]);
    // No page subtitle, no panel description, no Refresh button.
    expect(screen.queryByText(/across your sessions|When agents went off/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Refresh" })).toBeNull();
  });

  it("shows each goal check as one row, with the period's outcomes as badges on the card, and opens its session on the Timeline", async () => {
    const { onOpenSession } = show(fakeCli({ "activity --since today": reply(activity([group()])) }));
    const card = (await screen.findByRole("heading", { name: "Goal Checks" })).closest('[data-slot="card"]') as HTMLElement;
    const header = within(card.querySelector('[data-slot="card-header"]') as HTMLElement);
    expect(header.getByText("1 Blocked")).toBeTruthy();
    expect(header.getByText("1,204 Warned")).toBeTruthy();
    expect(header.getByText("1 Resolved")).toBeTruthy();
    expect(header.queryByText(/Retried/)).toBeNull();
    const row = (await within(card).findByText("Ship the Activity redesign")).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(within(row).getByText("Ship the Activity redesign").closest("[data-user-content]")).toBeTruthy();
    expect(row.textContent).toContain("openbox-desktop · Off Goal");
    // The agent shows as its logo; its name stays for VoiceOver only.
    expect(within(row).getByText("Codex").className).toContain("sr-only");
    expect(row.textContent).not.toContain("session-hidden");
    expect(row.textContent).not.toContain("event-hidden");
    fireEvent.click(row);
    expect(onOpenSession).toHaveBeenCalledWith(REF, "timeline");
  });

  it("titles a check with no recorded goal by its session's goal, first line only", async () => {
    const other = "sref1_" + "b".repeat(64);
    const items = [group({ goal_text: undefined }), group({ goal_text: undefined, session_ref: other, route: { type: "open_session", session_ref: other }, session_id: "two" })];
    const sessions = sessionList([
      { session_id: "session-hidden", session_ref: REF, tool: "codex", project_root: "/work/openbox-desktop", updated_at: AS_OF, goal: { source: "cli", text: "Port the shell\nand every screen", status: "active", revision: 3 }, active_constraints: 0, pending_extraction: false, pending_question: false },
      { session_id: "two", session_ref: other, tool: "codex", project_root: "/work/openbox-desktop", updated_at: AS_OF, goal: { source: "cli", text: "", status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false },
    ]);
    show(fakeCli({ "activity --since today": reply(activity(items)), "session list --all": sessions }));
    const row = (await screen.findByText("Port the shell")).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(row.textContent).toContain("openbox-desktop · Off Goal");
    // A session with no goal either keeps the check's own name.
    expect(screen.getByText("Goal check")).toBeTruthy();
  });

  it("names a check without a recorded goal by its cause, and leaves one without a session unopenable", async () => {
    const items = [
      group({ goal_text: undefined, cause: "constraint,drift", route: undefined, session_ref: undefined }),
      group({ goal_text: undefined, cause: "internal_unknown_key", session_id: "two" }),
    ];
    const { onOpenSession } = show(fakeCli({ "activity --since today": reply(activity(items)), "session list --all": sessionList([]) }));
    const combined = (await screen.findByText("Goal and session rule check")).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(combined.getAttribute("role")).toBeNull();
    fireEvent.click(combined);
    expect(onOpenSession).not.toHaveBeenCalled();
    expect(screen.getByText("Session check")).toBeTruthy();
    expect(screen.queryByText("internal_unknown_key")).toBeNull();
    expect(screen.queryByText("Goal revision 3")).toBeNull();
  });

  it("filters by period and agent from the toolbar and pages as the CLI does", async () => {
    const groups = Array.from({ length: 7 }, (_, index) => group({ goal_text: `Goal ${index}`, session_id: `session-${index}` }));
    const cli = fakeCli({
      "activity --since today": reply(activity([group()])),
      "activity --since 7d --provider codex": reply(activity(groups.slice(0, 6), 1, 7)),
      [`activity --since 7d --provider codex --page 2 --as-of ${AS_OF}`]: reply(activity(groups.slice(6), 2, 7)),
      "activity --since 7d": reply(activity(groups.slice(0, 6), 1, 7)),
    });
    show(cli);
    await screen.findByText("Ship the Activity redesign");
    choose("Period", "Last 7 Days");
    choose("Agent", "Codex");
    await screen.findByText("Goal 0");
    expect(screen.queryByText(/Showing 6 of 7/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(await screen.findByText("Goal 6")).toBeTruthy();
    expect(cli.argsOf()).toContain(`activity --since 7d --provider codex --page 2 --as-of ${AS_OF}`);
  });

  it("says when there are no goal checks in the period", async () => {
    show(fakeCli({ "activity --since today": reply(activity([])) }));
    expect(await screen.findByText("No goal checks today")).toBeTruthy();
  });

  it("shows a retry state for a failed goal check read", async () => {
    show(fakeCli({ "activity --since today": [fail("failed", "activity unavailable"), reply(activity([group()]))] }));
    expect((await screen.findByRole("alert")).textContent).toContain("activity unavailable");
    fireEvent.click(screen.getByRole("button", { name: "Try Again" }));
    expect(await screen.findByText("Ship the Activity redesign")).toBeTruthy();
  });

  it("opens Safety Checks from a watched finding's drawer", async () => {
    const { onOpenSettings } = show(fakeCli({ "activity --since today": reply(activity([])), [`today --as-of ${AS_OF}`]: { lines: [doc(today)] } }));
    fireEvent.click(screen.getByRole("tab", { name: "Findings" }));
    fireEvent.click(await screen.findByText("Context exfiltration"));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Open Safety Checks" }));
    expect(onOpenSettings).toHaveBeenCalledWith("safety");
  });

  it("opens a rule in its Edit Rule on Rules and a safety check in Safety Checks from Rule Activity", async () => {
    const { onOpenSettings, onOpenRule } = show(fakeCli({ "activity --since today": reply(activity([])), [`review --since 7d --as-of ${AS_OF}`]: { lines: [doc(review)] } }));
    fireEvent.click(screen.getByRole("tab", { name: "Rule Activity" }));
    fireEvent.click(await screen.findByText("No backend edits"));
    expect(onOpenRule).toHaveBeenCalledWith("no-backend");
    fireEvent.click(screen.getByText("Pipe to a shell"));
    expect(onOpenSettings).toHaveBeenCalledWith("safety");
  });
});
