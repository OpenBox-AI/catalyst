// @vitest-environment jsdom
import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { timelineStatuses, type TimelineEntry, type TimelineListDoc, type TimelineStatus } from "../cli/timeline-types";
import type { TimelineFilters } from "../cli/types";
import { action, activityId, check, listDoc, markerGroup, markerItem, turn } from "../testing/timeline-documents";
import SessionActivityList, { countsOf, heldAction } from "./SessionActivityList";
import { agentOf, deciderOf, patchFiles, summarise as summariseActions, targetOf, toolLabel } from "./timeline-actions";

const summarise = (tools: string[]) => summariseActions(tools.map((tool) => ({ tool, execution: "succeeded" })));
const t = (minute: number) => `2026-11-18T16:${String(minute).padStart(2, "0")}:00Z`;
const message = (n: number, minute: number, text: string): TimelineEntry => ({ kind: "message", at: t(minute), activity_id: activityId(n), text });
const reply = (n: number, minute: number, text: string): TimelineEntry => ({ kind: "reply", at: t(minute), activity_id: activityId(n), text });
const stop = (n: number, minute: number, question?: string, reached = true): TimelineEntry => ({ kind: "stop", at: t(minute), activity_id: activityId(n), reached, ...(question ? { question } : {}) });
const review = (n: number, minute: number, flagged = 2, reason = "stop_hook_active"): TimelineEntry => ({ kind: "could_not_review", at: t(minute), activity_id: activityId(n), flagged, reason });

function show(doc: TimelineListDoc, options: { filter?: "attention" | "search" | "filtered" | "changes"; filters?: TimelineFilters; query?: string; provider?: string; empty?: string } = {}) {
  const onSelect = vi.fn();
  const view = render(<SessionActivityList document={doc} agent={agentOf(options.provider ?? "claude-code")} projectRoot="/repo" filter={options.filter ?? null} filters={options.filters} query={options.query} selected={null} onSelect={onSelect} empty={options.empty && <p>{options.empty}</p>} />);
  return { ...view, onSelect };
}
const oneTurn = (items: ReturnType<typeof action>[], fields: Parameters<typeof turn>[1] = {}) => listDoc([turn(items, fields)], items);
const log = () => document.querySelector<HTMLElement>('[data-slot="timeline-log"]')!;
const row = (name: RegExp) => screen.getByRole("button", { name });
/** The row for the action at `minute`, by its time. */
const rowAt = (minute: number) => [...document.querySelectorAll(`time[datetime="${t(minute)}"]`)].map((time) => time.closest("button")).find((b) => b && !b.closest('[data-slot="turn"]'))!;

