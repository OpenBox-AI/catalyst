// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import type { TimelineActivityDoc, TimelineItem } from "../cli/timeline-types";
import { doc as cliDoc, fakeCli, renderWith } from "../testing/harness";
import { action, activityDoc, captured, check, TIMELINE_REF, TIMELINE_SNAPSHOT } from "../testing/timeline-documents";
import SessionActivityDetail from "./SessionActivityDetail";
import type { TimelineSelection } from "./SessionActivityList";
import { agentOf, statusOf, toolLabel } from "./timeline-actions";

const AT = "2026-11-18T16:16:00Z";
const CLAUDE = agentOf("claude-code");
const keyOf = (id: string) => `timeline --session-ref ${TIMELINE_REF} --snapshot ${TIMELINE_SNAPSHOT} --activity-id ${id}`;
const reply = (doc: unknown) => ({ lines: [JSON.stringify(doc)] });
const EVIDENCE_LIST = "evidence list";
const EVIDENCE_PRESERVE = "evidence preserve";
/** The timeline reads alone, apart from the storage read the Keep this evidence section makes once. */
const timelineReads = (cli: ReturnType<typeof fakeCli>) => cli.argsOf().filter((args) => args.startsWith("timeline "));
const selectionOf = (item: TimelineItem): TimelineSelection => ({ id: item.activity_id, label: toolLabel(item.tool ?? item.title), at: AT, status: statusOf(item.status, CLAUDE) });

/** The session's saved-evidence storage, which the Keep this evidence section reads before it offers a save. */
const STORAGE = { [EVIDENCE_LIST]: { lines: [cliDoc({ mode: "list", session_ref: TIMELINE_REF, budget_bytes: 1073741824, used_bytes: 1048576, items: [], unavailable: [] })] } };
function open(doc: TimelineActivityDoc, options: { selection?: TimelineSelection; onClose?: () => void; onOpenGoal?: () => void; routes?: Parameters<typeof fakeCli>[0] } = {}) {
  const cli = fakeCli({ [keyOf(doc.activity.activity_id)]: reply(doc), ...STORAGE, ...options.routes });
  const onClose = options.onClose ?? vi.fn();
  const view = renderWith(<SessionActivityDetail sessionRef={TIMELINE_REF} snapshot={TIMELINE_SNAPSHOT} selection={options.selection ?? selectionOf(doc.activity)} agent={CLAUDE} onClose={onClose} onRefresh={() => {}} onOpenGoal={options.onOpenGoal} />, cli);
  return { ...view, cli, onClose };
}
const ABSENT = ["Not recorded", "Result unavailable", "No result recorded", "The provider did not report", "was not recorded", "could not be read", "Delivery", "Model and timing", "Usage", "Evidence", "Inspect", "Source record", "Reply emitted", "No decision was recorded", "No content fields"];
function expectNothingAbsent() {
  const dialog = screen.getByRole("dialog");
  for (const text of ABSENT) expect(dialog.textContent, text).not.toContain(text);
}

