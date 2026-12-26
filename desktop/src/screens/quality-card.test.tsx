// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import type { CheckActivity, QualityItem, ReviewQuality } from "../cli/types";
import { isReview } from "../cli/types";
import { AS_OF, doc, fakeCli, fakeShell, inShell, renderWith } from "../testing/harness";
import ReviewWeek from "./ReviewWeek";

beforeAll(() => { vi.spyOn(Date.prototype, "toISOString").mockReturnValue(AS_OF); });
afterAll(() => { vi.restoreAllMocks(); });

const week = JSON.parse(readFileSync(join(__dirname, "../cli/__fixtures__/review__week.json.golden"), "utf8")) as Record<string, unknown>;
const reviewKey = (since: "7d" | "30d") => `review --since ${since} --as-of ${AS_OF}`;
const SESSION = `sref1_${"c".repeat(64)}`;
const at = (minute: number) => `2026-11-09T14:${String(minute).padStart(2, "0")}:00Z`;

const items: QualityItem[] = [
  { kind: "demoted", at: at(50), check: "dangerous_commands", text: "dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days" },
  { kind: "stopped", at: at(45), session_ref: SESSION, check: "safety", rule: "dangerous_commands.rm_rf", occurrence_id: "a1" },
  { kind: "marked_wrong", at: at(40), session_ref: SESSION, check: "safety", rule: "dangerous_commands.rm_rf", occurrence_id: "a1" },
  { kind: "asked", at: at(30), session_ref: SESSION, check: "rules", rule: "no-env-writes", occurrence_id: "b2" },
  { kind: "restored", at: at(20), text: "restored a saved work tree" },
  { kind: "promoted", at: at(10), check: "sensitive_files", text: "sensitive_files steps up to enforce: 9 of 9 answers right in 30 days" },
  { kind: "noted", at: at(5), check: "rules", rule: "prefer-small-diffs", occurrence_id: "c3" },
];
const quality: ReviewQuality = { since: "2026-11-02T15:04:00Z", calls_checked: 1284, stopped: 1, asked: 1, noted: 1, marked_wrong: 1, restored: 1, promoted: 1, demoted: 1, items };
const withQuality = (q?: ReviewQuality) => ({ lines: [doc({ ...week, ...(q ? { quality: q } : {}) })] });
const card = async (name: string) => within(await screen.findByRole("region", { name }));
const rows = (view: ReturnType<typeof within>): HTMLElement[] => view.getAllByRole("row").slice(1);