describe("session log", () => {
  it("is a log, not a chat: no prose, no evidence jargon, no usage", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { entries: [message(10, 0, "Let me look"), reply(11, 2, "All done.")] }));
    expect(screen.queryByText("Let me look")).toBeNull();
    expect(screen.queryByText("All done.")).toBeNull();
    for (const text of ["Evidence", "evidence records", "Usage", "Recorded observation"]) expect(log().textContent).not.toContain(text);
  });

  it("tells the developer how to put a snapshotted call's files back", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"git checkout -- ."}', "snapshotted", { snapshot: { id: "3fa9c1d2b4e6", files: 3 } })]));
    expect(within(rowAt(1)).getByText("Allowed")).toBeTruthy();
    fireEvent.click(rowAt(1));
    const undo = document.querySelector<HTMLElement>('[data-slot="snapshot"]')!;
    expect(undo.textContent).toContain("3 files");
  });

  it("names every work tree a call saved, not only the first", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"git -C a reset --hard && git -C b reset --hard"}', "snapshotted",
      { snapshot: { id: "111111111111", files: 3 }, more_snapshots: [{ id: "222222222222", files: 5 }] })]));
    fireEvent.click(rowAt(1));
    const undo = document.querySelector<HTMLElement>('[data-slot="snapshot"]')!;
    expect(undo.textContent).not.toContain("openbox restore");
    expect(undo.textContent).toContain("Catalyst saved a copy of 8 files before this ran.");
  });

  it("offers a Restore Files button for every work tree a call saved, and one plain button for a call that saved one", () => {
    const { unmount } = show(oneTurn([action(1, t(1), "Bash", '{"command":"git -C a reset --hard && git -C b reset --hard"}', "snapshotted",
      { snapshot: { id: "111111111111", files: 3 }, more_snapshots: [{ id: "222222222222", files: 5 }] })]));
    fireEvent.click(rowAt(1));
    expect(screen.getByRole("button", { name: "Restore files… (1 of 2)" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restore files… (2 of 2)" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Restore files…" })).toBeNull();
    unmount();
    show(oneTurn([action(1, t(1), "Bash", '{"command":"git reset --hard"}', "snapshotted", { snapshot: { id: "111111111111", files: 3 } })]));
    fireEvent.click(rowAt(1));
    expect(screen.getByRole("button", { name: "Restore files…" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: /\d of \d/ })).toBeNull();
  });

  it("does not read a partly saved call as snapshotted: it says some of the call was not saved and still offers what was saved", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"git -C a reset --hard && git -C b reset --hard"}', "ok",
      { snapshot: { id: "111111111111", files: 3 }, snapshot_partial: true })]));
    const line = rowAt(1);
    expect(within(line).getByText("Partly saved")).toBeTruthy();
    expect(within(line).queryByText("Snapshot")).toBeNull();
    expect(within(line).queryByText("Allowed")).toBeNull();
    expect(line.closest('[data-slot="problem"]')).toBeTruthy();
    expect(line.textContent).toContain("Some of this call was not saved");
    fireEvent.click(line);
    const undo = document.querySelector<HTMLElement>('[data-slot="snapshot"]')!;
    expect(within(undo).getByText(/Some of this call was not saved/)).toBeTruthy();
    expect(within(undo).getByRole("button", { name: "Restore files…" })).toBeTruthy();
  });

  it("keeps a status that already needs a look on a partly saved call", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"git reset --hard"}', "warning", { snapshot: { id: "111111111111", files: 3 }, snapshot_partial: true })]));
    expect(within(rowAt(1)).getByText("Warned")).toBeTruthy();
    fireEvent.click(rowAt(1));
    expect(document.querySelector('[data-slot="snapshot-partial"]')).toBeTruthy();
  });

  it("says what each action did, on what, at what time", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls /repo/src"}', "blocked"), action(2, t(2), "Edit", '{"file_path":"/repo/a.ts"}', "failed"), action(3, t(3), "Read", '{"file_path":"/repo/b.ts"}', "warning")]));
    // A blocked action never ran: it reads as what the agent tried.
    expect(within(rowAt(1)).getByText("Tried to run")).toBeTruthy();
    expect(within(rowAt(2)).getByText("Called Edit")).toBeTruthy();
    expect(within(rowAt(3)).getByText("Called Read")).toBeTruthy();
    expect(within(rowAt(1)).getByText("ls src")).toBeTruthy();
  });

  it("shows a check that could not decide quietly: a gray inconclusive pill, an untinted row, folded with routine work, never Needs a Look", () => {
    const items = [
      action(1, t(1), "Read", '{"file_path":"/repo/a.ts"}', "ok"),
      action(2, t(2), "Bash", '{"command":"cp a $OUT"}', "not_checked"),
      action(3, t(3), "Read", '{"file_path":"/repo/b.ts"}', "ok"),
    ];
    const doc = oneTurn(items);
    show(doc);
    // One fold holds all three; it counts the note quietly and does not call the run Allowed.
    const fold = row(/3 other actions: reading and running commands/);
    expect(within(fold).getByText("1 with an inconclusive check")).toBeTruthy();
    expect(within(fold).queryByText("Allowed")).toBeNull();
    expect(document.querySelector('[data-slot="problem"]')).toBeNull();
    fireEvent.click(fold);
    const line = rowAt(2);
    expect(within(line).getByText("Unknown")).toBeTruthy();
    expect(line.className).not.toContain("border-l-3");
    expect(line.querySelector(".sr-only")?.textContent).toBe(", Check inconclusive");
    expect(countsOf(doc, agentOf("claude-code")).attention).toBe(0);
  });

  it.each(timelineStatuses.filter((s) => s !== "ok" && s !== "not_checked" && s !== "reminded" && s !== "allowed"))("gives the %s status a short pill, its full wording for VoiceOver, a tinted row, and never folds it", (status: TimelineStatus) => {
    const quiet = [action(1, t(1), "Read", '{"file_path":"/repo/a.ts"}', "ok"), action(2, t(2), "Read", '{"file_path":"/repo/b.ts"}', "ok")];
    const flagged = action(3, t(3), "Write", `{"file_path":"/repo/${status}.ts"}`, status);
    show(oneTurn([...quiet, flagged]));
    const line = row(new RegExp(`${status}\\.ts`));
    expect(line.closest('[data-slot="problem"]')!.className).toContain("border-l-3");
    expect(line.textContent).toMatch(status === "denied" ? /Denied by Claude Code/ : /\w/);
    expect(line.querySelector(".sr-only")?.textContent).toMatch(/^, /);
  });

  it("marks an allowed, succeeded action Allowed, and gives an unchecked action no pill", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok"), action(2, t(5), "Write", '{"file_path":"/repo/x.ts"}', "blocked"), action(3, t(9), "Bash", '{"command":"pwd"}')]));
    expect(within(rowAt(1)).getByText("Allowed")).toBeTruthy();
    expect(within(rowAt(9)).queryByText("Allowed")).toBeNull();
  });

  it("folds routine actions between those that need a look, opens a fold to its rows, and leaves a lone routine action as a row", () => {
    const items = [
      action(1, t(1), "Read", '{"file_path":"/repo/a.ts"}', "ok"), action(2, t(2), "Read", '{"file_path":"/repo/b.ts"}', "ok"), action(3, t(3), "Bash", '{"command":"ls"}', "ok"),
      action(4, t(4), "Write", '{"file_path":"/repo/x.ts"}', "blocked"),
      action(5, t(5), "Bash", '{"command":"pwd"}', "ok"),
    ];
    const { onSelect } = show(oneTurn(items));
    const fold = row(/3 other actions: reading and running commands/);
    // A mix of files and commands names no targets: a fragment of a command means nothing.
    expect(fold.querySelector('[data-slot="action-target"]')).toBeNull();
    expect([...document.querySelectorAll(`time[datetime="${t(2)}"]`)].some((time) => time.closest("button"))).toBe(false);
    fireEvent.click(fold);
    fireEvent.click(rowAt(2));
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: items[1]!.activity_id }), expect.anything());
    // The lone action after the block is a row of its own, not a fold of one.
    expect(within(rowAt(5)).getByText("Ran")).toBeTruthy();
  });

  it("explains a withheld command on routine and expanded rows without using the output as input", () => {
    const content_availability = { input: { state: "not_recorded", withheld_reason: "private_session" } } as const;
    show(oneTurn([action(1, t(1), "exec_command", "output only", "blocked", { content_availability }),
      action(2, t(2), "local_shell", "output only", "ok", { content_availability })]));
    const notice = "Catalyst didn’t save the command because this chat is private.";
    expect(rowAt(2).textContent).toContain(notice);
    fireEvent.click(rowAt(1));
    expect(document.querySelector('[data-slot="problem-story"]')?.textContent).toContain(notice);
    expect(screen.queryByText("output only")).toBeNull();
  });

  it("keeps adjacent calls separate when the blocked command was unavailable", () => {
    const blocked = action(1, t(1), "Bash", "No check denied the action.", "blocked", {
      content_availability: { reason: { state: "captured" }, input: { state: "not_recorded" } },
    });
    show(oneTurn([blocked, action(2, t(2), "Bash", '{"command":"git status"}', "ok")]));
    fireEvent.click(rowAt(1));
    const problem = document.querySelector('[data-slot="problem"]')!;
    expect(problem.textContent).not.toContain("git status");
    expect(problem.textContent).not.toContain("No check denied");
    expect(problem.querySelector('[data-slot="problem-story"]')?.textContent).toContain("The command wasn’t saved. This record doesn’t say why.");
    expect(problem.querySelector("pre")).toBeNull();
    expect(rowAt(2).textContent).toContain("git status");
  });

  it("names a completed allow separately from an inconclusive check and an unreported result", () => {
    const item = action(1, t(1), "Bash", '{"cmd":"pwd"}', "not_checked", {
      check_reason: "Security check could not decide", governance: [check("ALLOW", { applied: "", emitted: true, refused: false, write_state: "complete", bytes_expected: 114, bytes_written: 114 })], execution: "unreported",
    });
    show(oneTurn([item]));
    expect(rowAt(1).textContent).toContain("Allowed");
    expect(rowAt(1).textContent).toContain("Security check could not decide");
    expect(rowAt(1).textContent).toContain("Tried to run");
    expect(rowAt(1).textContent).not.toContain("Ran");
  });

  it("names an allow that sent the agent no text", () => {
    const item = action(1, t(1), "Bash", '{"cmd":"pwd"}', "not_checked", {
      check_reason: "Security check could not decide", governance: [check("ALLOW", { applied: "allow", emitted: false, refused: false, write_state: "empty" })], execution: "unreported",
    });
    show(oneTurn([item]));
    expect(rowAt(1).textContent).toContain("Allowed");
  });

  it.each([
    { applied: "deny", emitted: false, write_state: "empty" },
    { applied: "", emitted: false, refused: true, write_state: "empty" },
    { applied: "", write_state: "partial", bytes_expected: 114, bytes_written: 80 },
    { applied: "deny", write_state: "complete", bytes_expected: 114, bytes_written: 114 },
    { applied: "", write_state: "complete", bytes_expected: 114, bytes_written: 80 },
    { applied: "", emitted: false, write_state: "complete" },
    { applied: "", refused: true, write_state: "complete" },
  ])("keeps the received result independent from contradictory or incomplete allow evidence %j", (delivery) => {
    const item = action(1, t(1), "mcp__codex_app__update_running_summary", undefined, "not_checked", {
      check_reason: "Security check could not decide", governance: [check("ALLOW", delivery)],
      execution: "result_received",
    });
    show(oneTurn([item]));
    expect(rowAt(1).textContent).toContain("The tool returned a result.");
    expect(rowAt(1).textContent).not.toMatch(/Tried to use|Allowed by OpenBox|succeeded/);
  });

  it("keeps returned write and task calls neutral in the folded summary and opened rows", () => {
    const items = [
      action(1, t(1), "Write", '{"file_path":"a.md"}', undefined, { execution: "result_received" }),
      action(2, t(2), "mcp__ccd_turn__update_plan", undefined, undefined, { execution: "result_received" }),
    ];
    show(oneTurn(items));
    const fold = screen.getByRole("button", { name: /2 other actions: calling tools/ });
    expect(fold.textContent).not.toMatch(/edited|updated/i);
    fireEvent.click(fold);
    expect(screen.getAllByRole("button", { name: /Called Write/ }).length).toBeGreaterThan(0);
    expect(screen.getAllByRole("button", { name: /Called Task list/ }).length).toBeGreaterThan(0);
  });

  it("starts each turn at a divider with the prompt on one line and its counts, the whole prompt on hover", () => {
    const long = "Can you write the docs for Salesforce Agent Force please? And make sure it's also available on the home page of the docs.";
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { prompt: { state: "captured", text: `${long}\n`, activity_id: activityId(30) }, goal: "Tidy up", model: "claude-opus-5-5", summary: { actions: 3, blocked: 1 } }));
    const divider = document.querySelector('[data-slot="turn"]')!;
    expect(divider.querySelector('[data-slot="prompt"]')?.textContent).toBe(`You: ${long}`);
    expect(divider.querySelector('[data-slot="prompt"]')?.className).toContain("truncate");
    expect(divider.querySelector(`[title="${long}"]`)).toBeTruthy();
    // Counts only: the model and the goal are on the session's other tabs, not repeated every turn.
    expect(divider.textContent).toContain("3 actions · 1 blocked");
    expect(divider.textContent).not.toContain("claude-opus-5-5");
    expect(divider.textContent).not.toContain("Tidy up");
  });

  it("keeps a time on one line", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")]));
    for (const time of document.querySelectorAll("time")) expect(time.className).toContain("whitespace-nowrap");
  });

  it("sums up a long fold in a few words, names an MCP server as people know it, and names files only", () => {
    const tools = [...Array(4).fill("Bash"), ...Array(2).fill("Edit"), "mcp__claude_ai_Atlassian_Rovo__getJiraIssue", "mcp__claude_ai_Atlassian_Rovo__createJiraIssue", "ToolSearch"];
    expect(summarise(tools)).toBe("Ran 4 commands, edited 2 files and 3 more");
    expect(summarise(["mcp__claude_ai_Atlassian_Rovo__getJiraIssue", "mcp__claude_ai_Atlassian_Rovo__createJiraIssue"])).toBe("Used Atlassian Rovo 2 times");
    expect(toolLabel("mcp__claude_ai_Atlassian_Rovo__getJiraIssue")).toBe("Atlassian Rovo · getJiraIssue");
    const commands = [action(1, t(1), "Bash", '{"command":"grep -n \\"x\\" a/b.cls"}', "ok"), action(2, t(2), "Bash", '{"command":"sed -n 1,2p c/d.cls"}', "ok")];
    show(oneTurn(commands));
    const fold = screen.getAllByRole("button")[0]!;
    expect(fold.querySelector('[data-slot="action-target"]')).toBeNull();
  });

  it("shows Catalyst's question in two lines, the rest on hover", () => {
    const question = "Catalyst session goal (rev 2): write documentation and make it available from the docs home page. ".repeat(4).trim();
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { entries: [stop(20, 3, question)] }));
    const detail = screen.getByRole("note").querySelector(".line-clamp-2")!;
    expect(detail.getAttribute("title")).toContain(question);
  });

  it("shows the same moment once when it comes twice in a row", () => {
    const a = markerItem(40, t(9), { kind: "settings", file: "/Users/ash/.claude/skills/x/SKILL.md" });
    const b = markerItem(41, t(9), { kind: "settings", file: "/Users/ash/.claude/skills/x/SKILL.md" });
    const ls = action(1, t(1), "Bash", '{"command":"ls"}', "ok");
    show(listDoc([turn([ls]), markerGroup(a), markerGroup(b)], [ls, a, b]));
    expect(screen.getAllByRole("separator").filter((s) => s.textContent?.includes("SKILL.md"))).toHaveLength(1);
  });

  it("opens a cut prompt's own activity from Full Prompt, where it reads in full", () => {
    const { onSelect } = show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { prompt: { state: "captured", text: "Tidy the timeline", truncated: true, activity_id: activityId(30) } }));
    const full = screen.getByRole("button", { name: "Full prompt" });
    fireEvent.click(full);
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: activityId(30), label: "Your prompt" }), full);
  });

  it("shows a slash command with its arguments", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { prompt: { state: "captured", text: "/ak-plan the timeline", command: "ak-plan", args: '"the timeline"' } }));
    expect(document.querySelector('[data-slot="prompt"]')?.textContent).toBe("You: /ak-plan the timeline");
  });

  it.each([
    [{ state: "withheld" as const }, "Prompt not shown"],
    [{ state: "capture_disabled" as const }, "Prompt capture is off"],
    [{ state: "injected" as const }, "A background task continued the chat"],
    [{ state: "none" as const }, "Activity without a prompt"],
  ])("labels a turn without a shown prompt honestly (%o)", (prompt, label) => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { prompt }));
    expect(document.querySelector('[data-slot="prompt"]')?.textContent).toBe(label);
  });

  it("shows markup in a prompt or a target as text and never runs it", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"<img src=x onerror=alert(1)>"}', "ok")], { prompt: { state: "captured", text: "<script>alert(1)</script>" } }));
    expect(log().querySelector("script, img")).toBeNull();
    expect(log().textContent).toContain("<script>alert(1)</script>");
    expect(log().textContent).toContain("<img src=x onerror=alert(1)>");
  });

  it("puts Catalyst's stop in time order as a line that needs a look, with its question, and says when it did not reach the agent", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok"), action(2, t(5), "Bash", '{"command":"pwd"}', "ok")], { entries: [stop(20, 3, "the files it could not read", false)] }), { provider: "codex" });
    const note = screen.getByRole("note");
    expect(note.textContent).toContain("Catalyst stopped the turn");
    expect(note.textContent).toContain("It asked: “the files it could not read”");
    expect(note.textContent).toContain("Codex didn’t get the message.");
    expect(row(/ls/).compareDocumentPosition(note) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(note.compareDocumentPosition(row(/pwd/)) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("falls back to a plain sentence when the stop recorded no question", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { entries: [stop(20, 3)] }));
    expect(screen.getByRole("note").textContent).toContain("It asked Claude Code to explain its changes.");
  });

  it("opens a skipped review with what it knows", () => {
    const { onSelect } = show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")], { entries: [review(21, 3)] }));
    fireEvent.click(row(/couldn’t review 2 flagged changes/));
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ review: { flagged: 2, reason: "stop_hook_active" } }), expect.anything());
  });

  it.each<[TimelineFilters, boolean]>([
    [{ kind: "review" }, true], [{ verdict: "unknown" }, true], [{ source: "openbox" }, true], [{ kind: "review", verdict: "unknown", source: "openbox" }, true],
    [{ kind: "tool" }, false], [{ verdict: "block" }, false], [{ source: "hook" }, false], [{ result: "succeeded" }, false], [{ "evidence-state": "complete" }, false],
  ])("under filters %o, shows a stop and a skipped review only when they match Catalyst's review records (%s)", (filters, shown) => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "blocked")], { entries: [stop(20, 3), review(21, 4)] }), { filter: "filtered", filters });
    expect(screen.queryByText("Catalyst stopped the turn") !== null).toBe(shown);
    expect(screen.queryByText(/couldn’t review/) !== null).toBe(shown);
  });

  it("draws session moments as dividers, with a status badge only when they need attention", () => {
    const compact = markerItem(40, t(9), { kind: "compact", trigger: "auto" });
    const settings = { ...markerItem(41, t(10), { kind: "settings", file: ".claude/settings.json" }), status: "blocked" as const };
    show(listDoc([turn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")]), markerGroup(compact), markerGroup(settings)], [action(1, t(1), "Bash", '{"command":"ls"}', "ok"), compact, settings]));
    const [quiet, flagged] = screen.getAllByRole("separator");
    expect(quiet!.textContent).toContain("Earlier conversation summarized");
    expect(quiet!.textContent).not.toContain("Allowed");
    expect(flagged!.textContent).toContain("Catalyst stopped this");
  });

  it("filtered to what needs attention, keeps each turn's divider, its rows that need a look and its stops, and only markers that need attention", () => {
    const items = [action(1, t(1), "Bash", '{"command":"ls"}', "ok"), action(2, t(2), "Write", '{"file_path":"/repo/x.ts"}', "blocked")];
    const quietTurn = turn([action(3, t(20), "Bash", '{"command":"pwd"}', "ok")], { turn_id: "quiet", prompt: { state: "captured", text: "Nothing to see" } });
    const compact = markerItem(40, t(9), { kind: "compact", trigger: "auto" });
    show(listDoc([turn(items, { entries: [stop(20, 3)] }), markerGroup(compact), quietTurn], [...items, compact, action(3, t(20), "Bash", '{"command":"pwd"}', "ok")]), { filter: "attention" });
    expect(row(/x\.ts/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /ls/ })).toBeNull();
    expect(screen.getByText("Catalyst stopped the turn")).toBeTruthy();
    expect(screen.queryByText("Earlier conversation summarized")).toBeNull();
    expect(screen.queryByText(/Nothing to see/)).toBeNull();
  });

  it("shows every turn and marker a filtered read sent, unfolded, a turn with no row of its own included", () => {
    const items = [action(1, t(1), "Read", '{"file_path":"/repo/a.ts"}', "ok"), action(2, t(2), "Read", '{"file_path":"/repo/b.ts"}', "ok")];
    const prompted = turn([], { turn_id: "p", prompt: { state: "captured", text: "Plan the release" } });
    const compact = markerItem(40, t(9), { kind: "compact", trigger: "auto" });
    show(listDoc([turn(items), prompted, markerGroup(compact)], [...items, compact]), { filter: "filtered", filters: { kind: "tool" } });
    expect(row(/a\.ts/)).toBeTruthy();
    expect(row(/b\.ts/)).toBeTruthy();
    expect(screen.getByText(/Plan the release/)).toBeTruthy();
    expect(screen.getByText("Earlier conversation summarized")).toBeTruthy();
  });

  it("searched, shows a turn whose prompt or agent's words matched, and its matched rows", () => {
    const hit = turn([], { turn_id: "words", prompt: { state: "captured", text: "Something else" }, entries: [reply(20, 5, "The needle is here")] });
    const miss = turn([], { turn_id: "miss", prompt: { state: "captured", text: "Unrelated" } });
    const found = action(1, t(1), "Grep", '{"pattern":"needle"}', "ok");
    show(listDoc([turn([found], { turn_id: "rows" }), hit, miss], [found]), { filter: "search", query: "needle" });
    expect(row(/needle/)).toBeTruthy();
    expect(screen.getByText(/Something else/)).toBeTruthy();
    expect(screen.queryByText("The needle is here")).toBeNull();
    expect(screen.queryByText(/Unrelated/)).toBeNull();
  });

  it("Changed files shows only the files the agent changed", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok"), action(2, t(2), "Edit", '{"file_path":"/repo/a.ts"}', "ok"), action(3, t(3), "Write", '{"file_path":"/repo/b.ts"}', "blocked")], { entries: [stop(20, 4)] }), { filter: "changes" });
    expect(row(/a\.ts/)).toBeTruthy();
    expect(row(/b\.ts/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /ls/ })).toBeNull();
    expect(screen.queryByText("Catalyst stopped the turn")).toBeNull();
  });

  it("shows the empty state when nothing is left to show", () => {
    show(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok")]), { filter: "attention", empty: "Nothing needs a look." });
    expect(screen.getByText("Nothing needs a look.")).toBeTruthy();
    expect(document.querySelector('[data-slot="timeline-log"]')).toBeNull();
  });

  it("shows a turn whose start is still loading from its first loaded action, with no divider yet", () => {
    const items = [action(5, t(5), "Bash", '{"command":"pwd"}', "blocked")];
    show(listDoc([turn(items, { continued_before: true, entries: [stop(20, 2), stop(21, 6, "after")] })], items));
    expect(document.querySelector('[data-slot="turn"]')).toBeNull();
    // The stop before the first loaded action waits for its page; the one after shows.
    expect(screen.getAllByRole("note")).toHaveLength(1);
    expect(screen.getByRole("note").textContent).toContain("after");
  });

  it("names tools and targets the way a developer recognises them", () => {
    expect(toolLabel("mcp__Claude_Browser__resize_window")).toBe("Claude Browser · resize_window");
    expect(targetOf('{"file_path":"/repo/src/a.ts"}', "/repo")).toBe("src/a.ts");
    // A tool call with no file, command or URL reads as its plain values, not raw JSON.
    expect(targetOf('{"width":1440,"height":900}')).toBe("width 1440 · height 900");
    expect(targetOf('{"actions":[{"name":"computer"}]}')).toBe("");
    // Clipped JSON reads as its first readable value.
    expect(targetOf('{"items":[{"content":"Run watzup scanner","status":"in_p')).toBe("Run watzup scanner");
  });
});