describe("activity detail", () => {
  it("retains the shell command and the other captured arguments in full detail", async () => {
    const input = JSON.stringify({ cmd: "pwd\nls", workdir: "/repo/linked", sandbox: { enabled: true } });
    const item = action(82, AT, "exec_command", input, "ok");
    open(activityDoc(item, { input: captured(input) }));
    const heading = await screen.findByRole("heading", { name: "Input" });
    const section = heading.closest("section")!;
    expect(section.querySelector("pre")?.textContent).toBe("pwd\nls");
    expect(section.textContent).toContain('"/repo/linked"');
    expect(section.textContent).toContain('"enabled": true');
  });

  it("opens as a modal titled by the action, with its time, its check mark and what was captured", async () => {
    const item = action(1, AT, "Bash", '{"command":"ls"}', "ok");
    const { cli } = open(activityDoc(item, { input: captured('{"command":"ls"}'), output: captured("README.md") }));
    const dialog = screen.getByRole("dialog", { name: "Bash" });
    expect(dialog.getAttribute("data-slot")).toBe("dialog-content");
    expect(dialog.className).toEqual(expect.stringContaining("sm:max-w-160"));
    expect(dialog.className).toContain("max-h-11/12");
    expect(within(dialog).getByTitle("Allowed by Catalyst and succeeded")).toBeTruthy();
    expect(within(dialog).getByText("Allowed and succeeded")).toBeTruthy();
    await within(dialog).findByRole("heading", { name: "Input and output" });
    expect(within(dialog).getByRole("heading", { name: "Input" })).toBeTruthy();
    expect(within(dialog).getByRole("heading", { name: "Output" })).toBeTruthy();
    expect(within(dialog).getByText("README.md")).toBeTruthy();
    expect(within(dialog).getByText("Allowed by your rules.")).toBeTruthy();
    expect(within(dialog).queryByRole("button", { name: "Open Goal & rules" })).toBeNull();
    expectNothingAbsent();
    // Only reads: the activity, then the storage Keep this evidence reports. Nothing is saved unasked.
    await within(dialog).findByText(/Kept until you delete it/);
    expect(cli.argsOf()).toEqual([keyOf(item.activity_id), EVIDENCE_LIST]);
  });

  it("gives the reason Catalyst recorded for a block, a halt, a hold and a warning", async () => {
    const cases = [
      ["blocked", check("block", { source: "local_constraints" }), "Blocked by this chat’s rules. Claude Code got the message, so this didn’t run."],
      ["halted", check("halt"), "Stopped by your rules. Claude Code got the message, so this didn’t run."],
      ["held", check("require_approval"), "Held for your approval by your rules."],
      ["warning", check("warn", { source: "local_constraints" }), "Warning from this chat’s rules."],
    ] as const;
    for (const [status, governance, sentence] of cases) {
      const item = action(30, AT, "Write", '{"file_path":"src/billing.ts"}', status, { governance: [governance], execution: status === "blocked" || status === "halted" ? "prevented" : "succeeded" });
      const view = open(activityDoc(item, { reason: captured("  The edit touches billing/, which your rules protect.\n") }));
      expect(await screen.findByText(sentence)).toBeTruthy();
      const why = screen.getByText(/^Reason:/);
      expect(why.textContent, status).toBe("Reason: The edit touches billing/, which your rules protect.");
      // The reason sits under the check sentence, inside OpenBox checks.
      expect(why.closest("section")?.querySelector("h4")?.textContent).toBe("Catalyst checks");
      expect(why.previousElementSibling?.textContent).toBe(sentence);
      expectNothingAbsent();
      view.unmount();
    }
  });

  it("shows no reason line, and no absence label, when a block's reason was not captured", async () => {
    const item = action(31, AT, "Write", '{"file_path":"x.ts"}', "blocked");
    for (const reason of [undefined, { state: "capture_disabled" as const }, { state: "not_recorded" as const }, { state: "provider_unreported" as const }, captured("  ")]) {
      const view = open(activityDoc(item, reason ? { reason } : {}));
      expect(await screen.findByText("Blocked by your rules. Claude Code got the message, so this didn’t run.")).toBeTruthy();
      expect(screen.queryByText(/Reason/)).toBeNull();
      expectNothingAbsent();
      view.unmount();
    }
    // An allowed action never explains itself, even with a stray captured reason.
    const allowed = action(32, AT, "Bash", "ls", "ok");
    open(activityDoc(allowed, { reason: captured("matched no rule") }));
    expect(await screen.findByText("Allowed by your rules.")).toBeTruthy();
    expect(screen.queryByText(/Reason/)).toBeNull();
  });

  it("keeps this evidence from the detail, saving the selected activity when asked", async () => {
    const item = action(33, AT, "Write", '{"file_path":"x.ts"}', "blocked");
    const bundle = { schema_version: 1, id: `ar1_${"a".repeat(64)}_${"b".repeat(48)}`, session_ref: TIMELINE_REF, source_kind: "activity", source_id: item.activity_id, saved_at: AT, completeness: "complete", missing_parts: [], data: {} };
    const { cli } = open(activityDoc(item, { input: captured('{"file_path":"x.ts"}') }), { routes: { [EVIDENCE_PRESERVE]: { lines: [cliDoc({ mode: "preserve", session_ref: TIMELINE_REF, bundle })] } } });
    const dialog = screen.getByRole("dialog");
    const keep = await within(dialog).findByRole("region", { name: "Save a copy" });
    expect(within(keep).getByRole("heading", { name: "Save a copy" })).toBeTruthy();
    // It is the last section, ruled off from the one above it.
    expect(keep.parentElement?.className).toContain("border-t");
    expect(keep.parentElement?.nextElementSibling).toBeNull();
    const button = within(keep).getByRole("button", { name: "Save copy" });
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    expect(cli.argsOf()).not.toContain(EVIDENCE_PRESERVE);
    fireEvent.click(button);
    expect((await within(keep).findByRole("status")).textContent).toBe("Saved locally. Find it in Settings › Privacy.");
    const call = cli.calls.find((c) => c.args.join(" ") === EVIDENCE_PRESERVE);
    expect(JSON.parse(call?.stdin ?? "{}")).toEqual({ session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT, activity_id: item.activity_id });
  });

  it("explains a block that reached the agent and one that did not", async () => {
    const reached = action(2, AT, "Write", '{"file_path":"x.ts"}', "blocked");
    const view = open(activityDoc(reached));
    expect(await screen.findByText("Blocked by your rules. Claude Code got the message, so this didn’t run.")).toBeTruthy();
    expect(within(screen.getByRole("dialog")).getByText("Catalyst stopped this")).toBeTruthy();
    expectNothingAbsent();
    view.unmount();
    const torn = action(3, AT, "Write", '{"file_path":"x.ts"}', "block_not_applied", { execution: "succeeded", governance: [check("block", { source: "safety", write_state: "partial" })] });
    open(activityDoc(torn));
    expect(await screen.findByText("A Catalyst safety check blocked this, but we can’t confirm Claude Code stopped. Check the result below.")).toBeTruthy();
    expect(within(screen.getByRole("dialog")).getByText("Block didn’t take effect")).toBeTruthy();
    expect(screen.queryByTitle("Allowed by Catalyst and succeeded")).toBeNull();
  });

  it("never says a block reached the agent unless it landed, agreeing with the list's Block not applied", async () => {
    // Emitted and refused, but with no completed write: the list reads "Block not applied", so must the detail.
    const unwritten = action(20, AT, "Write", '{"file_path":"x.ts"}', "block_not_applied", { execution: "succeeded", governance: [check("block", { write_state: undefined })] });
    const view = open(activityDoc(unwritten));
    expect(await screen.findByText("Your rules blocked this, but we can’t confirm Claude Code stopped. Check the result below.")).toBeTruthy();
    expect(screen.queryByText(/got the message/)).toBeNull();
    view.unmount();
    // Even a check that looks landed cannot contradict the CLI's own status.
    const contradicted = action(21, AT, "Write", '{"file_path":"x.ts"}', "block_not_applied", { execution: "succeeded", governance: [check("block")] });
    const second = open(activityDoc(contradicted));
    expect(await screen.findByText("Your rules blocked this, but we can’t confirm Claude Code stopped. Check the result below.")).toBeTruthy();
    second.unmount();
    // An execution claim alone cannot attribute the refusal to this check.
    const prevented = action(22, AT, "Write", '{"file_path":"x.ts"}', "blocked", { execution: "prevented", governance: [check("block", { emitted: false, write_state: undefined })] });
    open(activityDoc(prevented));
    expect(await screen.findByText("Your rules blocked this, but we can’t confirm Claude Code stopped. Check the result below.")).toBeTruthy();
  });

  it("shows the recorded rule and timing of a finding in tool output without promising success", async () => {
    const item = action(45, AT, "Bash", "printf example", "warning", {
      execution: "result_received", governance: [],
      findings: [{ category: "security", rule_id: "secret-in-source", tool_output: true }],
    });
    open(activityDoc(item));
    expect(await screen.findByText("Catalyst found this in the tool output, after the tool returned.")).toBeTruthy();
    expect(screen.getByText(/Safety check · secret-in-source/)).toBeTruthy();
    expect(screen.queryByText(/succeeded|Catalyst stopped this/)).toBeNull();
  });

  it("explains a skipped review even when no reason was recorded", async () => {
    const review = action(23, AT, "review", undefined, undefined, { kind: "review", tool: undefined, title: "Catalyst review" });
    open(activityDoc(review), { selection: { id: review.activity_id, label: "OpenBox could not review 1 flagged change", at: AT, status: null, review: { flagged: 1 } } });
    expect(await screen.findByText("OpenBox could not review 1 flagged change.")).toBeTruthy();
  });

  it("states each distinct check once, in plain words", async () => {
    const item = action(4, AT, "Bash", '{"command":"rm"}', "warning", { governance: [check("warn", { source: "local_constraints" }), check("notify", { source: "local_constraints" }), check("require_approval"), check("allow"), check("SOMETHING_NEW")] });
    const onOpenGoal = vi.fn();
    open(activityDoc(item), { onOpenGoal });
    expect(await screen.findByText("Warning from this chat’s rules.")).toBeTruthy();
    expect(screen.getAllByText("Warning from this chat’s rules.")).toHaveLength(1);
    expect(screen.getByText("Held for your approval by your rules.")).toBeTruthy();
    expect(screen.getByText("Allowed by your rules.")).toBeTruthy();
    expect(screen.getByText("Catalyst made a decision this version of the app can’t show. Update Catalyst to see it.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Open Goal & rules" }));
    expect(onOpenGoal).toHaveBeenCalledTimes(1);
  });

  it("shows a failed action's badge and no check mark", async () => {
    const item = action(5, AT, "Bash", '{"command":"false"}', "failed");
    open(activityDoc(item, { input: captured('{"command":"false"}') }));
    await screen.findByRole("heading", { name: "Input and output" });
    expect(within(screen.getByRole("dialog")).getByText("Failed")).toBeTruthy();
    expect(screen.queryByText("Allowed and succeeded")).toBeNull();
    expectNothingAbsent();
  });

  it("says when the agent refused an action on its own, with its reason only when captured", async () => {
    const denied = action(6, AT, "Bash", '{"command":"git push"}', "denied", { governance: [] });
    const view = open(activityDoc(denied, { reason: captured("Not allowed in plan mode.") }));
    expect(await screen.findByText("Catalyst did not decide this one: Claude Code refused it itself. Reason: Not allowed in plan mode.")).toBeTruthy();
    expect(within(screen.getByRole("dialog")).getByText("Denied by Claude Code")).toBeTruthy();
    expectNothingAbsent();
    view.unmount();
    open(activityDoc(denied, { reason: { state: "capture_disabled" } }));
    expect(await screen.findByText("Catalyst did not decide this one: Claude Code refused it itself.")).toBeTruthy();
  });

  it("explains why OpenBox could not review flagged changes", async () => {
    const review = action(7, AT, "review", undefined, undefined, { kind: "review", tool: undefined, title: "Catalyst review" });
    open(activityDoc(review), { selection: { id: review.activity_id, label: "Catalyst could not review 2 flagged changes", at: AT, status: null, review: { flagged: 2, reason: "stop_hook_active" } } });
    expect(screen.getByRole("dialog", { name: "Catalyst could not review 2 flagged changes" })).toBeTruthy();
    expect(await screen.findByText("Catalyst could not review 2 flagged changes because Claude Code was already finishing after an earlier stop.")).toBeTruthy();
  });

  it.each([
    [{ state: "not_recorded", withheld_reason: "safety_check_incomplete" }, "Catalyst withheld the command because the safety check didn’t finish."],
    [{ state: "not_recorded", withheld_reason: "private_session" }, "Catalyst didn’t save the command because this chat is private."],
    [{ state: "not_recorded", withheld_reason: "private_response" }, "Catalyst withheld the command because it contained a private review response."],
    [{ state: "not_recorded", withheld_reason: "redaction_failed" }, "Catalyst didn’t save the command because it couldn’t safely hide the private information in it."],
    [{ state: "not_recorded", withheld_reason: "command_unavailable" }, "Catalyst couldn’t find the command in what the agent sent."],
    [{ state: "not_recorded" }, "The command wasn’t saved. This record doesn’t say why."],
    [{ state: "provider_unreported" }, "No command was saved with this event."],
    [{ state: "unreadable" }, "Catalyst couldn’t read the saved command."],
  ] as const)("explains missing shell input alongside captured output for %o", async (input, notice) => {
    const item = action(8, AT, "Bash", "output only", "ok", { content_availability: { input } });
    open(activityDoc(item, { input, output: captured("output only") }));
    const heading = await screen.findByRole("heading", { name: "Input" });
    expect(heading.closest("section")!.textContent).toContain(notice);
    expect(screen.getByText("output only")).toBeTruthy();
  });

  it("distinguishes disabled capture from a historical record without a reason", async () => {
    const item = action(8, AT, "Bash", undefined, "ok");
    const view = open(activityDoc(item, { input: { state: "capture_disabled" }, output: { state: "provider_unreported" }, prompt: { state: "unreadable" }, statement: { state: "not_recorded" } }));
    expect(await screen.findByText("Command capture was off.")).toBeTruthy();
    expectNothingAbsent();
    view.unmount();
    open(activityDoc(item, { output: { state: "provider_unreported" } }));
    await screen.findByText("Allowed by your rules.");
    expect(screen.getByText("The command wasn’t saved. This record doesn’t say why.")).toBeTruthy();
  });

  it("renders hostile captured text without markup", async () => {
    const item = action(9, AT, "Bash", "x", "ok");
    open(activityDoc(item, { output: captured('<img src=x onerror="alert(1)"><script>alert(2)</script>') }));
    expect(await screen.findByText('<img src=x onerror="alert(1)"><script>alert(2)</script>')).toBeTruthy();
    expect(document.querySelector("img")).toBeNull();
    expect(document.querySelector("script")).toBeNull();
  });

  it("loads exact snapshot identity and explicitly expands bounded content", async () => {
    const item = action(10, AT, "Bash", "x", "ok");
    const doc = activityDoc(item, { input: { ...captured("short"), truncated: false } }, { representation_truncated: { input: true } });
    const key = keyOf(item.activity_id);
    const { cli } = open(doc, { routes: { [`${key} --bodies`]: reply(activityDoc(item, { input: captured("short and then the rest") })) } });
    expect(await screen.findByText(/Preview shortened/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Load full content" }));
    expect(await screen.findByText("short and then the rest")).toBeTruthy();
    expect(timelineReads(cli)).toEqual([key, `${key} --bodies`]);
    // Loading full content keeps the Keep this evidence section as it was: storage is read once.
    expect(cli.argsOf().filter((args) => args === EVIDENCE_LIST)).toHaveLength(1);
  });

  it("shows a message the conversation cut, and its full stored text after Load Full Content", async () => {
    const item = action(15, AT, "message", undefined, undefined, { kind: "observation", tool: undefined, title: "Message" });
    const key = keyOf(item.activity_id);
    const head = "Looking at the projection first. ".repeat(250);
    const full = `${head}The last sentence of the message.`;
    const { cli } = open(activityDoc(item, { message: captured(head) }, { representation_truncated: { message: true } }), {
      selection: { id: item.activity_id, label: "Message from Claude", at: AT, status: null },
      routes: { [`${key} --bodies`]: reply(activityDoc(item, { message: captured(full) })) },
    });
    const dialog = screen.getByRole("dialog", { name: "Message from Claude" });
    const heading = await within(dialog).findByRole("heading", { name: "Message" });
    expect(heading.tagName).toBe("H4");
    const section = heading.closest("section")!;
    expect(section.className).toContain("border-t");
    expect(section.querySelector('[data-slot="captured-content"]')?.textContent).toBe(head);
    expect(within(section).getByText(/Preview shortened/)).toBeTruthy();
    // A message is not an input or an output, and its section does not name itself twice.
    expect(within(dialog).queryByRole("heading", { name: "Input and output" })).toBeNull();
    expect(within(dialog).getAllByRole("heading", { name: "Message" })).toHaveLength(1);
    fireEvent.click(within(section).getByRole("button", { name: "Load full content" }));
    await waitFor(() => expect(within(dialog).getByRole("heading", { name: "Message" }).closest("section")!.querySelector('[data-slot="captured-content"]')?.textContent).toBe(full));
    expect(within(dialog).queryByText(/Preview shortened/)).toBeNull();
    expect(within(dialog).queryByRole("button", { name: "Load full content" })).toBeNull();
    expect(timelineReads(cli)).toEqual([key, `${key} --bodies`]);
    // Keep this evidence stays the last section.
    expect(within(dialog).getByRole("region", { name: "Save a copy" }).parentElement?.nextElementSibling).toBeNull();
  });

  it("says capture was off for a message, and keeps one Load Full Content beside input and output", async () => {
    const quiet = action(16, AT, "message", undefined, undefined, { kind: "observation", tool: undefined, title: "Message" });
    const view = open(activityDoc(quiet, { message: { state: "capture_disabled" } }), { selection: { id: quiet.activity_id, label: "Message from Claude", at: AT, status: null } });
    const heading = await screen.findByRole("heading", { name: "Message", level: 4 });
    expect(within(heading.closest("section")!).getByText("Not saved — turn on Save prompts and commands in Settings › Privacy")).toBeTruthy();
    expectNothingAbsent();
    view.unmount();
    // A message beside input and output: the one button closes the last text section.
    const both = action(17, AT, "Bash", "x", "ok");
    open(activityDoc(both, { message: captured("A note"), input: captured("x") }, { representation_truncated: { message: true } }));
    const io = await screen.findByRole("heading", { name: "Input and output" });
    expect(screen.getAllByRole("button", { name: "Load full content" })).toHaveLength(1);
    expect(within(io.closest("section")!).getByRole("button", { name: "Load full content" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Message" }).compareDocumentPosition(io) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("can return to previews when the bounded full-content response is too large", async () => {
    const item = action(11, AT, "Bash", "x", "ok");
    const key = keyOf(item.activity_id);
    const doc = activityDoc(item, { input: captured("short") }, { representation_truncated: { input: true } });
    const { cli } = open(doc, { routes: { [`${key} --bodies`]: { lines: [JSON.stringify({ schema_version: 1, event: "error", code: "response_too_large", message: "too large" })], code: 1 } } });
    fireEvent.click(await screen.findByRole("button", { name: "Load full content" }));
    expect((await screen.findByRole("alert")).textContent).toContain("too much to show");
    fireEvent.click(screen.getByRole("button", { name: "Use previews" }));
    await screen.findByRole("heading", { name: "Input and output" });
    expect(timelineReads(cli)).toEqual([key, `${key} --bodies`, key]);
  });

  it("discards a late response for an obsolete selected activity", async () => {
    const old = action(12, AT, "Bash", '{"command":"old"}', "ok");
    const next = action(13, AT, "Read", '{"file_path":"next.ts"}', "ok");
    const cli = fakeCli({ [keyOf(old.activity_id)]: reply(activityDoc(old, { input: captured("old input") })), [keyOf(next.activity_id)]: reply(activityDoc(next, { input: captured("next input") })), ...STORAGE });
    const releaseOld = cli.hold(keyOf(old.activity_id));
    function SwitchActivity() {
      const [item, setItem] = useState(old);
      return <><button onClick={() => setItem(next)}>Select next</button><SessionActivityDetail sessionRef={TIMELINE_REF} snapshot={TIMELINE_SNAPSHOT} selection={selectionOf(item)} agent={CLAUDE} onClose={() => {}} onRefresh={() => {}} /></>;
    }
    renderWith(<SwitchActivity />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Select next", hidden: true }));
    expect(await screen.findByText("next input")).toBeTruthy();
    releaseOld();
    await act(async () => {});
    expect(screen.queryByText("old input")).toBeNull();
    expect(timelineReads(cli)).toEqual([keyOf(old.activity_id), keyOf(next.activity_id)]);
  });

  it.each(["the close button", "Escape", "a click outside"])("closes on %s and reports the close once focus is released", async (how) => {
    const item = action(14, AT, "Bash", "x", "ok");
    const { onClose } = open(activityDoc(item));
    const dialog = screen.getByRole("dialog", { name: "Bash" });
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    if (how === "the close button") {
      const close = within(dialog).getByRole("button", { name: "Close detail" });
      expect(close.getAttribute("title")).toBe("Close");
      fireEvent.click(close);
    } else if (how === "Escape") fireEvent.keyDown(dialog, { key: "Escape" });
    else {
      const overlay = document.querySelector<HTMLElement>('[data-slot="dialog-overlay"]')!;
      fireEvent.pointerDown(overlay, { button: 0, pointerType: "mouse" });
      fireEvent.pointerUp(overlay, { button: 0, pointerType: "mouse" });
      fireEvent.click(overlay);
    }
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  });
});

describe("checks that could not decide and the after-the-call goal check", () => {
  it("separates the emitted decision, the inconclusive check, and the received tool result", async () => {
    const item = action(41, AT, "mcp__codex_app__update_running_summary", undefined, "not_checked", {
      check_reason: "Security check could not decide", governance: [check("ALLOW", { applied: "", emitted: true, refused: false, write_state: "complete", bytes_expected: 114, bytes_written: 114 })], execution: "result_received",
    });
    open(activityDoc(item, { reason: captured("No check denied the action.") }));
    const dialog = screen.getByRole("dialog");
    expect(await within(dialog).findByText("Catalyst allowed this. The tool returned a result.")).toBeTruthy();
    expect(within(dialog).getByText("Security check could not decide")).toBeTruthy();
    expect(within(dialog).getByText("Reason: No check denied the action.")).toBeTruthy();
    expect(within(dialog).queryByText(/succeeded/i)).toBeNull();
  });

  it("shows a silent note quietly: a gray inconclusive status, what it means, and its reason", async () => {
    const reason = "Not checked against the goal: OpenBox could not tell which files it writes (a variable names the path).";
    const item = action(40, AT, "Bash", '{"command":"cp a $OUT"}', "not_checked", { governance: [check("not_checked", { source: "local_constraints", applied: "", emitted: false, refused: false })], execution: "succeeded" });
    open(activityDoc(item, { reason: captured(reason) }));
    const dialog = screen.getByRole("dialog");
    expect(await within(dialog).findByText("This chat’s rules couldn’t decide on this one.")).toBeTruthy();
    expect(within(dialog).getByText(/^Reason:/).textContent).toBe(`Reason: ${reason.replace(/\.$/, "")}.`);
    const badge = within(dialog).getByText("Check inconclusive");
    expect(badge.closest('[data-slot="badge"]')?.className ?? badge.className).not.toMatch(/warning|error/);
    expect(within(dialog).queryByText(/Unknown decision|does not recognise/)).toBeNull();
  });

  it.each([
    [{ state: "queued" as const }, "Goal check: waiting. The answer comes with the agent’s next action."],
    [{ state: "answered" as const, goal: "ok" as const }, "Goal check: answered, on goal."],
    [{ state: "answered" as const, goal: "breaks" as const, rules_broken: 2 }, "Goal check: answered, off goal, and it breaks 2 rules for this chat."],
    [{ state: "answered" as const, goal: "unsure" as const }, "Goal check: the model wasn’t sure."],
    [{ state: "not_answered" as const, code: "model_unavailable" }, "Goal check didn’t finish, so Catalyst let the agent carry on."],
  ])("says where the goal check after the call stands (%o)", async (goalCheck, sentence) => {
    const item = action(41, AT, "Edit", '{"file_path":"src/app.ts"}', "ok", { goal_check: goalCheck });
    open(activityDoc(item));
    const line = await screen.findByText(sentence);
    expect(line.getAttribute("data-slot")).toBe("goal-check");
    expect(line.closest("section")?.querySelector("h4")?.textContent).toBe("Catalyst checks");
  });

  it("takes the goal check from the list row when the activity read has none", async () => {
    const item = action(42, AT, "Edit", '{"file_path":"src/app.ts"}', "ok");
    open(activityDoc(item), { selection: { ...selectionOf(item), goalCheck: { state: "queued" } } });
    expect(await screen.findByText("Goal check: waiting. The answer comes with the agent’s next action.")).toBeTruthy();
  });
});
