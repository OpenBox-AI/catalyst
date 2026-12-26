// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import { AS_OF, doc, ev, fail, fakeCli, mismatch, ok, pageInfo, renderWith } from "../testing/harness";
import FindingDetail from "./FindingDetail";
import ReviewToday from "./ReviewToday";
import ReviewWeek from "./ReviewWeek";

const fixture = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", name), "utf8").trim();
const golden = (name: string) => ({ lines: [fixture(name)] });
/** The CLI's multi-page goldens: 15 blocked and 12 allowed today; 15 rules over 7 days. */
const manyToday = JSON.parse(fixture("today__many.json.golden")) as { blocked: Record<string, unknown>[]; allowed: Record<string, unknown>[] };
const manyReview = JSON.parse(fixture("review__many.json.golden")) as { rules: Record<string, unknown>[] };
const todayArgs = `today --as-of ${AS_OF}`;
const reviewArgs = (since: "7d" | "30d") => `review --since ${since} --as-of ${AS_OF}`;

beforeAll(() => {
  vi.spyOn(Date.prototype, "toISOString").mockReturnValue(AS_OF);
});

afterAll(() => {
  vi.restoreAllMocks();
});
/** The card under a section heading, and its rows. */
const card = (name: string) => screen.getByRole("heading", { name }).closest('[data-slot="card"]') as HTMLElement;
const rowsIn = (el: HTMLElement) => el.querySelectorAll('[data-slot="setting-row"]');
/** The card's summary line, on the right of its heading. */
const summaryOf = (el: HTMLElement) => (el.querySelector('[data-slot="card-header"] .text-muted-foreground') as HTMLElement).textContent;
const alignment = {
  since: "2026-11-04T09:00:00Z",
  blocked: 2,
  notified: 1,
  resolved: 1,
  retried: 1,
  history_gap: true,
  entries: [
    { id: "a1", at: AS_OF, session_id: "s", provider: "codex", cause: "outside_area", outcome: "retry", question_id: "D-1", recovery_ms: 1250 },
  ],
};