describe("the log's helpers", () => {
  it("pins the newest action only when Catalyst held it for approval", () => {
    const agent = agentOf("claude-code");
    const held = action(2, t(5), "Bash", '{"command":"rm -r legacy"}', "held");
    expect(heldAction(oneTurn([action(1, t(1), "Bash", '{"command":"ls"}', "ok"), held]), agent, "/repo")?.id).toBe(held.activity_id);
    expect(heldAction(oneTurn([held, action(3, t(9), "Bash", '{"command":"ls"}', "ok")]), agent, "/repo")).toBeNull();
  });

  it("keeps a final workflow allowance out of Needs attention and the blocked count", () => {
    const allowed = action(1, t(1), "Read", '{"file_path":"/repo/a.ts"}', "allowed", {
      governance: [check("deny", { source: "catalyst" })], execution: "prevented",
      hold_outcome: { source: "catalyst", final_decision: "allow", retry_execution: "not_observed", decision: { actor: "coding_agent", outcome: "agent_proceed_once" } },
    });
    const doc = oneTurn([allowed]);
    expect(countsOf(doc, agentOf("codex"))).toMatchObject({ all: 1, attention: 0, blocked: 0 });
    show(doc, { filter: "attention" });
    expect(screen.queryByText("Retry allowed · Coding agent")).toBeNull();
  });

  it("counts actions, what needs a look, blocked, failed and the distinct files changed", () => {
    const items = [action(1, t(1), "Edit", '{"file_path":"/repo/a.ts"}', "ok"), action(2, t(2), "Edit", '{"file_path":"/repo/a.ts"}', "ok"), action(3, t(3), "Write", '{"file_path":"/repo/b.ts"}', "blocked"), action(4, t(4), "Bash", '{"command":"go test"}', "failed")];
    const counts = countsOf(oneTurn(items, { summary: { actions: 4, blocked: 1, failed: 1 }, entries: [stop(20, 5)] }), agentOf("claude-code"), "/repo");
    expect(counts).toEqual({ all: 4, attention: 3, blocked: 1, failed: 1, changes: 2 });
  });

  const patch = (files: string[]) => JSON.stringify({ command: ["*** Begin Patch", ...files.flatMap((file) => [`*** ${file}`, "@@", "-secretLine", "+newLine"]), "*** End Patch"].join("\n") });
  const changed = (items: ReturnType<typeof action>[], provider: string) => countsOf(oneTurn(items), agentOf(provider), "/repo").changes;

  it("counts and names every file a Codex patch changes", () => {
    const items = [
      action(1, t(1), "apply_patch", patch(["Add File: /repo/src/a.ts", "Update File: src/b.ts", "Delete File: src/c.ts"]), "ok"),
      action(2, t(2), "apply_patch", patch(["Update File: src/b.ts"]), "blocked"),
      action(3, t(3), "Bash", '{"command":"ls"}', "ok"),
    ];
    expect(changed(items, "codex")).toBe(3);
    show(oneTurn(items), { provider: "codex", filter: "changes" });
    expect(rowAt(1).textContent).toContain("Edited");
    expect(rowAt(1).textContent).toContain("src/a.ts and 2 more");
    expect(rowAt(2).textContent).toContain("src/b.ts");
    expect(rowAt(3)).toBeUndefined();
    expect(rowAt(1).textContent).not.toMatch(/Begin Patch|secretLine/);
  });

  it("names every file of a patch longer than its preview, from the list the CLI sends", () => {
    const long = patch(["Add File: src/a.ts", "Update File: src/b.ts"]).slice(0, 80);
    const cut = [action(1, t(1), "apply_patch", long, "ok", { preview_truncated: true, changed_files: ["src/a.ts", "/repo/src/b.ts", "src/c.ts"] })];
    expect(changed(cut, "codex")).toBe(3);
    const { unmount } = show(oneTurn(cut), { provider: "codex" });
    expect(rowAt(1).textContent).toContain("src/a.ts and 2 more");
    unmount();
    // An older CLI sends no list: say that it may not be all.
    show(oneTurn([action(1, t(1), "apply_patch", long, "ok", { preview_truncated: true })]), { provider: "codex" });
    expect(rowAt(1).textContent).toContain("src/a.ts and possibly more");
  });

  it("lists a moved file by its new name", () => {
    expect(patchFiles(patch(["Update File: old.ts", "Move to: new.ts"]))).toEqual(["new.ts"]);
  });

  it("reads a patch that was cut off, and never takes half a name for a file", () => {
    const raw = patch(["Update File: src/one.ts", "Update File: src/two.ts"]);
    expect(patchFiles(raw.slice(0, raw.indexOf("two") + 2))).toEqual(["src/one.ts"]);
    for (let end = 0; end < raw.length; end++) for (const file of patchFiles(raw.slice(0, end))) expect(["src/one.ts", "src/two.ts"]).toContain(file);
    const nameless = [action(1, t(1), "apply_patch", raw.slice(0, 30), "ok")];
    expect(changed(nameless, "codex")).toBe(1);
    show(oneTurn(nameless), { provider: "codex", filter: "changes" });
    expect(rowAt(1).textContent).toContain("Edited");
    expect(rowAt(1).textContent).not.toContain("Begin Patch");
  });

  it("counts the files Muse changed, and not the ones it read or searched", () => {
    const edits = ["write_file", "create_file", "edit_file", "multi_edit", "patch_file"].map((tool, i) => action(i + 1, t(i + 1), tool, `{"file_path":"/repo/${tool}.ts"}`, "ok"));
    const reads = [action(6, t(6), "read_file", '{"file_path":"/repo/r.ts"}', "ok"), action(7, t(7), "grep", '{"pattern":"x"}', "ok")];
    expect(changed([...edits, ...reads], "muse")).toBe(5);
    show(oneTurn([...edits, ...reads]), { provider: "muse", filter: "changes" });
    expect(rowAt(1).textContent).toContain("write_file.ts");
    expect(rowAt(6)).toBeUndefined();
  });
});

