// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { doc, ev, fail, fakeCli, renderWith } from "../testing/harness";
import { action, listDoc, TIMELINE_SNAPSHOT, turn } from "../testing/timeline-documents";
import { MenuHubContext, createMenuHub, type MenuStatePart } from "../ui/menu";
import Session from "./Session";

const SESSION_REF = `sref1_${"b".repeat(64)}`;
const goal = { source: "extracted", text: "Fix login\nand the session tests", status: "active", revision: 1 };
const entry = { session_id: "s1", session_ref: SESSION_REF, tool: "codex", project_root: "/r/api", updated_at: "2026-11-10T09:00:00Z", goal, active_constraints: 0, pending_extraction: false, pending_question: false };
const detail = (over: Record<string, unknown> = {}) => ({ lines: [doc({ session_id: "s1", session_ref: SESSION_REF, tool: "codex", project_root: "/r/api", prompt_revision: 1, goal, constraints: [], ...over })] });
const timeline = (files: { path: string; memory_type?: string }[] = []) => {
  const item = action(1, "2026-11-10T08:00:00Z", "exec_command", '{"command":"ls /r/api/src"}', "ok");
  return { lines: [JSON.stringify({ ...listDoc([turn([item])], [item], {}, files), session_ref: SESSION_REF })] };
};
const showKey = `session show --session-ref ${SESSION_REF}`;
const released = { ...goal, text: "", status: "released", revision: 2 };
const changed = { lines: [ev("result", { ok: true })] };