describe("ReviewToday", () => {
  it("shows local alignment activity beside unchanged safety and rule results", async () => {
    const today = JSON.parse(fixture("today__busy.json.golden"));
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: { lines: [doc({ ...today, alignment })] } }));
    const local = await screen.findByRole("region", { name: "Goal checks" });
    expect(within(local).getByText("2 blocked")).toBeTruthy();
    expect(within(local).getByText("1 warned")).toBeTruthy();
    expect(within(local).getByText("1 answered")).toBeTruthy();
    expect(within(local).getByText("1 retry passed")).toBeTruthy();
    expect(within(local).getByText("Outside area")).toBeTruthy();
    expect(within(local).getByText("Passed the goal check on the second try")).toBeTruthy();
    expect(within(local).getByText("Recovery time 1.25 s")).toBeTruthy();
    expect(local.querySelector(`time[datetime="${AS_OF}"]`)).toBeTruthy();
    expect(within(local).getByText("Some goal-check history is missing for this period.")).toBeTruthy();
    expect(rowsIn(card("Flagged in sessions"))).toHaveLength(today.blocked.length + today.allowed.length);
  });

  it("puts the Security Check first, then one list of what was flagged, each row opening its finding or Decide", async () => {
    const onOpen = vi.fn();
    const onDecide = vi.fn();
    renderWith(<ReviewToday onOpen={onOpen} onDecide={onDecide} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    const scan = await screen.findByRole("region", { name: "Security Check" });
    expect(within(scan).getByText("Agent settings, instructions and connected tools")).toBeTruthy();
    expect(within(scan).getByText("Not checked yet.")).toBeTruthy();
    expect(within(scan).getByText("Not checked")).toBeTruthy();
    const flagged = await screen.findByRole("region", { name: "Flagged in sessions" });
    expect(summaryOf(flagged)).toMatch(/^\d+ flagged · \d+ blocked · 1 allowed by you$/);
    for (const name of ["Seen today", "Acknowledged"]) expect(screen.getByRole("heading", { name })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Blocked" })).toBeNull();
    // Each row carries its verdict; one waiting for an answer offers Decide instead of View.
    const waiting = Array.from(rowsIn(flagged)).find((row) => row.textContent?.includes("Waiting for you")) as HTMLElement;
    expect(waiting).toBeTruthy();
    fireEvent.click(within(waiting).getByRole("button", { name: /^Decide/ }));
    expect(onDecide).toHaveBeenCalledOnce();
    expect(onOpen).not.toHaveBeenCalled();
    expect(within(flagged).getAllByText("Rule block")).toHaveLength(2);
    fireEvent.click(within(flagged).getByText("Secret in tool call"));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ finding_id: "5b9a5fbdf4e4cef7", outcome: "blocked" }));
    fireEvent.click(within(within(flagged).getByText("Secret in tool call").closest('[data-slot="setting-row"]') as HTMLElement).getByRole("button", { name: "View Secret in tool call" }));
    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("names nothing internal and has no refresh bar; the scanner sits under Technical details", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    await screen.findByRole("heading", { name: "Flagged in sessions" });
    expect(screen.queryByText(/Inference providers|model_not_ready|Today · All agents/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Refresh" })).toBeNull();
    expect(screen.queryByText("not running")).toBeNull();
    // The panel's own Technical details come last, after each acknowledgement's.
    fireEvent.click(screen.getAllByRole("button", { name: "Technical details" }).at(-1)!);
    expect(screen.getByText("not running")).toBeTruthy();
  });

  it("opens a watched category in a drawer that leads to Safety Checks", async () => {
    const onOpenSafety = vi.fn();
    renderWith(<ReviewToday onOpen={() => undefined} onOpenSafety={onOpenSafety} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    await screen.findByRole("heading", { name: "Seen today" });
    fireEvent.click(within(card("Seen today")).getByText("Context exfiltration"));
    const drawer = await screen.findByRole("dialog", { name: "Context exfiltration" });
    expect(within(drawer).getByText("Seen today").nextSibling?.textContent).toBe("2");
    expect(within(drawer).getByText("Warned only — Catalyst didn’t stop it")).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: "Open built-in checks" }));
    expect(onOpenSafety).toHaveBeenCalledOnce();
  });

  it("counts each section's total and pages Blocked and Allowed separately inside one list", async () => {
    // Page 2 of Blocked alone: the other list is empty, its page keeps its true total.
    const blocked2 = {
      ...manyToday,
      blocked: manyToday.blocked.slice(0, 5).map((e, i) => ({ ...e, finding_id: `page2-${i}`, path: `q0${i}` })),
      allowed: [],
      blocked_page: pageInfo(15, 2),
      allowed_page: pageInfo(12),
    };
    const cli = fakeCli({ [todayArgs]: golden("today__many.json.golden"), [`today --section blocked --page 2 --as-of ${AS_OF}`]: { lines: [doc(blocked2)] } });
    renderWith(<ReviewToday onOpen={() => undefined} />, cli);
    const flagged = await screen.findByRole("region", { name: "Flagged in sessions" });
    expect(summaryOf(flagged)).toBe("27 flagged · 15 blocked · 12 allowed by you");
    expect(rowsIn(flagged)).toHaveLength(20);
    const pagers = within(flagged).getAllByRole("navigation", { name: "Pages" });
    expect(pagers).toHaveLength(2);
    expect(within(pagers[0]!).getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    fireEvent.click(within(pagers[0]!).getByRole("button", { name: "2" }));
    await waitFor(() => expect(rowsIn(flagged)).toHaveLength(15));
    expect(within(flagged).getAllByText(/Action details saved/).length).toBeGreaterThanOrEqual(5);
    expect(summaryOf(flagged)).toBe("27 flagged · 15 blocked · 12 allowed by you");
    expect(cli.argsOf()).toEqual([todayArgs, `today --section blocked --page 2 --as-of ${AS_OF}`]);
    fireEvent.click(within(within(flagged).getAllByRole("navigation", { name: "Pages" })[0]!).getByRole("button", { name: "Previous" }));
    await waitFor(() => expect(rowsIn(flagged)).toHaveLength(20));
    expect(cli.argsOf()).toHaveLength(2);
  });

  it("shows an acknowledgement's reason, and its rule key under Technical details", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    await screen.findByRole("heading", { name: "Acknowledged" });
    const acknowledged = card("Acknowledged");
    expect(within(acknowledged).getByText("the generated client is rebuilt by make gen").closest("[data-user-content]")).toBeTruthy();
    fireEvent.click(within(acknowledged).getByText("Technical details"));
    expect(within(acknowledged).getByText("Rule ID")).toBeTruthy();
    expect(within(acknowledged).getByText("no-backend")).toBeTruthy();
  });

  it("says when nothing was flagged today, and hides the empty list", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: golden("today__cloud-empty.json.golden") }));
    expect(await screen.findByText("No findings")).toBeTruthy();
    expect(screen.getByText("Warnings about private data and risky commands appear here.")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Flagged in sessions" })).toBeNull();
    expect(screen.getByRole("region", { name: "Security Check" })).toBeTruthy();
  });

  it("shows a CLI error", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: fail("failed", "no trace directory") }));
    expect((await screen.findByRole("alert")).textContent).toContain("no trace directory");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step.");
  });
});

