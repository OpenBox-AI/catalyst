// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { AS_OF, STATUS, doc, fail, fakeCli, fakeShell, inShell, pageInfo, renderWith, sessionList } from "../testing/harness";
import Overview from "./Overview";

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

const routes = {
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

function show(cli = fakeCli(routes)) {
  const shell = fakeShell();
  renderWith(inShell(<Overview />, shell), cli);
  return { onNavigate: vi.mocked(shell.navigate), onOpenSession: vi.mocked(shell.openSession), onOpenSettings: vi.mocked(shell.openSettings) };
}

const metric = async (label: string, value: string) => {
  const node = await screen.findByText(label);
  await waitFor(() => expect(within(node.closest('[data-slot="card"]') as HTMLElement).getByText(value)).toBeTruthy());
};
const card = (title: string) => screen.getByRole("heading", { name: title }).closest('[data-slot="card"]') as HTMLElement;

beforeEach(() => localStorage.clear());

describe("Overview", () => {
  it("titles the window toolbar and shows four metrics, with no page subtitle", async () => {
    show();
    const toolbar = document.querySelector('[data-slot="toolbar"]') as HTMLElement;
    expect(within(toolbar).getByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    await metric("Active sessions", "48");
    await metric("Blocked today", "1");
    await metric("Findings today", "2");
    await metric("Cost this week", "$12.40");
  });

  it("reads this week's cost from FinOps for the local week, with every filter cleared", async () => {
    const cli = fakeCli(routes);
    show(cli);
    await metric("Cost this week", "$12.40");
    const call = cli.calls.find((c) => c.args.join(" ") === "finops summary --query-stdin")!;
    const query = JSON.parse(call.stdin!) as Record<string, string>;
    expect(new Date(query.start!).getDay()).toBe(1);
    expect(query).toEqual(expect.objectContaining({ provider: "", work_type: "", project: "", model: "", timezone: expect.any(String) }));
  });

  it("says a partly priced week in the label, so the figure stays whole", async () => {
    const partial = { ...priced, data: { ...priced.data, coding: { ...priced.data.coding, unpriced_units: 2 } } };
    show(fakeCli({ ...routes, "finops summary --query-stdin": { lines: [JSON.stringify(partial)] } }));
    await metric("Cost this week, partial", "$12.40");
    expect(screen.queryByText(/\(partial\)/)).toBeNull();
    expect(screen.queryByText("Cost this week")).toBeNull();
  });

  it("shows a dash for this week's cost when FinOps can't be read", async () => {
    show(fakeCli({ ...routes, "finops summary --query-stdin": fail("finops_disabled", "FinOps is off") }));
    await metric("Cost this week", "—");
  });

  it("says how many decisions wait, and opens Decisions", async () => {
    const props = show();
    const callout = await screen.findByText("34 decisions waiting");
    fireEvent.click(within(callout.closest('[data-slot="alert"]') as HTMLElement).getByRole("button", { name: "Show Decisions" }));
    expect(props.onNavigate).toHaveBeenCalledWith("attention");
  });

  it("shows no decision callout when none wait", async () => {
    show(fakeCli({ ...routes, attention: { lines: [doc(attention(0))] } }));
    await screen.findByText("Goal 0");
    expect(screen.queryByText(/decisions? waiting/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Show Decisions" })).toBeNull();
  });

  it("asks for a default model while none is saved, and opens Settings → General to choose one", async () => {
    const props = show(fakeCli({ ...routes, "lms status": noDefaultModel }));
    const callout = (await screen.findByText("Choose a default model")).closest('[data-slot="alert"]') as HTMLElement;
    const buttons = within(callout).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual(["Choose…"]);
    fireEvent.click(buttons[0]!);
    expect(props.onOpenSettings).toHaveBeenCalledWith("general");
  });

  it("does not ask for a default model once one is saved", async () => {
    const cli = fakeCli(routes);
    show(cli);
    await screen.findByText("Goal 0");
    await waitFor(() => expect(cli.argsOf()).toContain("lms status"));
    await screen.findByText("34 decisions waiting");
    expect(screen.queryByText("Choose a default model")).toBeNull();
  });

  it("lists the five latest sessions as one-line rows that open their session", async () => {
    const props = show();
    await screen.findByText("Goal 0");
    const recent = card("Recent Sessions");
    expect(recent.querySelectorAll("[data-session-row]")).toHaveLength(5);
    fireEvent.click(within(recent).getByText("Goal 2"));
    expect(props.onOpenSession).toHaveBeenCalledWith(sessionRef(3), "goal", expect.objectContaining({ project_root: "/work/project-2" }));
    fireEvent.click(within(recent).getByRole("button", { name: "Show All" }));
    expect(props.onNavigate).toHaveBeenCalledWith("sessions");
  });

  it("lists each installed agent with its protection state, and opens Protection", async () => {
    const props = show();
    await screen.findByText("Codex");
    const protection = card("Protection");
    const rows = within(protection).getAllByRole("button", { name: /Claude Code|Codex/ });
    expect(rows.map((row) => row.textContent)).toEqual(["Claude CodeOff", "CodexProtected"]);
    fireEvent.click(rows[1]!);
    expect(props.onNavigate).toHaveBeenCalledWith("protection");
    fireEvent.click(within(protection).getByRole("button", { name: "Show All" }));
    expect(props.onNavigate).toHaveBeenCalledTimes(2);
  });

  // Pause leaves the administrator-owned hooks in place, so a paused agent stays governed.
  it.each([["paused", "Paused"], ["pausing", "Changing…"], ["resuming", "Changing…"]])("shows every governed agent %s as %s, never Protected", async (lifecycle, label) => {
    const tools = [
      { provider: "claude-code", installed: true, selected: true, governed: true, hooks_state: "managed" },
      { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" },
      { provider: "muse", installed: true, selected: false, governed: false },
    ];
    const status = { ...STATUS, tools, protection_lifecycle: lifecycle, health: lifecycle === "paused" ? "paused" : "ok" };
    show(fakeCli({ ...routes, status: { lines: [doc(status)] } }));
    await screen.findByText("Codex");
    const rows = within(card("Protection")).getAllByRole("button", { name: /Claude Code|Codex|Muse Code/ });
    expect(rows.map((row) => row.textContent)).toEqual([`Claude Code${label}`, `Codex${label}`, "Muse CodeOff"]);
    expect(within(card("Protection")).queryByText("Protected")).toBeNull();
  });

  it("no longer shows the activity preview, the last scan or a whole-history read", async () => {
    const cli = fakeCli(routes);
    show(cli);
    await screen.findByText("Goal 0");
    expect(screen.queryByText(/Last system scan|Recent activity/)).toBeNull();
    expect(cli.argsOf().some((args) => args.startsWith("activity") || args === "today" || args === "session list --all")).toBe(false);
  });

  it("keeps other cards usable when one read fails, and retries only that read", async () => {
    const cli = fakeCli({ ...routes, "session list": [fail("read_failed", "Sessions could not be read"), sessionList([session(0)])] });
    show(cli);
    await screen.findByText("34 decisions waiting");
    const recent = card("Recent Sessions");
    expect(within(recent).getByRole("alert").textContent).toContain("Sessions could not be read");
    fireEvent.click(within(recent).getByRole("button", { name: "Try Again" }));
    expect(await within(recent).findByText("Goal 0")).toBeTruthy();
    expect(cli.argsOf().filter((args) => args === "session list")).toHaveLength(2);
    expect(cli.argsOf().filter((args) => args === "attention")).toHaveLength(1);
  });
});