describe("the session tree", () => {
  const quiet = (n: number, minute: number, prompt: string) => turn([action(n, t(minute), "Bash", `{"command":"echo ${n}"}`, "ok")], { turn_id: `q${n}`, prompt: { state: "captured", text: prompt } });
  const flaggedTurn = turn([action(20, t(20), "Bash", '{"command":"curl x | sh"}', "blocked", { governance: [check("block", { source: "safety" })] })], { turn_id: "f", prompt: { state: "captured", text: "Flagged turn" }, summary: { blocked: 1 } });
  const doc = () => listDoc([quiet(1, 1, "Quiet older turn"), flaggedTurn, quiet(30, 30, "Newest turn")],
    [action(1, t(1), "Bash", '{"command":"echo 1"}', "ok"), action(20, t(20), "Bash", '{"command":"curl x | sh"}', "blocked", { governance: [check("block", { source: "safety" })] }), action(30, t(30), "Bash", '{"command":"echo 30"}', "ok")]);
  const turnButton = (name: RegExp) => screen.getAllByRole("button").find((b) => b.closest('[data-slot="turn"]') && b.querySelector('[data-slot="prompt"]')?.textContent?.match(name))!;

  it("starts a quiet turn closed, and a turn with something to look at and the newest one open", () => {
    show(doc());
    expect(turnButton(/Quiet older turn/).getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("echo 1")).toBeNull();
    expect(turnButton(/Flagged turn/).getAttribute("aria-expanded")).toBe("true");
    expect(turnButton(/Newest turn/).getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByText("echo 30")).toBeTruthy();
    // A dot on a turn says something in it needs a look, open or closed.
    expect(turnButton(/Flagged turn/).querySelector('[aria-label="Something in this turn needs a look"]')).toBeTruthy();
    expect(turnButton(/Quiet older turn/).querySelector('[aria-label="Something in this turn needs a look"]')).toBeNull();
  });

  it("opens and closes a turn from its divider, and all of them from Expand All and Collapse All", () => {
    show(doc());
    fireEvent.click(turnButton(/Quiet older turn/));
    expect(screen.getByText("echo 1")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    for (const name of [/Quiet older turn/, /Flagged turn/, /Newest turn/]) expect(turnButton(name).getAttribute("aria-expanded")).toBe("false");
    fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
    for (const name of [/Quiet older turn/, /Flagged turn/, /Newest turn/]) expect(turnButton(name).getAttribute("aria-expanded")).toBe("true");
  });

  it("shows every turn open in a narrowed view", () => {
    show(doc(), { filter: "filtered", filters: { kind: "tool" } });
    expect(turnButton(/Quiet older turn/).getAttribute("aria-expanded")).toBe("true");
  });

  it("names who can decide in a legend, only for those in this log", () => {
    show(doc());
    const legend = document.querySelector('[data-slot="timeline-legend"]')!;
    expect(legend.textContent).toContain("Who decided:");
    expect(legend.textContent).toContain("Catalyst safety check");
    expect(legend.textContent).not.toContain("Your organization’s rules");
  });
});

describe("a row that needs a look", () => {
  const agent = agentOf("claude-code");
  it.each([
    ["safety", "blocked", "S", "Safety check"],
    ["local_constraints", "warning", "R", "This chat’s rules and goal"],
    ["per_call", "warning", "R", "This chat’s rules and goal"],
    ["evaluate", "blocked", "O", "Your organization’s rules"],
    ["session-halt", "halted", "O", "Your organization’s rules"],
    ["approval:undecided", "held", "P", "Approval"],
  ] as const)("says a %s decision came from %s", (source, status, mark, who) => {
    const item = action(1, t(1), "Bash", '{"command":"ls"}', status, { governance: [check(status === "warning" ? "warn" : "block", { source })] });
    expect(deciderOf(item, agent)).toMatchObject({ mark, who });
  });

  it("says the agent refused on its own, and that a failed command was not Catalyst", () => {
    expect(deciderOf(action(1, t(1), "Bash", '{"command":"ls"}', "denied"), agent)).toMatchObject({ mark: "A", who: "Claude Code itself" });
    expect(deciderOf(action(2, t(2), "Bash", '{"command":"ls"}', "failed"), agent)).toMatchObject({ mark: "C", who: "The command failed" });
  });

  const warned = () => action(1, t(1), "Bash", '{"command":"cd a; grep b c"}', "warning", { governance: [check("warn", { source: "safety" })] });
  function showProblem(reasons?: Map<string, unknown>, more: { onOpenSafety?: () => void; onOpenGoal?: () => void; onReasonWanted?: (id: string) => void } = {}) {
    const onSelect = vi.fn();
    render(<SessionActivityList document={oneTurn([warned(), action(2, t(2), "Bash", '{"command":"sed -n 1,2p c"}', "ok")])} agent={agent} projectRoot="/repo" filter={null} selected={null} onSelect={onSelect}
      reasons={reasons as never} {...more} />);
    return { onSelect, problem: document.querySelector<HTMLElement>('[data-slot="problem"]')!, row: within(document.querySelector<HTMLElement>('[data-slot="problem"]')!).getAllByRole("button")[0]! };
  }

  it("reads what happened, who decided and why on one line, then what it tried", () => {
    const { problem } = showProblem(new Map([[activityId(1), { reason: "Several commands chained in one call" }]]));
    expect(problem.querySelector('[data-slot="decider"]')?.textContent).toBe("SSafety check");
    expect(problem.querySelector('[data-slot="why"]')?.textContent).toBe("Several commands chained in one call");
    expect(problem.textContent).toContain("cd a; grep b c");
    expect(problem.textContent).not.toContain("sed -n 1,2p c");
  });

  it("says no more than its pill and who decided until its reason is read", () => {
    const { problem } = showProblem();
    expect(problem.querySelector('[data-slot="why"]')?.textContent).toBe("");
  });

  it("displays recorded Codex command lines as shell text", () => {
    const command = "pwd\nls -1";
    const { row, problem } = showProblem(new Map([[activityId(1), { input: JSON.stringify({ cmd: command, workdir: "/repo/linked", timeout_ms: 200 }) }]]));
    fireEvent.click(row);
    expect(problem.querySelector("pre")?.textContent).toBe(command);
    expect(problem.textContent).toContain('"/repo/linked"');
    expect(problem.textContent).toContain('"timeout_ms": 200');
  });

  it("lays out a JSON input when opened", () => {
    const { row, problem } = showProblem(new Map([[activityId(1), { input: '{"file_path":"/repo/a.ts","content":"x"}' }]]));
    fireEvent.click(row);
    expect(problem.querySelector("pre")?.textContent).toBe('{\n  "file_path": "/repo/a.ts",\n  "content": "x"\n}');
  });

  it("opens in place to the whole story, asks for its reason, and offers where to change what decided it and the full detail", () => {
    const onOpenSafety = vi.fn(), onReasonWanted = vi.fn();
    const { row, problem, onSelect } = showProblem(undefined, { onOpenSafety, onReasonWanted });
    fireEvent.click(row);
    expect(onReasonWanted).toHaveBeenCalledWith(activityId(1));
    const story = problem.querySelector<HTMLElement>('[data-slot="problem-story"]')!;
    expect(story.textContent).toContain("Catalyst's built-in safety checks.");
    expect(story.textContent).toContain("No reason was recorded for this one.");
    expect(story.textContent).toContain("cd a; grep b c");
    fireEvent.click(within(story).getByRole("button", { name: "Change safety checks" }));
    expect(onOpenSafety).toHaveBeenCalled();
    fireEvent.click(within(story).getByRole("button", { name: "Open full detail" }));
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ id: activityId(1) }), row);
  });

  it("shows the full input it read, and that it is still reading", () => {
    const { row, problem } = showProblem(new Map([[activityId(1), "loading"]]));
    fireEvent.click(row);
    expect(problem.textContent).toContain("Reading…");
  });
});