describe("ReviewWeek", () => {
  const ruleCard = (name: string) => screen.getAllByText(name)[0]!.closest('[data-slot="card"]') as HTMLElement;

  it("shows effective alignment coverage, and each rule's blocks and reports on one row", async () => {
    const data = JSON.parse(fixture("review__week.json.golden"));
    const rules = data.rules.map((rule: Record<string, unknown>) => ({ ...rule, useful_block: 4 }));
    renderWith(<ReviewWeek since="30d" />, fakeCli({ [reviewArgs("30d")]: { lines: [doc({ ...data, rules, alignment })] } }));
    const local = await screen.findByRole("region", { name: "Goal checks" });
    expect(local.querySelector(`time[datetime="${alignment.since}"]`)).toBeTruthy();
    const header = ruleCard("Blocked by a rule").querySelector('[data-slot="card-header"]') as HTMLElement;
    expect(header.textContent).toContain("4 marked helpful");
    expect(header.textContent).toMatch(/\d+ blocked/);
  });

  it("highlights noisy rules and applies the suggested change through config set", async () => {
    const cli = fakeCli({
      [reviewArgs("7d")]: golden("review__week.json.golden"),
      "config set": { lines: [ev("result", { ok: true, changes: [] })] },
    });
    renderWith(<ReviewWeek since="7d" />, cli);
    const row = (await screen.findByRole("button", { name: "Only watch this check" })).closest('[data-slot="card"]') as HTMLElement;
    expect(within(row).getByText("Fires often")).toBeTruthy();
    expect(within(row).getByText(/^\d+ blocked · 1 retry allowed · 3 always allowed$/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Switch to Relaxed" })).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "Only watch this check" }));
    await waitFor(() => expect(cli.argsOf()).toContain("config set"));
    const set = cli.calls.find((c) => c.args.join(" ") === "config set");
    expect(JSON.parse(set?.stdin ?? "{}")).toEqual({ changes: { "safety.checks.secret_in_tool_call": "monitor" } });
    expect(await within(row).findByText("Applied")).toBeTruthy();
  });

  it("opens a rule from its name, and its suggested change does not also open it", async () => {
    const onOpen = vi.fn();
    renderWith(<ReviewWeek since="7d" onOpen={onOpen} />, fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden"), "config set": ok() }));
    const row = (await screen.findByRole("button", { name: "Only watch this check" })).closest('[data-slot="card"]') as HTMLElement;
    fireEvent.click(within(row.querySelector("h3") as HTMLElement).getByRole("button"));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ rule: "secret_in_tool_call/github_token", kind: "safety" }));
    onOpen.mockClear();
    fireEvent.click(within(row).getByRole("button", { name: "Only watch this check" }));
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("shows 10 rules a page and opens the next page at page 1's snapshot", async () => {
    const page2 = { ...manyReview, rules: manyReview.rules.slice(0, 5).map((r, i) => ({ ...r, rule: `dangerous_commands/later-${i}` })), page: pageInfo(15, 2) };
    const cli = fakeCli({ [reviewArgs("7d")]: golden("review__many.json.golden"), [`review --since 7d --page 2 --as-of ${AS_OF}`]: { lines: [doc(page2)] } });
    renderWith(<ReviewWeek since="7d" />, cli);
    await screen.findAllByText("Built-in check");
    const ruleCards = () => screen.queryAllByText(/^\d+ blocked/);
    expect(ruleCards()).toHaveLength(10);
    const pager = screen.getByRole("navigation", { name: "Pages" });
    expect(within(pager).getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    fireEvent.click(within(pager).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(ruleCards()).toHaveLength(5));
    expect(cli.argsOf()).toEqual([reviewArgs("7d"), `review --since 7d --page 2 --as-of ${AS_OF}`]);
  });

  it("names a rule known only by a catalogue code as a built-in check, never by the code", async () => {
    const coded = { ...manyReview, rules: [{ ...manyReview.rules[0]!, title: "ATR-2026-00217" }], page: pageInfo(1) };
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewArgs("7d")]: { lines: [doc(coded)] } }));
    await screen.findAllByText(/Built-in check|Blocked by a rule/);
    expect(document.body.textContent).not.toContain("ATR-2026-00217");
  });

  it("explains an empty window", async () => {
    renderWith(<ReviewWeek since="30d" />, fakeCli({ [reviewArgs("30d")]: { lines: [doc({ window: "30 days", rules: [], page: pageInfo(0) })] } }));
    expect(await screen.findByText("No rule activity")).toBeTruthy();
    expect(screen.getByText("When a rule warns, asks or blocks, you’ll see which one and how often.")).toBeTruthy();
  });

  it("shows a refused change", async () => {
    const cli = fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden"), "config set": fail("read_only", "set by OPENBOX_SAFETY_PRESET") });
    renderWith(<ReviewWeek since="7d" />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Only watch this check" }));
    expect((await screen.findByRole("alert")).textContent).toContain("OPENBOX_SAFETY_PRESET");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewArgs("7d")]: mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step.");
  });

  it("lists a rule's recent records under it, each marked wrong with Wrong? or shown as Marked wrong", async () => {
    const quality = {
      since: "2026-11-02T00:00:00Z", calls_checked: 4, stopped: 2, asked: 0, noted: 0, marked_wrong: 1, restored: 0, promoted: 0, demoted: 0,
      items: [
        { kind: "stopped", at: AS_OF, session_ref: "sref-a", rule: "no-backend", occurrence_id: "occ-1" },
        { kind: "stopped", at: AS_OF, rule: "no-backend", occurrence_id: "occ-2" },
        { kind: "marked_wrong", at: AS_OF, rule: "no-backend", occurrence_id: "occ-2" },
      ],
    };
    const data = { window: "7 days", since: "2026-11-02T00:00:00Z", settings_file: "", page: pageInfo(1), quality,
      rules: [{ rule: "no-backend", title: "No backend edits", kind: "rule", category: "rule", blocked: 2, allowed_once: 0, allowed_always: 0, wrong: 1, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: AS_OF }] };
    const cli = fakeCli({ [reviewArgs("7d")]: { lines: [doc(data)] }, "checks wrong occ-1": { lines: [ev("result", { ok: true })] } });
    renderWith(<ReviewWeek since="7d" />, cli);
    const group = await screen.findByRole("region", { name: "No backend edits" });
    expect(group.querySelector('[data-slot="card-header"]')?.textContent).toContain("2 blocked · 1 reported wrong");
    const rows = rowsIn(group);
    expect(rows).toHaveLength(2);
    expect(within(rows[1] as HTMLElement).getByText("Marked wrong")).toBeTruthy();
    fireEvent.click(within(rows[0] as HTMLElement).getByRole("button", { name: "Wrong? No backend edits" }));
    await waitFor(() => expect(cli.argsOf()).toContain("checks wrong occ-1"));
    expect(await within(rows[0] as HTMLElement).findByText("Marked wrong")).toBeTruthy();
  });

  it("disables Apply while a change is saved", async () => {
    const cli = fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden"), "config set": ok() });
    const release = cli.hold("config set");
    renderWith(<ReviewWeek since="7d" />, cli);
    const apply = (await screen.findByRole("button", { name: "Only watch this check" })) as HTMLButtonElement;
    fireEvent.click(apply);
    await waitFor(() => expect(apply.disabled).toBe(true));
    release();
  });
});

