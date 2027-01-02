// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { writePins } from "../ui/features";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { Platform } from "../platform/types";
import { SCAN_SUMMARY_STORAGE_KEY } from "../scan-summary";
import { AS_OF, STATUS, doc, fail, fakeCli, fakePlatform, fakeShell, inShell, pageInfo, renderWith, sessionList } from "../testing/harness";
import Overview from "./Overview";
import { takeStartRequest } from "./workspace/start-request";

const sessionRef = (n: number) => `sref1_${n.toString(16).padStart(64, "0")}`;
const session = (n: number) => ({
  session_id: `s-${n}`,
  session_ref: sessionRef(n + 1),
  tool: n % 2 === 0 ? "codex" : "claude-code",
  project_root: `/work/project-${n}`,
  updated_at: "2026-11-13T09:00:00Z",
  goal: { source: "extracted", text: `Goal ${n}`, status: "active", revision: 1 },
  active_constraints: 0,
  pending_extraction: false,
  pending_question: false,
});

const attention = (items: number) => ({
  as_of: AS_OF,
  provider_counts: { codex: items },
  total_groups: items ? 1 : 0,
  total_items: items,
  groups: [],
  page: pageInfo(items ? 1 : 0, 1, 5),
});

const summary = JSON.parse(readFileSync("src/cli/testdata/finops-summary.json", "utf8")) as { data: { coding: Record<string, unknown> } };
const priced = { ...summary, data: { ...summary.data, coding: { ...summary.data.coding, estimated_usd_nanos: 12_400_000_000, priced_units: 3, unpriced_units: 0 } } };

const blockedEntry = (over: Record<string, unknown> = {}) => ({
  ts: "2026-11-13T10:38:00Z", kind: "rule", finding_id: "f-1", session_ref: sessionRef(2), rule_id: "no-install-scripts", title: "Run a downloaded install script",
  category: "rule", severity: "high", mode: "block", tool: "Bash", outcome: "blocked", ...over,
});
const todayDoc = (blocked: unknown[]) => ({
  schema_version: 1, as_of: AS_OF, date: "2026-11-13", since: "2026-11-13T00:00:00Z", blocked, allowed: [], watched: [], acknowledged: [],
  scanner: "local", model_service: "local", blocked_page: pageInfo(blocked.length, 1, 10), allowed_page: pageInfo(0, 1, 10),
});
const routes = {
  today: { lines: [doc(todayDoc([blockedEntry({ ts: "2026-11-13T09:00:00Z", finding_id: "f-0", title: "Older block" }), blockedEntry()]))] },
  status: { lines: [doc(STATUS)] },
  attention: { lines: [doc(attention(34))] },
  "session list": sessionList(Array.from({ length: 10 }, (_, n) => session(n)), pageInfo(48)),
  "session list --state needs-you": sessionList([], pageInfo(9)),
  "session list --state on-track": sessionList([], pageInfo(39)),
  "finops summary --query-stdin": { lines: [JSON.stringify(priced)] },
  "lms status": { lines: [doc({ available: true, providers: [], compilation: { provider: "codex", model: "gpt-5", effort: "medium" } })] },
};
/** `lms status` on a Mac where setup finished but no default model was ever saved. */
const noDefaultModel = { lines: [doc({ available: true, providers: [], compilation: { reason: "choose a default model in OpenBox Settings or with openbox config set --json" } })] };


function show(cli = fakeCli(routes), platform?: Partial<Platform>, onOpenFinding?: (entry: unknown) => void) {
  const shell = fakeShell();
  renderWith(inShell(<Overview onOpenFinding={onOpenFinding} />, shell), cli, platform ? fakePlatform(cli, platform) : undefined);
  return { onNavigate: vi.mocked(shell.navigate), onOpenSession: vi.mocked(shell.openSession), onOpenSettings: vi.mocked(shell.openSettings), shell };
}

const tile = async (label: string, value: string) => {
  const node = await screen.findByText(label);
  await waitFor(() => expect(within(node.closest('[data-slot="tile"]') as HTMLElement).getByText(value)).toBeTruthy());
};
const card = (title: string) => screen.getByRole("heading", { name: title }).closest('[data-slot="card"]') as HTMLElement;
const empty = { ...routes, "session list": sessionList([], pageInfo(0)), "session list --state needs-you": sessionList([], pageInfo(0)), "session list --state on-track": sessionList([], pageInfo(0)) };

beforeEach(() => localStorage.clear());

