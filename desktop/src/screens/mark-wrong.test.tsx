// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { TimelineOccurrence } from "../cli/timeline-types";
import { fail, fakeCli, ok, renderWith, type FakeCli } from "../testing/harness";
import { action, activityDoc, captured, listDoc, TIMELINE_REF, TIMELINE_SNAPSHOT, turn } from "../testing/timeline-documents";
import SessionTimeline from "./SessionTimeline";


const at = (minute: number) => `2026-11-18T16:${String(minute).padStart(2, "0")}:00Z`;
const base = `timeline --session-ref ${TIMELINE_REF}`;
const frozen = `${base} --snapshot ${TIMELINE_SNAPSHOT}`;
const reply = (value: unknown) => ({ lines: [JSON.stringify(value)] });

const blocked = action(3, at(3), "Write", '{"file_path":"/repo/x.ts"}', "blocked");
const allowed = action(4, at(4), "Bash", '{"command":"ls"}', "ok");
const history = (...items: typeof blocked[]) => listDoc([turn(items, { summary: { blocked: items.filter((i) => i.status === "blocked").length } })], items);
const detailKey = (item: typeof blocked) => `${frozen} --activity-id ${item.activity_id}`;

const OCCURRENCE = "0123456789abcdef0123456789abcdef";
const occurrence = (over: Partial<TimelineOccurrence> = {}): TimelineOccurrence => ({ occurrence_id: OCCURRENCE, check: "safety", rule: "dangerous_commands.rm_rf", action: "block", marked_wrong: false, ...over });
const detail = (item: typeof blocked, occurrences: TimelineOccurrence[]) => activityDoc(item, { input: captured(item.preview ?? ""), reason: captured("Removes files outside the project") }, { occurrences });
const wrongKey = (reason?: string, id = OCCURRENCE) => `checks wrong ${id}${reason ? ` --reason ${reason}` : ""}`;

const show = (cli: FakeCli) => renderWith(<SessionTimeline sessionRef={TIMELINE_REF} provider="claude-code" projectRoot="/repo" />, cli);
/** Opens the blocked row in place and waits for its story to have read the activity. */
async function openRow(cli: FakeCli, item = blocked) {
  fireEvent.click(await screen.findByRole("button", { name: /x\.ts/ }));
  await waitFor(() => expect(cli.argsOf()).toContain(detailKey(item)));
  return within(screen.getByText("Decided by").closest('[data-slot="problem-story"]') as HTMLElement);
}