const entry = { ts: "2026-11-09T09:12:00Z", finding_id: "S-3", session_ref: "s", rule_id: "secret_in_tool_call/aws-access-key", category: "context-exfiltration", severity: "critical", mode: "enforce", tool: "Write", path: "config/settings.py", outcome: "blocked" };

function mark(kind: "False alarm" | "Real problem" | "Prevented a mistake", reason: string) {
  fireEvent.click(screen.getByRole("button", { name: kind }));
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: reason } });
}

describe("ReviewWeek real attacks", () => {
  it("shows the real-attack reports per rule", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden") }));
    const row = (await screen.findByText(/1 reported as an attack/)).closest('[data-slot="card"]') as HTMLElement;
    expect(within(row).getByText("Fires often")).toBeTruthy();
    expect(within(row).queryByRole("button")).toBeNull();
  });
});

describe("FindingDetail", () => {
  it("preserves multiline command text and focuses feedback after a long command", () => {
    const command = "cat <<'END'\n  <script>not executable</script>\n" + "Long command output\n".repeat(100) + "END";
    const cli = fakeCli({});
    renderWith(<FindingDetail findingId="S-3" entry={{ ...entry, tool: "Bash", command }} onDone={() => undefined} />, cli);
    fireEvent.click(screen.getByText("Technical details"));
    const commandText = screen.getByLabelText("Command text");
    expect(commandText.textContent).toBe(command);
    expect(commandText.querySelector("script")).toBeNull();
    expect(commandText.tabIndex).toBe(0);
    fireEvent.click(screen.getByRole("button", { name: "False alarm" }));
    expect(document.activeElement).toBe(screen.getByLabelText("Reason"));
    expect(cli.argsOf()).toEqual([]);
  });

  it("reports a prevented mistake through the existing safety confirmation flow", async () => {
    const cli = fakeCli({ "safety report S-3 useful-block it prevented a deploy": ok() });
    const onDone = vi.fn();
    const { platform } = renderWith(<FindingDetail findingId="S-3" entry={entry} onDone={onDone} />, cli);
    mark("Prevented a mistake", "it prevented a deploy");
    expect(screen.getByText(platform.strings.systemConfirm)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(onDone).toHaveBeenCalled());
    expect(cli.argsOf()).toEqual(["safety report S-3 useful-block it prevented a deploy"]);
  });

  it("shows a saved prevented-mistake report and keeps allowed findings ineligible", () => {
    const { unmount } = renderWith(<FindingDetail findingId="S-3" entry={{ ...entry, report: "useful_block" }} onDone={() => undefined} />, fakeCli({}));
    expect(screen.getByText("Prevented a mistake")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Prevented a mistake" })).toBeNull();
    unmount();
    renderWith(<FindingDetail findingId="S-3" entry={{ ...entry, outcome: "allowed_once" }} onDone={() => undefined} />, fakeCli({}));
    expect(screen.queryByRole("button", { name: "Prevented a mistake" })).toBeNull();
    expect(screen.getByRole("button", { name: "False alarm" })).toBeTruthy();
  });

  it("shows the finding, needs a reason, then reports it", async () => {
    const cli = fakeCli({ "safety report S-3 false-alarm it was a fixture": ok() });
    const onDone = vi.fn();
    renderWith(<FindingDetail findingId="S-3" entry={entry} onDone={onDone} />, cli);
    expect(screen.getByText("Blocked")).toBeTruthy();
    fireEvent.click(screen.getByText("Technical details"));
    expect(screen.getByText("config/settings.py")).toBeTruthy();
    expect(screen.getAllByText("Blocked before it ran")).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "False alarm" }));
    const save = screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "it was a fixture" } });
    fireEvent.click(save);
    await waitFor(() => expect(onDone).toHaveBeenCalled());
  });

  it("says the report is confirmed in a macOS prompt", () => {
    const { platform } = renderWith(<FindingDetail findingId="S-3" entry={entry} onDone={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByRole("button", { name: "Real problem" }));
    expect(screen.getByText(platform.strings.systemConfirm)).toBeTruthy();
  });

  it("shows a report that was not confirmed", async () => {
    const cli = fakeCli({ "safety report S-3 false-alarm a fixture": fail("not_confirmed", "`openbox safety report` was not confirmed in the macOS prompt; nothing was changed") });
    const onDone = vi.fn();
    renderWith(<FindingDetail findingId="S-3" entry={entry} onDone={onDone} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "False alarm" }));
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "a fixture" } });
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect((await screen.findByRole("alert")).textContent).toContain("not confirmed in the macOS prompt");
    expect(onDone).not.toHaveBeenCalled();
  });

  it("shows an earlier report instead of offering to report again", () => {
    renderWith(<FindingDetail findingId="S-3" entry={{ ...entry, report: "false_alarm" }} onDone={() => undefined} />, fakeCli({}));
    expect(screen.getByText("As a false alarm")).toBeTruthy();
    expect(screen.getByText(/You reported this finding as a false alarm/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "False alarm" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Real problem" })).toBeNull();
  });

  it("shows a held prompt as held, not allowed", () => {
    const held = { ...entry, rule_id: "secret_in_prompt/aws_key", tool: "", path: undefined, outcome: "held" };
    renderWith(<FindingDetail findingId="S-3" entry={held} onDone={() => undefined} />, fakeCli({}));
    expect(screen.getByText("Blocked")).toBeTruthy();
    expect(screen.queryByText("ALLOW")).toBeNull();
    expect(screen.getAllByText("Stopped before it was sent")).toHaveLength(2);
    expect(screen.getByText("Prompt")).toBeTruthy();
    expect(screen.getByText("The prompt never reached the model")).toBeTruthy();
  });

  it("names the blocked command, or the field when its text is not kept", () => {
    const rm = { ...entry, rule_id: "dangerous_commands/rm-rf-home-or-root", tool: "Bash", path: "tool_input.command" };
    const { unmount } = renderWith(<FindingDetail findingId="S-3" entry={{ ...rm, command: "rm -rf ~/" }} onDone={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByText("Technical details"));
    expect(screen.getByText("rm -rf ~/")).toBeTruthy();
    expect(screen.getByText("tool_input.command")).toBeTruthy();
    unmount();
    renderWith(<FindingDetail findingId="S-3" entry={rm} onDone={() => undefined} />, fakeCli({}));
    fireEvent.click(screen.getByText("Technical details"));
    expect(screen.getByText("Not saved")).toBeTruthy();
    expect(screen.getByText("tool_input.command")).toBeTruthy();
  });

  it("shows a rule block with its rule and file, answered on the session page", () => {
    const block = { ...entry, kind: "rule", rule_id: "no-backend", category: "rule", severity: "", mode: "", path: "example-backend/src/auth.ts", outcome: "needs_answer" };
    renderWith(<FindingDetail findingId="f-open" entry={block} onDone={() => undefined} />, fakeCli({}));
    expect(screen.getAllByText("Waiting for you").length).toBeGreaterThan(0);
    fireEvent.click(screen.getByText("Technical details"));
    expect(screen.getByText("example-backend/src/auth.ts")).toBeTruthy();
    expect(screen.getAllByText("Waiting for you")).toHaveLength(3);
    expect(screen.getByText("Your rule stopped this action")).toBeTruthy();
    expect(screen.getByText(/in its chat on the Goal & rules tab/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "False alarm" })).toBeNull();
  });

  it("shows a CLI error", async () => {
    const cli = fakeCli({ "safety report S-3 real-attack curl to a paste site": fail("not_found", "no finding S-3 today") });
    renderWith(<FindingDetail findingId="S-3" onDone={() => undefined} />, cli);
    mark("Real problem", "curl to a paste site");
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    expect((await screen.findByRole("alert")).textContent).toContain("no finding S-3 today");
  });

  it("explains a schema mismatch and disables Save while sending", async () => {
    const cli = fakeCli({ "safety report S-3 false-alarm x": mismatch });
    const release = cli.hold("safety report S-3 false-alarm x");
    renderWith(<FindingDetail findingId="S-3" onDone={() => undefined} />, cli);
    mark("False alarm", "x");
    const save = screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
    fireEvent.click(save);
    await waitFor(() => expect(save.disabled).toBe(true));
    release();
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step.");
  });
});