describe("quality card", () => {
  it("counts the window, names the checks that moved, and lists the rows behind the counts", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewKey("7d")]: withQuality(quality) }));
    const view = await card("How well checks did this week");
    const stats = view.getByText("Actions checked").closest('[data-slot="quality-stats"]') as HTMLElement;
    const figure = (label: string) => within(stats).getByText(label).parentElement?.querySelector("b")?.textContent;
    expect([figure("Actions checked"), figure("Stopped"), figure("Asked"), figure("Warned"), figure("Marked wrong"), figure("Restored")]).toEqual(["1,284", "1", "1", "1", "1", "1"]);
    expect(view.getByText("1 check made stricter")).toBeTruthy();
    expect(view.getByText("1 check made looser")).toBeTruthy();
    expect(rows(view)).toHaveLength(items.length);
    // A change says what happened to the check, in the CLI's own sentence.
    expect(view.getByText("dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days")).toBeTruthy();
    // The rule's title as the rest of the app words it.
    expect(within(rows(view)[1]!).getByText("Dangerous commands rm rf")).toBeTruthy();
    // It follows the rules list, which leads the page.
    const quality7 = screen.getByRole("region", { name: "How well checks did this week" });
    expect(quality7.compareDocumentPosition(screen.getAllByText("Blocked by a rule")[0]!) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
  });

  it("titles a 30 day window as one, and leaves out a count of notes and changes when there were none", async () => {
    const none = { ...quality, noted: 0, promoted: 0, demoted: 0, items: items.filter((i) => !["noted", "promoted", "demoted"].includes(i.kind)) };
    renderWith(<ReviewWeek since="30d" />, fakeCli({ [reviewKey("30d")]: withQuality(none) }));
    const view = await card("How well checks did over the last 30 days");
    expect(view.queryByText("Warned", { selector: "span" })).toBeNull();
    expect(view.queryByText(/check made stricter|check made looser/)).toBeNull();
  });

  it("filters the rows by kind, Changes being checks promoted or demoted", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewKey("7d")]: withQuality(quality) }));
    const view = await card("How well checks did this week");
    const filter = view.getByRole("radiogroup", { name: "Show rows" });
    const kinds = () => rows(view).map((row) => within(row).getAllByRole("cell")[1]!.textContent);
    expect(kinds()).toEqual(["Made looser", "Stopped", "Marked wrong", "Asked", "Restored", "Made stricter", "Warned"]);
    fireEvent.click(within(filter).getByRole("radio", { name: "Stopped" }));
    expect(kinds()).toEqual(["Stopped"]);
    fireEvent.click(within(filter).getByRole("radio", { name: "Marked wrong" }));
    expect(kinds()).toEqual(["Marked wrong"]);
    fireEvent.click(within(filter).getByRole("radio", { name: "Changes" }));
    expect(kinds()).toEqual(["Made looser", "Made stricter"]);
    fireEvent.click(within(filter).getByRole("radio", { name: "Restored" }));
    expect(kinds()).toEqual(["Restored"]);
    fireEvent.click(within(filter).getByRole("radio", { name: "All" }));
    expect(kinds()).toHaveLength(items.length);
  });

  it("says so when a filter has no rows", async () => {
    const quiet = { ...quality, items: items.filter((i) => i.kind !== "asked") };
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewKey("7d")]: withQuality(quiet) }));
    const view = await card("How well checks did this week");
    fireEvent.click(view.getByRole("radio", { name: "Asked" }));
    expect(view.getByText("Nothing here for this filter")).toBeTruthy();
  });

  it("opens the session a row came from, and offers none for a row without one", async () => {
    const shell = fakeShell();
    renderWith(inShell(<ReviewWeek since="7d" />, shell), fakeCli({ [reviewKey("7d")]: withQuality(quality) }));
    const view = await card("How well checks did this week");
    expect(view.getAllByRole("button", { name: /^View chat/ })).toHaveLength(3);
    fireEvent.click(within(rows(view)[1]!).getByRole("button", { name: /^View chat/ }));
    expect(shell.openSession).toHaveBeenCalledWith(SESSION, "timeline");
    expect(within(rows(view)[0]!).queryByRole("button")).toBeNull();
  });

  it("shows ten rows at a time", async () => {
    const many = Array.from({ length: 25 }, (_, i): QualityItem => ({ kind: "stopped", at: at(i), check: "safety", rule: `rule.${i}` }));
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewKey("7d")]: withQuality({ ...quality, stopped: 25, items: many }) }));
    const view = await card("How well checks did this week");
    expect(rows(view)).toHaveLength(10);
    fireEvent.click(view.getByRole("button", { name: "Show more (15 left)" }));
    expect(rows(view)).toHaveLength(20);
    fireEvent.click(view.getByRole("button", { name: "Show more (5 left)" }));
    expect(rows(view)).toHaveLength(25);
    expect(view.queryByRole("button", { name: /Show More/ })).toBeNull();
  });

  // The figures as `checks report --json` prints them for a fixture trace with known counts (Go-pinned bytes).
  const activity = (JSON.parse(readFileSync(join(__dirname, "../cli/__fixtures__/checks__report.json.golden"), "utf8")) as { activity: CheckActivity }).activity;

  it("rejects invalid gap counts before rendering the quality card", () => {
    const review = (gaps: unknown) => ({ ...week, quality: { ...quality, activity: { ...activity, gaps } } });
    expect(isReview(review(undefined))).toBe(true);
    expect(isReview(review({ observation: 0 }))).toBe(true);
    for (const invalid of [[], null, { observation: null }, { hook: -1 }, { rule: 0.5 }]) {
      expect(isReview(review(invalid))).toBe(false);
    }
  });

  it("accepts reports from before and after judge answer bands were recorded", () => {
    const review = (split: unknown) => ({ ...week, quality: { ...quality, activity: { ...activity, undecided_answers: split } } });
    expect(isReview(review(undefined))).toBe(true);
    expect(isReview(review(activity.undecided_answers))).toBe(true);
    const row = activity.undecided_answers![0]!;
    for (const invalid of [null, {}, [{ ...row, insufficient: -1 }], [{ ...row, tool_kind: false }]]) {
      expect(isReview(review(invalid))).toBe(false);
    }
  });

  it("shows the number of unfinished checks by source", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewKey("7d")]: withQuality({ ...quality, activity }) }));
    const figures = await screen.findByRole("list", { name: "Checks that could not finish" });
    expect(within(figures).getByText("File changes")).toBeTruthy();
    expect(within(figures).getByText("1")).toBeTruthy();
  });

  it("shows the calls by check group with the days they cover, and the hints apart from the wrong marks", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewKey("7d")]: withQuality({ ...quality, activity }) }));
    const view = await card("How well checks did this week");
    const section = within(view.getByText("Actions by check group").closest('[data-slot="quality-activity"]') as HTMLElement);
    expect(section.getByText("Covers 7 days since 2026-11-03.")).toBeTruthy();
    const groupRows = within(section.getByRole("table", { name: "Actions by check group" })).getAllByRole("row").slice(1)
      .map((row) => within(row).getAllByRole("cell").map((cell) => cell.textContent));
    expect(groupRows).toEqual([
      ["All actions", "8", "2 (25%)", "2 (25%)", "4 (50%)"],
      ["Rules", "5", "1 (20%)", "2 (40%)", "2 (40%)"],
      ["Goal", "1", "1 (100%)", "0 (0%)", "0 (0%)"],
      ["Security", "8", "7 (88%)", "0 (0%)", "1 (13%)"],
      ["Organization policy", "2", "1 (50%)", "0 (0%)", "1 (50%)"],
    ]);
    const hints = view.getByText("Hints").closest('[data-slot="quality-hints"]') as HTMLElement;
    const hintRows = within(within(hints).getByRole("table", { name: "Hints" })).getAllByRole("row").slice(1);
    expect(hintRows).toHaveLength(3);
    expect(within(hintRows[0]!).getByText("Repeated", { selector: "span" })).toBeTruthy();
    expect(within(hintRows[2]!).getByText("then 1 passed, 0 asked, 0 blocked")).toBeTruthy();
    // A hint is never called wrong, and it sits after the rows with the wrong marks.
    expect(hints.textContent?.toLowerCase()).not.toContain("wrong");
    expect(view.getByRole("radiogroup", { name: "Show rows" }).compareDocumentPosition(hints) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("says when the window is longer than the trace keeps", async () => {
    const short = { ...activity, window: { ...activity.window, from: "2026-11-03T00:00:00Z", days: 7, requested_days: 30, retained_days: 7, short: true }, rules: [] };
    renderWith(<ReviewWeek since="30d" />, fakeCli({ [reviewKey("30d")]: withQuality({ ...quality, activity: short }) }));
    const view = await card("How well checks did over the last 30 days");
    expect(view.getByText("Covers 7 days since 2026-11-03. Catalyst keeps 7 days of history, so this shows 7 of the 30 days you picked.")).toBeTruthy();
    expect(view.queryByText("Hints")).toBeNull();
  });

  it("is calm when the window has no quality section", async () => {
    const cli = fakeCli({ [reviewKey("7d")]: withQuality() });
    renderWith(<ReviewWeek since="7d" />, cli);
    const view = await card("How well checks did this week");
    expect(view.getByText("Nothing was checked or stopped in this window")).toBeTruthy();
    // The rules below it still load, from the same one read.
    await waitFor(() => expect(screen.getAllByText("Blocked by a rule").length).toBeGreaterThan(0));
    expect(cli.argsOf()).toEqual([reviewKey("7d")]);
  });
});