describe("Overview", () => {
  it("is titled Overview and shows the four figures, from the same counts as everywhere else", async () => {
    show();
    expect(await screen.findByRole("heading", { name: "Overview" })).toBeTruthy();
    await tile("Active chats", "48");
    await tile("Blocked today", "1");
    await tile("Findings today", "2");
    await tile("Cost this week", "$12.40");
  });

  it("reads this week's cost for the local week, with every filter cleared", async () => {
    const cli = fakeCli(routes);
    show(cli);
    await tile("Cost this week", "$12.40");
    const call = cli.calls.find((c) => c.args.join(" ") === "finops summary --query-stdin")!;
    const query = JSON.parse(call.stdin!) as Record<string, string>;
    expect(new Date(query.start!).getDay()).toBe(1);
    expect(query).toEqual(expect.objectContaining({ provider: "", work_type: "", project: "", model: "", timezone: expect.any(String) }));
  });

  it("says a partly priced week in the label, so the figure stays whole", async () => {
    const partial = { ...priced, data: { ...priced.data, coding: { ...priced.data.coding, unpriced_units: 2 } } };
    show(fakeCli({ ...routes, "finops summary --query-stdin": { lines: [JSON.stringify(partial)] } }));
    await tile("Cost this week (so far)", "$12.40");
    expect(screen.queryByText(/\(partial\)/)).toBeNull();
  });

  it("shows a dash for this week's cost, and why, when usage can't be read", async () => {
    show(fakeCli({ ...routes, "finops summary --query-stdin": fail("finops_disabled", "Costs is off") }));
    await tile("Cost this week", "—");
    expect(await screen.findByText("Couldn’t load costs")).toBeTruthy();
  });

  it("says how many actions need the person, and Show decisions opens Decisions", async () => {
    const props = show();
    const banner = (await screen.findByText("34 actions need you")).closest('[data-slot="alert"]') as HTMLElement;
    fireEvent.click(within(banner).getByRole("button", { name: "Review now" }));
    expect(props.onNavigate).toHaveBeenCalledWith("attention");
  });

  it("says one action in the singular, and nothing when none wait", async () => {
    show(fakeCli({ ...routes, attention: { lines: [doc(attention(1))] } }));
    expect(await screen.findByText("1 action needs you")).toBeTruthy();
    cleanup();
    show(fakeCli({ ...routes, attention: { lines: [doc(attention(0))] } }));
    await screen.findByText("Goal 0");
    expect(screen.queryByText(/needs? you$/)).toBeNull();
  });

  it("leads with an agent Catalyst can't see, with Fix it", async () => {
    const tools = [{ provider: "claude-code", installed: true, selected: true, governed: false }, { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" }];
    const props = show(fakeCli({ ...routes, status: { lines: [doc({ ...STATUS, tools })] } }));
    const callout = (await screen.findByText("Catalyst can’t see Claude Code")).closest('[data-slot="alert"]') as HTMLElement;
    fireEvent.click(within(callout).getByRole("button", { name: "Fix it" }));
    expect(props.onNavigate).toHaveBeenCalledWith("protection");
  });

  it("lists three recent chats with project, agent and state, each opening its chat, and Show all opens the Workspace", async () => {
    const props = show();
    await screen.findByText("Goal 0");
    const recent = card("Recent chats");
    const rows = recent.querySelectorAll("[data-session-row]");
    expect(rows).toHaveLength(3);
    expect(rows[1]!.textContent).toContain("project-1 · Claude Code · Active");
    expect(within(rows[1] as HTMLElement).getByText("On track")).toBeTruthy();
    fireEvent.click(within(recent).getByRole("button", { name: "Open Goal 2" }));
    expect(props.onOpenSession).toHaveBeenCalledWith(sessionRef(3), undefined, expect.objectContaining({ project_root: "/work/project-2" }));
    expect(props.onOpenSession).toHaveBeenCalledTimes(1);
    fireEvent.click(within(recent).getByRole("button", { name: "Show all" }));
    expect(props.onNavigate).toHaveBeenCalledWith("sessions");
  });

  it("shows today's latest block, and View opens its finding", async () => {
    const onOpenFinding = vi.fn();
    show(fakeCli(routes), undefined, onOpenFinding);
    const latest = await waitFor(() => card("Latest block"));
    expect(latest.textContent).toContain("Run a downloaded install script");
    expect(latest.textContent).toContain("project-1 · Claude Code");
    expect(within(latest).getByText("Blocked")).toBeTruthy();
    fireEvent.click(within(latest).getByRole("button", { name: "View: Run a downloaded install script" }));
    expect(onOpenFinding).toHaveBeenCalledWith(expect.objectContaining({ finding_id: "f-1" }));
  });

  it("offers Decide for a block waiting on an answer, which opens Decisions", async () => {
    const props = show(fakeCli({ ...routes, today: { lines: [doc(todayDoc([blockedEntry({ outcome: "needs_answer" })]))] } }));
    const latest = await waitFor(() => card("Latest block"));
    fireEvent.click(within(latest).getByRole("button", { name: "Decide: Run a downloaded install script" }));
    expect(props.onNavigate).toHaveBeenCalledWith("attention");
  });

  it("shows no Latest block when nothing was stopped today", async () => {
    show(fakeCli({ ...routes, today: { lines: [doc(todayDoc([]))] } }));
    await screen.findByText("Goal 0");
    expect(screen.queryByRole("heading", { name: "Latest block" })).toBeNull();
  });

  it("lists connected agents with Checks on, Off for lost coverage, and Show all opens Agents", async () => {
    const tools = [
      { provider: "claude-code", installed: true, selected: true, governed: false },
      { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" },
      { provider: "muse", installed: true, selected: false, governed: false },
    ];
    const props = show(fakeCli({ ...routes, status: { lines: [doc({ ...STATUS, tools })] } }));
    await screen.findByText("Goal 0");
    const protection = card("Agents");
    await within(protection).findByText("Codex");
    expect(protection.textContent).toContain("Checks on · first action seen");
    expect(within(protection).getByText("Checks on")).toBeTruthy();
    expect(protection.textContent).toContain("Not connected");
    expect(protection.textContent).not.toContain("Muse");
    fireEvent.click(within(protection).getByRole("button", { name: "Show all" }));
    expect(props.onNavigate).toHaveBeenCalledWith("protection");
  });

  it.each([["paused", "Paused"], ["pausing", "Changing…"]])("shows every connected agent %s as %s", async (lifecycle, label) => {
    const tools = [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" }];
    show(fakeCli({ ...routes, status: { lines: [doc({ ...STATUS, tools, protection_lifecycle: lifecycle })] } }));
    await screen.findByText("Goal 0");
    expect((await within(card("Agents")).findAllByText(label)).length).toBeGreaterThan(0);
  });

  it("says Catalyst is paused at the top, with Resume, which opens Settings where this build has no pause control", async () => {
    const tools = [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" }];
    const props = show(fakeCli({ ...routes, status: { lines: [doc({ ...STATUS, tools, protection_lifecycle: "paused" })] } }));
    const callout = (await screen.findByText("Catalyst is paused")).closest('[data-slot="alert"]') as HTMLElement;
    expect(callout.textContent).toContain("Agents aren’t being checked. Actions run without Catalyst until you resume.");
    fireEvent.click(within(callout).getByRole("button", { name: "Resume" }));
    expect(props.onOpenSettings).toHaveBeenCalledWith("general");
  });

  it.each(["resuming", "recovery_required"] as const)("says why Resume didn't finish (%s), with a retry, and never that Catalyst is updating", async (phase) => {
    const tools = [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" }];
    const reason = "Catalyst can't read ~/.claude/settings.json. Fix the file, then resume again.";
    const stopped = { phase, eligible: true, busy: false, message: reason, reason: "" };
    const change = vi.fn(async () => stopped);
    const platform: Partial<Platform> = { protectionLifecycle: { status: async () => stopped, subscribe: async () => () => undefined, change } };
    show(fakeCli({ ...routes, status: { lines: [doc({ ...STATUS, tools, protection_lifecycle: phase })] } }), platform);
    // The host gives recovery_required also when it can't read the state, so it isn't a failed Resume yet.
    await screen.findByText(reason);
    const callout = screen.getByRole("region", { name: phase === "resuming" ? "Catalyst couldn’t resume" : "Catalyst needs your attention" });
    expect(document.body.textContent).not.toContain("is updating");
    expect(screen.queryByText("Catalyst needs attention")).toBeNull();
    fireEvent.click(within(callout).getByRole("button", { name: "Try resuming again" }));
    expect(change).toHaveBeenCalledWith("resume");
    expect((await screen.findByRole("region", { name: "Catalyst couldn’t resume" })).textContent).toContain(reason);
  });

  it("says when the app couldn't confirm protection, though the status document has no pause", async () => {
    const unread = { phase: "recovery_required" as const, eligible: false, busy: false, message: "Catalyst could not verify the operation.", reason: "" };
    show(fakeCli(routes), { protectionLifecycle: { status: async () => unread, subscribe: async () => () => undefined, change: vi.fn() } });
    expect((await screen.findByRole("region", { name: "Catalyst needs your attention" })).textContent).toContain(unread.message);
  });

  it("offers Run Security Check when none has run", async () => {
    const props = show();
    await screen.findByText("Goal 0");
    const agents = card("Agents");
    expect(agents.textContent).toContain("Not run yet");
    expect(within(agents).queryByRole("button", { name: "See results" })).toBeNull();
    fireEvent.click(within(agents).getByRole("button", { name: "Run Security Check" }));
    expect(props.onNavigate).toHaveBeenCalledWith("protection");
  });

  it("gives the Security Check's short result, and See results opens Agents", async () => {
    localStorage.setItem(SCAN_SUMMARY_STORAGE_KEY, JSON.stringify({
      schema_version: 1, scanned_at: "2026-11-13T06:00:00Z", outcome: "complete",
      counts: { scanned: 4, skipped: 0, truncated: 0, unavailable: 0, findings: 0 }, severity_counts: {}, corpus_version: "v1",
    }));
    const props = show();
    await screen.findByText("Goal 0");
    const protection = card("Agents");
    expect(protection.textContent).toContain("Security Check");
    expect(protection.textContent).toContain("No issues flagged");
    fireEvent.click(within(protection).getByRole("button", { name: "See results" }));
    expect(props.onNavigate).toHaveBeenCalledWith("protection");
  });

  it("with no history, offers the first chat instead of sessions and protection, opening it in the Workspace", async () => {
    const launch = vi.fn(async () => null);
    const props = show(fakeCli(empty), { bundledSessions: { launch, status: vi.fn(), restart: vi.fn(), cancel: vi.fn() } });
    const first = await screen.findByRole("region", { name: "See your first action" });
    expect(first.textContent).toContain("Open a new chat in the Workspace. The first prompt is written for you. Send it when you’re ready.");
    expect(screen.queryByRole("heading", { name: "Recent chats" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Agents" })).toBeNull();
    // Day one has no figures: the tiles wait until there is a chat.
    expect(document.querySelector('[data-slot="tile"]')).toBeNull();
    fireEvent.click(within(first).getByRole("button", { name: "Start a chat" }));
    // Agents run in the Workspace, with Codex chosen and the first prompt written; never in Terminal.
    expect(props.onNavigate).toHaveBeenCalledWith("sessions");
    expect(takeStartRequest()).toEqual({ provider: "codex", text: "Read the README and tell me how to run the tests." });
    expect(launch).not.toHaveBeenCalled();
  });

  it("opens the Workspace from the first chat where this build can't start an agent", async () => {
    const props = show(fakeCli(empty));
    const first = await screen.findByRole("region", { name: "See your first action" });
    fireEvent.click(within(first).getByRole("button", { name: "Start a chat" }));
    expect(props.onNavigate).toHaveBeenCalledWith("sessions");
  });

  it("lists the features pinned in Explore features, each opening where it lives, and nothing when none are", async () => {
    const { onNavigate } = show();
    await screen.findByText("Goal 0");
    expect(screen.queryByRole("region", { name: "Pinned features" })).toBeNull();
    act(() => writePins(["F09"]));
    const pinned = await screen.findByRole("region", { name: "Pinned features" });
    expect(pinned.textContent).toContain("Rules");
    fireEvent.click(within(pinned).getByRole("button", { name: "Open" }));
    expect(onNavigate).toHaveBeenCalledWith("rules");
  });

  it("asks for a default model while none is saved, and opens Settings → General to choose one", async () => {
    const props = show(fakeCli({ ...routes, "lms status": noDefaultModel }));
    const callout = (await screen.findByText("Choose a default model")).closest('[data-slot="alert"]') as HTMLElement;
    fireEvent.click(within(callout).getByRole("button", { name: "Choose…" }));
    expect(props.onOpenSettings).toHaveBeenCalledWith("general");
  });

  it("keeps other cards usable when one read fails, and retries only that read", async () => {
    const cli = fakeCli({ ...routes, "session list": [fail("read_failed", "Sessions could not be read"), sessionList([session(0)])] });
    show(cli);
    await screen.findByText("34 actions need you");
    const recent = await waitFor(() => card("Recent chats"));
    expect(within(recent).getByRole("alert").textContent).toContain("Sessions could not be read");
    fireEvent.click(within(recent).getByRole("button", { name: "Try again" }));
    expect(await within(recent).findByText("Goal 0")).toBeTruthy();
    expect(cli.argsOf().filter((args) => args === "session list")).toHaveLength(2);
    expect(cli.argsOf().filter((args) => args === "attention")).toHaveLength(1);
  });
});
