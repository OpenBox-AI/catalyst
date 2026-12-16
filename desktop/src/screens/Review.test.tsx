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
/** The metric card with this label. */
const metric = (label: string) => within(screen.getByText(label, { selector: '[data-slot="card"] > span' }).closest('[data-slot="card"]') as HTMLElement);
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
    const local = await screen.findByRole("region", { name: "Local alignment" });
    expect(within(local).getByText("2 blocked")).toBeTruthy();
    expect(within(local).getByText("1 warned")).toBeTruthy();
    expect(within(local).getByText("1 answered")).toBeTruthy();
    expect(within(local).getByText("1 retry passed")).toBeTruthy();
    expect(within(local).getByText("Outside area")).toBeTruthy();
    expect(within(local).getByText("Passed alignment on retry")).toBeTruthy();
    expect(within(local).getByText("Recovery time 1.25 s")).toBeTruthy();
    expect(local.querySelector(`time[datetime="${AS_OF}"]`)).toBeTruthy();
    expect(within(local).getByText("Some alignment history is missing for this period.")).toBeTruthy();
    expect(rowsIn(card("Blocked"))).toHaveLength(today.blocked.length);
  });

  it("counts the day in four figures, then lists each group as rows that open the finding", async () => {
    const onOpen = vi.fn();
    renderWith(<ReviewToday onOpen={onOpen} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    for (const name of ["Blocked", "Allowed by You", "Watched Today", "Acknowledged"]) {
      expect(await screen.findByRole("heading", { name })).toBeTruthy();
    }
    expect(metric("Allowed by you").getByText("1")).toBeTruthy();
    expect(metric("Watched").getByText("3")).toBeTruthy();
    // Each group's heading names its verdict, so only a row that differs carries a tag of its own.
    const waitingRule = Array.from(rowsIn(card("Blocked"))).find((row) => row.textContent?.includes("Needs Approval"));
    expect(waitingRule).toBeTruthy();
    expect(within(card("Blocked")).getAllByText("Rule block")).toHaveLength(2);
    fireEvent.click(within(card("Blocked")).getByText("Secret in tool call"));
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ finding_id: "5b9a5fbdf4e4cef7", outcome: "blocked" }));
  });

  it("names nothing internal and has no refresh bar; the scanner sits under Technical details", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    await screen.findByRole("heading", { name: "Blocked" });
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
    await screen.findByRole("heading", { name: "Watched Today" });
    fireEvent.click(within(card("Watched Today")).getByText("Context exfiltration"));
    const drawer = await screen.findByRole("dialog", { name: "Context exfiltration" });
    expect(within(drawer).getByText("Seen today").nextSibling?.textContent).toBe("2");
    expect(within(drawer).getByText("Watched, not blocked")).toBeTruthy();
    fireEvent.click(within(drawer).getByRole("button", { name: "Open Safety Checks" }));
    expect(onOpenSafety).toHaveBeenCalledOnce();
  });

  it("counts each section's total and pages Blocked and Allowed separately", async () => {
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
    await screen.findByRole("heading", { name: "Blocked" });
    expect(metric("Blocked").getByText("15")).toBeTruthy();
    expect(metric("Allowed by you").getByText("12")).toBeTruthy();
    const blocked = card("Blocked");
    expect(rowsIn(blocked)).toHaveLength(10);
    expect(rowsIn(card("Allowed by You"))).toHaveLength(10);
    expect(within(blocked).getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    fireEvent.click(within(within(blocked).getByRole("navigation", { name: "Pages" })).getByRole("button", { name: "2" }));
    await waitFor(() => expect(rowsIn(card("Blocked"))).toHaveLength(5));
    expect(within(card("Blocked")).getAllByText(/Action details saved/)).toHaveLength(5);
    expect(metric("Blocked").getByText("15")).toBeTruthy();
    expect(rowsIn(card("Allowed by You"))).toHaveLength(10);
    expect(cli.argsOf()).toEqual([todayArgs, `today --section blocked --page 2 --as-of ${AS_OF}`]);
    expect(within(card("Blocked")).getByRole("button", { name: "2" }).getAttribute("aria-current")).toBe("page");
    fireEvent.click(within(card("Blocked")).getByRole("button", { name: "Previous" }));
    await waitFor(() => expect(rowsIn(card("Blocked"))).toHaveLength(10));
    expect(cli.argsOf()).toHaveLength(2);
  });

  it("shows an acknowledgement's reason, and its rule key under Technical details", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: golden("today__busy.json.golden") }));
    await screen.findByRole("heading", { name: "Acknowledged" });
    const acknowledged = card("Acknowledged");
    expect(within(acknowledged).getByText("the generated client is rebuilt by make gen").closest("[data-user-content]")).toBeTruthy();
    fireEvent.click(within(acknowledged).getByText("Technical details"));
    expect(within(acknowledged).getByText("Rule key")).toBeTruthy();
    expect(within(acknowledged).getByText("no-backend")).toBeTruthy();
  });

  it("says when nothing was blocked today, and hides the empty groups", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: golden("today__cloud-empty.json.golden") }));
    expect(await screen.findByText("Nothing blocked today")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Blocked" })).toBeNull();
    expect(screen.queryByRole("heading", { name: "Allowed by You" })).toBeNull();
  });

  it("shows a CLI error", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: fail("failed", "no trace directory") }));
    expect((await screen.findByRole("alert")).textContent).toContain("no trace directory");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [todayArgs]: mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
  });
});