const toolbar = () => document.querySelector('[data-slot="toolbar"]') as HTMLElement;
function sessionAction(item: string) {
  fireEvent.pointerDown(within(toolbar()).getByRole("button", { name: "Chat actions" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(screen.getByRole("menuitem", { name: item }));
}

/** Renders the session page under a menu hub, as the app window does, and reports what it publishes. */
function withMenu(ui: ReactNode) {
  const published: MenuStatePart[] = [];
  const hub = createMenuHub((part) => published.push(part));
  return { hub, published, ui: <MenuHubContext.Provider value={hub}>{ui}</MenuHubContext.Provider> };
}

describe("Session", () => {
  it("shows the undecided check and the reminder as informational actions", async () => {
    const at = "2026-11-10T08:00:00Z";
    const items = [
      action(1, at, "Bash", "git status", "not_checked", { check_reason: "Goal check could not decide" }),
      action(2, at, "Write", "README.md", "reminded"),
    ];
    const lines = [JSON.stringify({ ...listDoc([turn(items)], items), session_ref: SESSION_REF })];
    const cli = fakeCli({ [showKey]: detail(), [`timeline --session-ref ${SESSION_REF} --from-end`]: { lines } });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />, cli);
    fireEvent.click(screen.getByRole("tab", { name: "Timeline" }));
    expect(await screen.findByText("Goal check could not decide")).toBeTruthy();
    expect(screen.getAllByText("Unknown").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Allowed").length).toBeGreaterThan(0);
    expect(document.querySelector('[data-slot="problem"]')).toBeNull();
  });

  it.each([goal, released])("keeps only session controls in the actions menu when $status", async (current) => {
    const cli = fakeCli({ [showKey]: detail({ goal: current }) });
    renderWith(<Session sessionRef={SESSION_REF} entry={{ ...entry, goal: current }} onBack={() => {}} />, cli);
    await screen.findByRole("region", { name: "Goal" });
    const trigger = within(toolbar()).getByRole("button", { name: "Chat actions" });
    trigger.focus();
    fireEvent.keyDown(trigger, { key: "ArrowDown" });
    expect(screen.getAllByRole("menuitem").map((item) => item.textContent)).toEqual([
      "Edit goal…", "Add rule…", "Protect files…", "Hand over this task…", "Stop checking the goal…",
    ]);
  });

  it("keeps restored session history read-only", async () => {
    const cli = fakeCli({ [showKey]: detail({ archived: true }) });
    const { ui, published } = withMenu(<Session sessionRef={SESSION_REF} entry={{ ...entry, archived: true }} onBack={() => {}} />);
    renderWith(ui, cli);
    await screen.findByText("Restored");
    expect(within(toolbar()).queryByRole("button", { name: "Chat actions" })).toBeNull();
    expect(published.at(-1)?.sessionOpen).toBe(false);
  });

  it("titles the toolbar with the goal's first line, the agent's logo, and the project and last activity", async () => {
    const onBack = vi.fn();
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={onBack} />, fakeCli({ [showKey]: detail() }));
    const bar = toolbar();
    const title = within(bar).getByRole("heading", { name: "Fix login" });
    expect(title.querySelector("[title]")?.getAttribute("title")).toBe(goal.text);
    expect(bar.querySelector('[aria-hidden="true"] svg')).toBeTruthy();
    const subtitle = bar.querySelector('[data-slot="toolbar-subtitle"]') as HTMLElement;
    expect(subtitle.textContent).toMatch(/^Codex, api · Last activity /);
    // The agent is named by its logo on screen and by name for VoiceOver only.
    expect(within(subtitle).getByText("Codex,", { exact: false }).className).toContain("sr-only");
    expect(within(bar).getAllByRole("tab").map((tab) => tab.textContent)).toEqual(["Goal & rules", "Timeline", "Changes made"]);
    expect(screen.queryByText("Session details")).toBeNull();
    fireEvent.click(within(bar).getByRole("button", { name: "Back" }));
    expect(onBack).toHaveBeenCalled();
    expect(await screen.findByRole("region", { name: "Goal" })).toBeTruthy();
  });

  it("switches to the timeline, with what to show above the log and search in the toolbar", async () => {
    const cli = fakeCli({ [showKey]: detail(), [`timeline --session-ref ${SESSION_REF} --from-end`]: timeline() });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />, cli);
    expect(within(toolbar()).queryByRole("combobox", { name: "Show" })).toBeNull();
    expect(within(toolbar()).queryByRole("searchbox")).toBeNull();
    fireEvent.click(screen.getByRole("tab", { name: "Timeline" }));
    await waitFor(() => expect(cli.argsOf()).toContain(`timeline --session-ref ${SESSION_REF} --from-end`));
    // The timeline speaks for the session's own agent, with paths relative to its project.
    const row = await screen.findByRole("button", { name: /ls src/ });
    expect(within(row).getByText("ls src")).toBeTruthy();
    // The timeline scrolls inside itself, edge to edge, rather than in a padded page.
    expect(row.closest('[data-slot="page"]')).toBeNull();
    // What to show is chosen above the log, each choice with its count; the raw trace is a link beside them.
    const show = screen.getByRole("radiogroup", { name: "Show" });
    expect(within(toolbar()).queryByRole("radiogroup", { name: "Show" })).toBeNull();
    expect(within(show).getAllByRole("radio").map((o) => o.textContent?.replace(/\s*\d*$/, ""))).toEqual(["All", "Needs a look", "Blocked", "Failed", "Changed files"]);
    fireEvent.click(screen.getByRole("button", { name: "Technical log" }));
    // The raw trace has no search.
    await waitFor(() => expect(within(toolbar()).queryByRole("searchbox")).toBeNull());
    fireEvent.click(screen.getByRole("tab", { name: "Goal & rules" }));
    expect(document.querySelector('[data-slot="page"]')).toBeTruthy();
  });

  it("narrows the conversation from Filters beside Show, counts what is on, and clears it in one press", async () => {
    const fresh = `timeline --session-ref ${SESSION_REF} --from-end`;
    // After the first read, the conversation reads again at that read's snapshot.
    const base = `timeline --session-ref ${SESSION_REF} --snapshot ${TIMELINE_SNAPSHOT}`;
    const cli = fakeCli({ [showKey]: detail(), [fresh]: timeline(), [`${base} --from-end`]: timeline(), [`${base} --from-end --verdict block`]: timeline(), [`${base} --from-end --verdict block --source openbox`]: timeline() });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} initialTab="timeline" onBack={() => {}} />, cli);
    await screen.findByRole("button", { name: /ls src/ });
    fireEvent.click(within(toolbar()).getByRole("button", { name: "Filters" }));
    const drawer = await screen.findByRole("dialog", { name: "Filters" });
    const choose = (filter: string, option: string) => {
      fireEvent.pointerDown(within(drawer).getByRole("combobox", { name: filter }), { button: 0, ctrlKey: false, pointerType: "mouse" });
      fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
    };
    expect(within(drawer).getAllByRole("combobox").map((c) => c.getAttribute("aria-label"))).toEqual(["Kind", "Catalyst decision", "Result", "Record", "Seen by"]);
    fireEvent.pointerDown(within(drawer).getByRole("combobox", { name: "Catalyst decision" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent)).toEqual(["All decisions", "Allowed", "Warned", "Blocked", "Waiting for you", "Halted", "Unknown"]);
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Blocked" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${base} --from-end --verdict block`));
    choose("Seen by", "Catalyst");
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${base} --from-end --verdict block --source openbox`));
    // On the toolbar at a glance: how many filters are on.
    const button = within(toolbar()).getByRole("button", { name: "Filters, 2 on" });
    expect(button.textContent).toBe("Filters2");
    fireEvent.click(within(drawer).getByRole("button", { name: "Clear" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${base} --from-end`));
    expect(within(toolbar()).getByRole("button", { name: "Filters" }).textContent).toBe("Filters");
    expect((within(drawer).getByRole("button", { name: "Clear" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(drawer).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull());
  });

  it("hides Filters on the raw trace and sends it none, keeping them for the conversation", async () => {
    const fresh = `timeline --session-ref ${SESSION_REF} --from-end`;
    const base = `timeline --session-ref ${SESSION_REF} --snapshot ${TIMELINE_SNAPSHOT}`;
    const golden = JSON.parse(readFileSync(join(__dirname, "../cli/__fixtures__/timeline__raw.json.golden"), "utf8"));
    const raw = { lines: [JSON.stringify({ ...golden, session_ref: SESSION_REF, snapshot: TIMELINE_SNAPSHOT })] };
    const cli = fakeCli({ [showKey]: detail(), [fresh]: timeline(), [`${base} --from-end --verdict block`]: timeline(), [`${base} --raw`]: raw });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} initialTab="timeline" onBack={() => {}} />, cli);
    await screen.findByRole("button", { name: /ls src/ });
    fireEvent.click(within(toolbar()).getByRole("button", { name: "Filters" }));
    const drawer = await screen.findByRole("dialog", { name: "Filters" });
    fireEvent.pointerDown(within(drawer).getByRole("combobox", { name: "Catalyst decision" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Blocked" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${base} --from-end --verdict block`));
    fireEvent.click(screen.getByRole("button", { name: "Technical log" }));
    await waitFor(() => expect(within(toolbar()).queryByRole("button", { name: /^Filters/ })).toBeNull());
    expect(screen.queryByRole("dialog", { name: "Filters" })).toBeNull();
    await waitFor(() => expect(cli.argsOf().some((args) => args.includes("--raw"))).toBe(true));
    expect(cli.argsOf().filter((args) => args.includes("--raw")).every((args) => !args.includes("--verdict"))).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Back to timeline" }));
    expect(await within(toolbar()).findByRole("button", { name: "Filters, 1 on" })).toBeTruthy();
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(`${base} --from-end --verdict block`));
  });

  it("opens on the tab the window asks for", async () => {
    const cli = fakeCli({ [showKey]: detail(), [`timeline --session-ref ${SESSION_REF} --from-end`]: timeline() });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} initialTab="timeline" onBack={() => {}} />, cli);
    expect(screen.getByRole("tab", { name: "Timeline" }).getAttribute("aria-selected")).toBe("true");
    expect(await screen.findByRole("button", { name: /ls src/ })).toBeTruthy();
  });

  it("pads Work Receipts once, like the other tabs", async () => {
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} initialTab="receipts" onBack={() => {}} />, fakeCli({ [showKey]: detail() }));
    const content = document.querySelector('[data-slot="window-content"]') as HTMLElement;
    await waitFor(() => expect(content.querySelectorAll('[data-slot="page"]')).toHaveLength(1));
    expect(content.querySelector('[data-slot="page"] [data-slot="page"]')).toBeNull();
  });

  it("opens Edit Goal, Add rule and Protect Files from the Session Actions menu, on the Goal & Rules tab", async () => {
    const protection = { schema_version: 1, revision: 1, presets: [] };
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />, fakeCli({ [showKey]: detail({ protection }), [`timeline --session-ref ${SESSION_REF} --from-end`]: timeline() }));
    await screen.findByRole("region", { name: "Goal" });
    fireEvent.click(screen.getByRole("tab", { name: "Timeline" }));
    sessionAction("Edit goal…");
    // The Modal hides the page behind it from assistive tech while it is open.
    expect(screen.getByRole("tab", { name: "Goal & rules", hidden: true }).getAttribute("aria-selected")).toBe("true");
    const edit = await screen.findByRole("dialog", { name: "Edit goal" });
    fireEvent.click(within(edit).getByRole("button", { name: "Cancel" }));
    sessionAction("Add rule…");
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Add rule for this chat" })).getByRole("button", { name: "Cancel" }));
    sessionAction("Protect files…");
    expect(await screen.findByRole("dialog", { name: "Protect files" })).toBeTruthy();
  });

  it("releases the session after a confirmation, then shows it as released", async () => {
    const onChange = vi.fn();
    const cli = fakeCli({ [showKey]: [detail(), detail({ goal: released })], "session goal release --session s1": changed });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} onChange={onChange} />, cli);
    await screen.findByRole("region", { name: "Goal" });
    sessionAction("Stop checking the goal…");
    const confirm = screen.getByRole("alertdialog", { name: "Stop checking this chat’s goal?" });
    expect(confirm.textContent).toContain("Catalyst stops checking its goal and rules until you give it a new task.");
    expect(cli.argsOf()).not.toContain("session goal release --session s1");
    fireEvent.click(within(confirm).getByRole("button", { name: "Stop checking" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session goal release --session s1"));
    expect(await within(toolbar()).findByText("Released")).toBeTruthy();
    expect(onChange).toHaveBeenCalled();
    expect((toolbar().querySelector('[data-slot="toolbar-subtitle"]') as HTMLElement).textContent).toMatch(/· Released /);
    fireEvent.pointerDown(within(toolbar()).getByRole("button", { name: "Chat actions" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(screen.getByRole("menuitem", { name: "Stop checking the goal…" }).getAttribute("aria-disabled")).toBe("true");
  });

  it("keeps the confirmation open with the error when releasing fails", async () => {
    const cli = fakeCli({ [showKey]: detail(), "session goal release --session s1": fail("no_goal", "there is no goal to release") });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />, cli);
    await screen.findByRole("region", { name: "Goal" });
    sessionAction("Stop checking the goal…");
    fireEvent.click(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Stop checking" }));
    expect((await within(screen.getByRole("alertdialog")).findByRole("alert")).textContent).toContain("there is no goal to release");
  });

  it("answers the Session menu and tells it the session is open and whether it is released", async () => {
    const { hub, published, ui } = withMenu(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />);
    renderWith(ui, fakeCli({ [showKey]: detail(), "session goal release --session s1": changed }));
    await screen.findByRole("region", { name: "Goal" });
    expect(published.at(-1)).toEqual({ sessionOpen: true, sessionReleased: false });
    act(() => hub.dispatch("session:add-rule"));
    expect(await screen.findByRole("dialog", { name: "Add rule for this chat" })).toBeTruthy();
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel" }));
    act(() => hub.dispatch("session:edit-goal"));
    expect(await screen.findByRole("dialog", { name: "Edit goal" })).toBeTruthy();
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel" }));
    act(() => hub.dispatch("session:release"));
    expect(screen.getByRole("alertdialog", { name: "Stop checking this chat’s goal?" })).toBeTruthy();
  });

  it("publishes a released session, and ignores Release from the menu then", async () => {
    const { hub, published, ui } = withMenu(<Session sessionRef={SESSION_REF} entry={{ ...entry, goal: released }} onBack={() => {}} />);
    renderWith(ui, fakeCli({ [showKey]: detail({ goal: released }) }));
    await screen.findByRole("region", { name: "Goal" });
    expect(published.at(-1)).toEqual({ sessionOpen: true, sessionReleased: true });
    act(() => hub.dispatch("session:release"));
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("lists the instruction files the session loaded at start under Technical details", async () => {
    const files = [{ path: "~/.claude/CLAUDE.md", memory_type: "User" }, { path: "~/Code/api/CLAUDE.md", memory_type: "Project" }];
    const cli = fakeCli({ [showKey]: detail(), [`timeline --session-ref ${SESSION_REF}`]: timeline(files) });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />, cli);
    await screen.findByRole("region", { name: "Goal" });
    expect(cli.argsOf()).not.toContain(`timeline --session-ref ${SESSION_REF}`);
    fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
    expect(await screen.findByText("Instruction files")).toBeTruthy();
    for (const { path } of files) expect(screen.getByText(path).className).toContain("font-mono");
  });

  it("leaves the instruction files row out when the session loaded none", async () => {
    const cli = fakeCli({ [showKey]: detail(), [`timeline --session-ref ${SESSION_REF}`]: timeline() });
    renderWith(<Session sessionRef={SESSION_REF} entry={entry} onBack={() => {}} />, cli);
    await screen.findByRole("region", { name: "Goal" });
    fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
    await waitFor(() => expect(cli.argsOf()).toContain(`timeline --session-ref ${SESSION_REF}`));
    expect(screen.queryByText("Instruction files")).toBeNull();
  });
});