describe("a Catalyst warning", () => {
  const agent = agentOf("codex");
  // Catalyst records allow for an action it let go on with a rule's warning; the CLI marks the
  // action warned and names each rule that warned in its findings.
  const warnedByRule = () => action(1, t(1), "Bash", '{"command":"git commit -m wip"}', "warning", {
    governance: [check("allow", { source: "safety" }), check("allow", { source: "catalyst" })],
    findings: [{ category: "rule", rule_id: "plan" }, { category: "constraint", rule_id: "C-2" }],
  });

  it("is a warning from the workflow rules that names each rule, not a pass", () => {
    expect(deciderOf(warnedByRule(), agent)).toMatchObject({ mark: "R", who: "Your rules and goal", change: "goal" });
    render(<SessionActivityList document={oneTurn([warnedByRule()])} agent={agent} projectRoot="/repo" filter={null} selected={null} onSelect={vi.fn()} />);
    const problem = document.querySelector<HTMLElement>('[data-slot="problem"]')!;
    expect(problem).toBeTruthy();
    expect(problem.querySelector('[data-slot="decider"]')?.textContent).toBe("RYour rules and goal");
    expect(problem.querySelector('[data-slot="why"]')?.textContent).toBe("Rule · plan, Session rule · C-2");
  });

  it("is still a safety warning when an ATR rule warned", () => {
    const item = { ...warnedByRule(), findings: [{ category: "security" as const, rule_id: "ATR-2026-00042" }] };
    expect(deciderOf(item, agent)).toMatchObject({ mark: "S", who: "Safety check" });
  });

  it("is a pass when Catalyst warned about nothing", () => {
    const item = action(1, t(1), "Bash", '{"command":"ls"}', "ok", { governance: [check("allow", { source: "catalyst" })] });
    render(<SessionActivityList document={oneTurn([item])} agent={agent} projectRoot="/repo" filter={null} selected={null} onSelect={vi.fn()} />);
    expect(document.querySelector('[data-slot="problem"]')).toBeNull();
  });
});