describe("ReviewWeek", () => {
  const ruleRow = (name: string) => screen.getAllByText(name)[0]!.closest('[data-slot="setting-row"]') as HTMLElement;

  it("shows effective alignment coverage, and each rule's blocks and reports on one row", async () => {
    const data = JSON.parse(fixture("review__week.json.golden"));
    const rules = data.rules.map((rule: Record<string, unknown>) => ({ ...rule, useful_block: 4 }));
    renderWith(<ReviewWeek since="30d" />, fakeCli({ [reviewArgs("30d")]: { lines: [doc({ ...data, rules, alignment })] } }));
    const local = await screen.findByRole("region", { name: "Local alignment" });
    expect(local.querySelector(`time[datetime="${alignment.since}"]`)).toBeTruthy();
    const row = ruleRow("Rule block");
    expect(row.textContent).toContain("4 marked helpful");
    expect(row.textContent).toMatch(/\d+ blocked/);
  });

  it("highlights noisy rules and applies the suggested change through config set", async () => {
    const cli = fakeCli({
      [reviewArgs("7d")]: golden("review__week.json.golden"),
      "config set": { lines: [ev("result", { ok: true, changes: [] })] },
    });
    renderWith(<ReviewWeek since="7d" />, cli);
    const row = (await screen.findByRole("button", { name: "Only watch this check" })).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(within(row).getByText("Noisy")).toBeTruthy();
    expect(within(row).getByText("1 allowed once · 3 allowed always")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Switch to Relaxed" })).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "Only watch this check" }));
    await waitFor(() => expect(cli.argsOf()).toContain("config set"));
    const set = cli.calls.find((c) => c.args.join(" ") === "config set");
    expect(JSON.parse(set?.stdin ?? "{}")).toEqual({ changes: { "safety.checks.secret_in_tool_call": "monitor" } });
    expect(await within(row).findByText("Applied")).toBeTruthy();
  });

  it("opens a rule from its row, and its suggested change does not also open it", async () => {
    const onOpen = vi.fn();
    renderWith(<ReviewWeek since="7d" onOpen={onOpen} />, fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden"), "config set": ok() }));
    const row = (await screen.findByRole("button", { name: "Only watch this check" })).closest('[data-slot="setting-row"]') as HTMLElement;
    fireEvent.click(row);
    expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ rule: "secret_in_tool_call/github_token", kind: "safety" }));
    onOpen.mockClear();
    fireEvent.click(within(row).getByRole("button", { name: "Only watch this check" }));
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("shows 10 rules a page and opens the next page at page 1's snapshot", async () => {
    const page2 = { ...manyReview, rules: manyReview.rules.slice(0, 5).map((r, i) => ({ ...r, rule: `dangerous_commands/later-${i}` })), page: pageInfo(15, 2) };
    const cli = fakeCli({ [reviewArgs("7d")]: golden("review__many.json.golden"), [`review --since 7d --page 2 --as-of ${AS_OF}`]: { lines: [doc(page2)] } });
    renderWith(<ReviewWeek since="7d" />, cli);
    await screen.findAllByText("Safety check");
    expect(document.querySelectorAll('[data-slot="setting-row"]')).toHaveLength(10);
    const pager = screen.getByRole("navigation", { name: "Pages" });
    expect(within(pager).getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    fireEvent.click(within(pager).getByRole("button", { name: "Next" }));
    await waitFor(() => expect(document.querySelectorAll('[data-slot="setting-row"]')).toHaveLength(5));
    expect(cli.argsOf()).toEqual([reviewArgs("7d"), `review --since 7d --page 2 --as-of ${AS_OF}`]);
  });

  it("explains an empty window", async () => {
    renderWith(<ReviewWeek since="30d" />, fakeCli({ [reviewArgs("30d")]: { lines: [doc({ window: "30 days", rules: [], page: pageInfo(0) })] } }));
    expect(await screen.findByText("No rule activity in the last 30 days")).toBeTruthy();
  });

  it("shows a refused change", async () => {
    const cli = fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden"), "config set": fail("read_only", "set by OPENBOX_SAFETY_PRESET") });
    renderWith(<ReviewWeek since="7d" />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Only watch this check" }));
    expect((await screen.findByRole("alert")).textContent).toContain("OPENBOX_SAFETY_PRESET");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewArgs("7d")]: mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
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

function mark(kind: "False alarm" | "Real attack" | "Prevented a mistake", reason: string) {
  fireEvent.click(screen.getByRole("button", { name: kind }));
  fireEvent.change(screen.getByLabelText("Reason"), { target: { value: reason } });
}

describe("ReviewWeek real attacks", () => {
  it("shows the real-attack reports per rule", async () => {
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [reviewArgs("7d")]: golden("review__week.json.golden") }));
    const row = (await screen.findByText(/1 reported as attack/)).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(within(row).getByText("Noisy")).toBeTruthy();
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
    fireEvent.click(screen.getByRole("button", { name: "Real attack" }));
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
    expect(screen.queryByRole("button", { name: "Real attack" })).toBeNull();
  });

  it("shows a held prompt as held, not allowed", () => {
    const held = { ...entry, rule_id: "secret_in_prompt/aws_key", tool: "", path: undefined, outcome: "held" };
    renderWith(<FindingDetail findingId="S-3" entry={held} onDone={() => undefined} />, fakeCli({}));
    expect(screen.getByText("Blocked")).toBeTruthy();
    expect(screen.queryByText("ALLOW")).toBeNull();
    expect(screen.getAllByText("Held before it was sent")).toHaveLength(2);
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
    expect(screen.getByText("Needs Approval")).toBeTruthy();
    fireEvent.click(screen.getByText("Technical details"));
    expect(screen.getByText("example-backend/src/auth.ts")).toBeTruthy();
    expect(screen.getAllByText("Blocked until you answer")).toHaveLength(2);
    expect(screen.getByText("Your rule stopped this action")).toBeTruthy();
    expect(screen.getByText(/on its Goal & Rules tab/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "False alarm" })).toBeNull();
  });

  it("shows a CLI error", async () => {
    const cli = fakeCli({ "safety report S-3 real-attack curl to a paste site": fail("not_found", "no finding S-3 today") });
    renderWith(<FindingDetail findingId="S-3" onDone={() => undefined} />, cli);
    mark("Real attack", "curl to a paste site");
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
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
  });
});