describe("This is wrong", () => {
  const newest = `${base} --from-end`;

  it("opens a stopped row to a button; the dialog sends the reason, shows the answer and the row says Marked wrong", async () => {
    const cli = fakeCli({
      [newest]: reply(history(blocked)),
      [detailKey(blocked)]: reply(detail(blocked, [occurrence()])),
      [wrongKey("Only a scratch folder")]: ok({
        occurrence_id: OCCURRENCE, check: "safety", rule: "dangerous_commands.rm_rf", change: "demoted",
        text: "OpenBox: marked wrong. The answer is in your local record and the next corpus export; nothing left this machine.\ndangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days; openbox safety set dangerous_commands <mode> pins it.",
      }),
    });
    show(cli);
    const story = await openRow(cli);
    fireEvent.click(await story.findByRole("button", { name: "This is wrong: Dangerous commands rm rf" }));
    const dialog = await screen.findByRole("dialog", { name: "Mark this as wrong?" });
    const why = within(dialog).getByLabelText("Why was it wrong? (optional)");
    expect(within(dialog).getByText("0 of 500")).toBeTruthy();
    expect((why as HTMLTextAreaElement).maxLength).toBe(500);
    fireEvent.change(why, { target: { value: "Only a scratch folder" } });
    expect(within(dialog).getByText("21 of 500")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Mark as Wrong" }));
    // Exactly what the bridge is given: it adds --json itself.
    await waitFor(() => expect(cli.argsOf()).toContain(wrongKey("Only a scratch folder")));
    const done = await screen.findByRole("dialog", { name: "Marked wrong" });
    expect(within(done).getByText("Marked wrong. The answer is in your local record and the next corpus export; nothing left this machine.")).toBeTruthy();
    // A check stepping back is said prominently, in its own panel.
    expect(done.querySelector('[data-slot="wrong-change"]')?.textContent).toContain("dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days");
    expect(within(done).getByText("A check stepped back")).toBeTruthy();
    fireEvent.click(within(done).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // The row has the answer without a full reload: a badge, no button, and no second read.
    expect(story.getByText("Marked wrong")).toBeTruthy();
    expect(story.queryByRole("button", { name: /This is wrong/ })).toBeNull();
    expect(cli.argsOf().filter((args) => args === detailKey(blocked))).toHaveLength(1);
    // Closing the row and opening it again still says so.
    const row = screen.getByRole("button", { name: /x\.ts/ });
    fireEvent.click(row);
    fireEvent.click(row);
    expect(within(screen.getByText("Decided by").closest('[data-slot="problem-story"]') as HTMLElement).getByText("Marked wrong")).toBeTruthy();
  });

  it("names what the second line is: a held-back step back, an uncounted mark, a plain note", async () => {
    const cases = [
      { fields: { needs_confirmation: true, text: "OpenBox: marked wrong.\nThis mark meets the bar to step dangerous_commands back to monitor, but that needs your confirmation." }, heading: "A step back needs your confirmation" },
      { fields: { not_counted: true, text: "OpenBox: marked wrong.\nThe approval key is not reachable, so this mark is kept as a label but does not count toward the check's mode." }, heading: "This mark was not counted" },
      { fields: { text: "OpenBox: marked wrong.\nSomething else to know." }, heading: "More from OpenBox" },
    ];
    for (const { fields, heading } of cases) {
      const cli = fakeCli({
        [newest]: reply(history(blocked)),
        [detailKey(blocked)]: reply(detail(blocked, [occurrence()])),
        [wrongKey(undefined)]: ok({ occurrence_id: OCCURRENCE, check: "safety", rule: "dangerous_commands.rm_rf", ...fields }),
      });
      show(cli);
      const story = await openRow(cli);
      fireEvent.click(await story.findByRole("button", { name: "This is wrong: Dangerous commands rm rf" }));
      fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Mark as Wrong" }));
      const done = await screen.findByRole("dialog", { name: "Marked wrong" });
      expect(within(done).getByText(heading)).toBeTruthy();
      expect(within(done).queryByText("A check stepped back")).toBeNull();
      cleanup();
    }
  });

  it("sends no reason when none is typed, and lists one button per interruption", async () => {
    const other = "fedcba9876543210fedcba9876543210";
    const cli = fakeCli({
      [newest]: reply(history(blocked)),
      [detailKey(blocked)]: reply(detail(blocked, [occurrence(), occurrence({ occurrence_id: other, check: "rules", rule: "no-env-writes", action: "ask" })])),
      [wrongKey(undefined, other)]: ok({ occurrence_id: other, check: "rules", rule: "no-env-writes", text: "OpenBox: marked wrong. The answer is in your local record and the next corpus export; nothing left this machine." }),
    });
    show(cli);
    const story = await openRow(cli);
    expect(await story.findAllByRole("button", { name: /^This is wrong:/ })).toHaveLength(2);
    expect(story.getByText("No env writes")).toBeTruthy();
    fireEvent.click(story.getByRole("button", { name: "This is wrong: No env writes" }));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Mark as Wrong" }));
    await waitFor(() => expect(cli.argsOf()).toContain(wrongKey(undefined, other)));
    const done = await screen.findByRole("dialog", { name: "Marked wrong" });
    // No second line: nothing stepped back.
    expect(done.querySelector('[data-slot="wrong-change"]')).toBeNull();
    fireEvent.click(within(done).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // Only the answered one changed.
    expect(story.getAllByRole("button", { name: /^This is wrong:/ })).toHaveLength(1);
    expect(story.getByRole("button", { name: "This is wrong: Dangerous commands rm rf" })).toBeTruthy();
  });

  it("shows a quiet Marked wrong, and no button, for an occurrence already marked", async () => {
    const cli = fakeCli({ [newest]: reply(history(blocked)), [detailKey(blocked)]: reply(detail(blocked, [occurrence({ marked_wrong: true })])) });
    show(cli);
    const story = await openRow(cli);
    expect(await story.findByText("Marked wrong")).toBeTruthy();
    expect(story.queryByRole("button", { name: /This is wrong/ })).toBeNull();
  });

  it("shows no control for a row whose checks issued nothing to mark", async () => {
    const cli = fakeCli({ [newest]: reply(history(blocked)), [detailKey(blocked)]: reply(detail(blocked, [])) });
    show(cli);
    const story = await openRow(cli);
    await waitFor(() => expect(story.getByText("Removes files outside the project")).toBeTruthy());
    expect(story.queryByText("Was it wrong?")).toBeNull();
  });

  it("shows a CLI error in the dialog, keeps what was typed and retries", async () => {
    const cli = fakeCli({
      [newest]: reply(history(blocked)),
      [detailKey(blocked)]: reply(detail(blocked, [occurrence()])),
      [wrongKey("Too strict")]: [fail("failed", "no interruption in the local record"), ok({ occurrence_id: OCCURRENCE, text: "OpenBox: marked wrong. The answer is in your local record and the next corpus export; nothing left this machine." })],
    });
    show(cli);
    const story = await openRow(cli);
    fireEvent.click(await story.findByRole("button", { name: /^This is wrong:/ }));
    const dialog = await screen.findByRole("dialog", { name: "Mark this as wrong?" });
    fireEvent.change(within(dialog).getByLabelText("Why was it wrong? (optional)"), { target: { value: "Too strict" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Mark as Wrong" }));
    expect(await within(dialog).findByText("no interruption in the local record")).toBeTruthy();
    expect((within(dialog).getByLabelText("Why was it wrong? (optional)") as HTMLTextAreaElement).value).toBe("Too strict");
    // Nothing was marked, and the row still offers it.
    expect(story.queryByText("Marked wrong")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: "Try Again" }));
    expect(await screen.findByRole("dialog", { name: "Marked wrong" })).toBeTruthy();
    expect(cli.argsOf().filter((args) => args === wrongKey("Too strict"))).toHaveLength(2);
  });

  it("treats an answer the CLI already had as success", async () => {
    const cli = fakeCli({
      [newest]: reply(history(blocked)),
      [detailKey(blocked)]: reply(detail(blocked, [occurrence()])),
      [wrongKey()]: ok({ occurrence_id: OCCURRENCE, already: true, text: "OpenBox: this was already marked wrong; nothing was recorded again." }),
    });
    show(cli);
    const story = await openRow(cli);
    fireEvent.click(await story.findByRole("button", { name: /^This is wrong:/ }));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Mark as Wrong" }));
    const done = await screen.findByRole("dialog", { name: "Marked wrong" });
    expect(within(done).getByText("This was already marked wrong; nothing was recorded again.")).toBeTruthy();
    fireEvent.click(within(done).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(story.getByText("Marked wrong")).toBeTruthy());
  });

  it("Cancel leaves the row as it was and sends nothing", async () => {
    const cli = fakeCli({ [newest]: reply(history(blocked)), [detailKey(blocked)]: reply(detail(blocked, [occurrence()])) });
    show(cli);
    const story = await openRow(cli);
    fireEvent.click(await story.findByRole("button", { name: /^This is wrong:/ }));
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(cli.argsOf().some((args) => args.startsWith("checks wrong"))).toBe(false);
    expect(story.getByRole("button", { name: /^This is wrong:/ })).toBeTruthy();
  });

  it("offers the button in the full detail too, so an allowed call with a note can be answered", async () => {
    const noted = occurrence({ occurrence_id: "aaaabbbbccccddddaaaabbbbccccdddd", check: "rules", rule: "prefer-small-diffs", action: "note" });
    const cli = fakeCli({
      [newest]: reply(history(allowed)),
      [detailKey(allowed)]: reply(detail(allowed, [noted])),
      [wrongKey(undefined, noted.occurrence_id)]: ok({ occurrence_id: noted.occurrence_id, text: "OpenBox: marked wrong. The answer is in your local record and the next corpus export; nothing left this machine." }),
    });
    show(cli);
    fireEvent.click(await screen.findByRole("button", { name: /ls/ }));
    const detailDialog = await screen.findByRole("dialog");
    expect(await within(detailDialog).findByText("Prefer small diffs")).toBeTruthy();
    fireEvent.click(within(detailDialog).getByRole("button", { name: "This is wrong: Prefer small diffs" }));
    const asking = (await screen.findAllByRole("dialog", { name: "Mark this as wrong?" }))[0]!;
    fireEvent.click(within(asking).getByRole("button", { name: "Mark as Wrong" }));
    await waitFor(() => expect(cli.argsOf()).toContain(wrongKey(undefined, noted.occurrence_id)));
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Marked wrong" })).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(within(detailDialog).getByText("Marked wrong")).toBeTruthy());
  });
});
