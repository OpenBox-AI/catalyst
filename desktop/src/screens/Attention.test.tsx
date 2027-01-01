// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { AS_OF, STATUS, doc, ev, fail, fakeCli as harnessCli, fakeShell, inShell, pageInfo, renderWith } from "../testing/harness";
import Attention from "./Attention";
import { DRIFT_ALLOWED, decisionOutcome } from "../ui/sections";

/** An outcome as Decisions labels it: the shared wording, owned by sections. */
const outcomeLabel = (outcome: string) => decisionOutcome(outcome).label;

const AUTONOMOUS = "local_constraints.autonomous_judging";
const config = (value: boolean, extra: Record<string, unknown> = {}) => ({ values: [{ key: AUTONOMOUS, value, source: "default", read_only: false, ...extra }] });
/** Every screen also reads Let my agent decide's setting; a test's own routes come on top. */
const fakeCli = (routes: Parameters<typeof harnessCli>[0]) => harnessCli({ "config get": { lines: [doc(config(false))] }, ...routes });
/** The CLI calls a test is about: the setting and the other tab's count are background reads. */
const calls = (cli: ReturnType<typeof harnessCli>) => cli.argsOf().filter((args) => args !== "config get" && args !== "attention --state resolved --history");
const expandAll = () => fireEvent.click(screen.getByRole("button", { name: "Expand all" }));
const showResolved = () => fireEvent.click(screen.getByRole("tab", { name: /^Answered/ }));

const sessionRef = (n: number) => `sref1_${n.toString(16).padStart(64, "0")}`;
const item = (group: number, n: number) => ({
  id: `${sessionRef(group)}:Q-${n}`,
  question_id: `Q-${n}`,
  session_ref: sessionRef(group),
  provider: group % 2 === 0 ? "codex" : "claude-code",
  kind: n % 2 === 0 ? "exact" : "judged",
  target: `src/feature-${group}-${n}.ts`,
  summary: `Review change ${group}-${n}`,
  reason: "This action needs your decision.",
  asked_at: `2026-11-13T0${Math.min(group, 9)}:0${n}:00Z`,
  action: { type: "answer" as const, session_ref: sessionRef(group), question_id: `Q-${n}` },
});
const group = (n: number, itemCount = n === 1 ? 7 : 1) => ({
  session_ref: sessionRef(n),
  session_id: `session-${n}`,
  provider: n % 2 === 0 ? "codex" : "claude-code",
  project: `project-${n}`,
  project_root: `/work/project-${n}`,
  goal: `Ship feature ${n}`,
  kind: "judged",
  last_activity: `2026-11-13T0${Math.min(n, 9)}:00:00Z`,
  item_count: itemCount,
  remaining_items: Math.max(0, itemCount - 3),
  items: Array.from({ length: Math.min(3, itemCount) }, (_, index) => item(n, index + 1)),
  route: { type: "open_session" as const, session_ref: sessionRef(n) },
});
const attention = (groups = Array.from({ length: 5 }, (_, index) => group(index + 1))) => ({
  as_of: AS_OF,
  provider_counts: { "claude-code": 17, codex: 17 },
  total_groups: 24,
  total_items: 34,
  groups,
  page: pageInfo(24, 1, 5),
});
const sessionDetail = (n: number, questions: Record<string, unknown>[] = []) => ({
  session_id: `session-${n}`,
  session_ref: sessionRef(n),
  tool: n % 2 === 0 ? "codex" : "claude-code",
  project_root: `/work/project-${n}`,
  prompt_revision: 1,
  goal: { text: `Ship feature ${n}`, status: "active", revision: 1 },
  constraints: [],
  questions,
});

function AttentionHost() {
  const [shown, setShown] = useState(true);
  return (
    <>
      <button onClick={() => setShown((value) => !value)}>{shown ? "Leave Attention" : "Return to Attention"}</button>
      {shown && <Attention onOpen={vi.fn()} onReconcile={vi.fn()} />}
    </>
  );
}

/** Opens every decision's Details, where its bookkeeping lives. */
function openDetails() {
  for (const button of screen.queryAllByRole("button", { name: "Details" })) fireEvent.click(button);
}

describe("Attention", () => {
  it("keeps transfer review separate from the group's answerable decisions", async () => {
    const onOpen = vi.fn();
    const entry = { ...group(2), transfer_review: { status: "pending", expires_at: "2099-01-01T00:00:00Z" } };
    const cli = fakeCli({ attention: { lines: [doc(attention([entry]))] } });
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
    const review = await screen.findByRole("region", { name: "Transfer review" });
    expect(review.textContent).toContain("original test fixture");
    expect(review.textContent).toContain("A chat reply cannot approve");
    expect(within(review).queryByText(/approve once/i)).toBeNull();
    fireEvent.click(within(review).getByRole("button", { name: "Open Goal & rules" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(2), "session-2");
    expect(calls(cli)).toEqual(["attention"]);
  });

  it("shows a standalone transfer once without an ordinary answer action", async () => {
    const transfer = { ...item(2, 1), kind: "transfer", summary: "Review a pending transfer",
      action: { type: "open_session", session_ref: sessionRef(2) } };
    const entry = { ...group(2), kind: "transfer", items: [transfer],
      transfer_review: { status: "pending", expires_at: "2099-01-01T00:00:00Z" } };
    const response = { ...attention(), groups: [entry], total_items: 1, total_groups: 1 };
    const cli = fakeCli({ attention: { lines: [doc(response)] } });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await screen.findByRole("region", { name: "Transfer review" });
    expect(screen.queryByText(transfer.summary)).toBeNull();
    expect(screen.queryByRole("button", { name: /approve|deny|allow/i })).toBeNull();
    expect(calls(cli)).toEqual(["attention"]);
  });

  it("omits the empty project header and labels a session without a goal", async () => {
    const unknownProject = { ...group(2), project: "", project_root: "", goal: "" };
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(attention([unknownProject]))] } }));
    const card = await screen.findByRole("region", { name: "Codex chat" });
    expect(within(card).getByRole("button", { name: /Codex chat/ })).toBeTruthy();
    expect(within(card).getByRole("button", { name: /^Review change 2-1/ }).textContent).toContain("Codex · No goal recorded");
  });

  it("bounds 24 groups and 34 decisions to five groups with three previews", async () => {
    const onOpen = vi.fn();
    const cli = fakeCli({ "attention": { lines: [doc(attention())] } });
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);

    const toolbar = document.querySelector('[data-slot="toolbar"]') as HTMLElement;
    expect(within(toolbar).getByRole("heading", { name: "Decisions" })).toBeTruthy();
    expect(await screen.findAllByRole("region", { name: /project-/ })).toHaveLength(5);
    const first = screen.getByRole("region", { name: "project-1" });
    expect(within(first).getAllByText(/Review change 1-/)).toHaveLength(3);
    expect(within(first).getByRole("button", { name: "Show 4 more in this chat" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    expect(screen.queryByText(/Page 1 of 5/)).toBeNull();

    expect(calls(cli)).toEqual(["attention"]);
  });

  describe("Show more", () => {
    const FULL = `attention --session-ref ${sessionRef(1)}`;
    /** One chat's waiting decisions: the page's preview of three, or its full list. */
    const chat = (count: number, provider = "claude-code", from = 1) => {
      const items = Array.from({ length: count }, (_, i) => ({ ...item(1, from + i), provider }));
      const list = (shown: number) => {
        const groups = count === 0 ? [] : [{ ...group(1, count), provider, items: items.slice(0, shown), remaining_items: count - Math.min(shown, count) }];
        return { lines: [doc({ ...attention(groups), provider_counts: { [provider]: count }, total_groups: groups.length, total_items: count, page: pageInfo(groups.length, 1, 5) })] };
      };
      return { preview: list(3), full: list(count) };
    };
    const more = (n: number) => screen.findByRole("button", { name: `Show ${n} more in this chat` });
    const rows = () => [...document.querySelectorAll<HTMLElement>("[data-decision-id]")].map((node) => node.dataset.decisionId!.split(":")[1]);

    it.each(["claude-code", "codex", "muse"])("shows the rest of a %s chat in place, moves focus to the first new one and says so", async (provider) => {
      const onOpen = vi.fn();
      const { preview, full } = chat(5, provider);
      const cli = fakeCli({ attention: preview, [FULL]: full });
      renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(2));
      await waitFor(() => expect(rows()).toEqual(["Q-1", "Q-2", "Q-3", "Q-4", "Q-5"]));
      await waitFor(() => expect((document.activeElement as HTMLElement).dataset.decisionId).toBe(`${sessionRef(1)}:Q-4`));
      await waitFor(() => expect(screen.getByRole("status", { name: "More decisions" }).textContent).toBe("2 more decisions shown."));
      expect(screen.queryByRole("button", { name: /more in this chat/ })).toBeNull();
      expect(screen.getByRole("button", { name: /project-1/ }).textContent).toContain("5 waiting");
      expect(onOpen).not.toHaveBeenCalled();
      expect(calls(cli)).toEqual(["attention", FULL]);
    });

    it("answers one past the preview, keeping the others open and the counts right", async () => {
      const before = chat(5);
      const after = chat(4);
      const answerArgs = `session answer --session-ref ${sessionRef(1)} Q-5 stop`;
      const cli = fakeCli({
        attention: [before.preview, after.preview], [FULL]: [before.full, after.full],
        [answerArgs]: { lines: [ev("result", { ok: true })] },
        "status --summary": { lines: [doc(STATUS)] },
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, [1, 2, 3, 4].map((n) => item(1, n))))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(2));
      await waitFor(() => expect(rows()).toHaveLength(5));
      fireEvent.click(screen.getByRole("button", { name: /^Review change 1-5/ }));
      fireEvent.click(screen.getByRole("button", { name: "Keep blocked: Review change 1-5" }));
      await waitFor(() => expect(rows()).toEqual(["Q-1", "Q-2", "Q-3", "Q-4"]));
      expect(calls(cli)).toContain(answerArgs);
      expect(screen.getByRole("button", { name: /project-1/ }).textContent).toContain("4 waiting");
      expect(screen.getByRole("tab", { name: "Waiting · 4" })).toBeTruthy();
      expect(screen.queryByRole("region", { name: /^Updating/ })).toBeNull();
    });

    it("says when the rest couldn’t be loaded, and loads it on Try again", async () => {
      const { preview, full } = chat(4);
      const cli = fakeCli({ attention: preview, [FULL]: [fail("failed", "index is busy"), full] });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(1));
      expect(await screen.findByText("Couldn’t load the other decisions")).toBeTruthy();
      expect(rows()).toEqual(["Q-1", "Q-2", "Q-3"]);
      fireEvent.click(screen.getByRole("button", { name: "Try again" }));
      await waitFor(() => expect(rows()).toEqual(["Q-1", "Q-2", "Q-3", "Q-4"]));
      expect(screen.queryByText("Couldn’t load the other decisions")).toBeNull();
      await waitFor(() => expect((document.activeElement as HTMLElement).dataset.decisionId).toBe(`${sessionRef(1)}:Q-4`));
    });

    it("clears an answered decision although the rest never loaded", async () => {
      const cli = fakeCli({
        attention: [chat(4).preview, chat(3, "claude-code", 2).preview], [FULL]: fail("bad_flag", "unknown flag: --session-ref"),
        [`session answer --session-ref ${sessionRef(1)} Q-1 stop`]: { lines: [ev("result", { ok: true })] },
        "status --summary": { lines: [doc(STATUS)] },
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, [2, 3, 4].map((n) => item(1, n))))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(1));
      await screen.findByText("Couldn’t load the other decisions");
      fireEvent.click(screen.getByRole("button", { name: "Keep blocked: Review change 1-1" }));
      await waitFor(() => expect(rows()).toEqual(["Q-2", "Q-3", "Q-4"]));
      await waitFor(() => expect(screen.queryByRole("region", { name: /^Updating/ })).toBeNull());
    });

    it("does not bring an answered decision back from a list it could not read again", async () => {
      const cli = fakeCli({
        attention: [chat(5).preview, chat(5).preview, chat(4, "claude-code", 2).preview], [FULL]: [chat(5).full, fail("failed", "index is busy")],
        [`session answer --session-ref ${sessionRef(1)} Q-1 stop`]: { lines: [ev("result", { ok: true })] },
        "status --summary": { lines: [doc(STATUS)] },
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, [2, 3, 4, 5].map((n) => item(1, n))))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(2));
      await waitFor(() => expect(rows()).toHaveLength(5));
      fireEvent.focus(window);
      await screen.findByText("Couldn’t refresh this chat’s decisions");
      fireEvent.click(screen.getByRole("button", { name: "Keep blocked: Review change 1-1" }));
      await waitFor(() => expect(rows()).toEqual(["Q-2", "Q-3", "Q-4", "Q-5"]));
      await waitFor(() => expect(screen.queryByRole("region", { name: /^Updating/ })).toBeNull());
      expect(rows()).toEqual(["Q-2", "Q-3", "Q-4", "Q-5"]);
    });

    it("clears a saved drift answer although the rest never loaded", async () => {
      const left = [item(1, 2), item(1, 3), item(1, 4)];
      const drift = driftItem(1, REVIEW_ID);
      const cli = fakeCli({
        attention: [{ lines: [doc(driftDoc([{ ...driftGroup(1, [drift, item(1, 2), item(1, 3)]), item_count: 4, remaining_items: 1 }]))] }, { lines: [doc(driftDoc([driftGroup(1, left)]))] }],
        [FULL]: fail("bad_flag", "unknown flag: --session-ref"),
        [`session drift allow-once --session-ref ${sessionRef(1)} --goal-revision 3 ${REVIEW_ID}`]: ok,
        "status --summary": { lines: [doc(STATUS)] },
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, left))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(1));
      await screen.findByText("Couldn’t load the other decisions");
      fireEvent.click(screen.getByRole("button", { name: /^Allow one retry/ }));
      await waitFor(() => expect(rows()).toEqual(["Q-2", "Q-3", "Q-4"]));
      await waitFor(() => expect(screen.queryByRole("region", { name: /^Updating/ })).toBeNull());
    });

    it("removes a decision answered elsewhere from a list it could not read again", async () => {
      const cli = fakeCli({
        attention: [chat(5).preview, chat(5).preview, chat(4, "claude-code", 2).preview], [FULL]: [chat(5).full, fail("failed", "index is busy")],
        [`session answer --session-ref ${sessionRef(1)} Q-1 stop`]: fail("already_resolved", "already answered"),
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, [2, 3, 4, 5].map((n) => item(1, n))))] },
        "attention --state resolved --history": { lines: [doc(attention([]))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(2));
      await waitFor(() => expect(rows()).toHaveLength(5));
      fireEvent.focus(window);
      await screen.findByText("Couldn’t refresh this chat’s decisions");
      fireEvent.click(screen.getByRole("button", { name: "Keep blocked: Review change 1-1" }));
      await waitFor(() => expect(rows()).toEqual(["Q-2", "Q-3", "Q-4", "Q-5"]));
    });

    it("does not call a drift pause resolved when the chat’s full list can’t be read", async () => {
      const groups = (items: Record<string, unknown>[]) => ({ lines: [doc(driftDoc([{ ...driftGroup(1, items), item_count: 4, remaining_items: 1 }]))] });
      const drift = driftItem(1, REVIEW_ID);
      const cli = fakeCli({
        attention: [groups([drift, item(1, 2), item(1, 3)]), groups([item(1, 2), item(1, 3), item(1, 4)])],
        [FULL]: fail("failed", "index is busy"),
        [`session drift allow-once --session-ref ${sessionRef(1)} --goal-revision 3 ${REVIEW_ID}`]: fail("failed", "locked"),
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, [2, 3, 4].map((n) => item(1, n))))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(1));
      await screen.findByText("Couldn’t load the other decisions");
      fireEvent.click(screen.getByRole("button", { name: /^Allow one retry/ }));
      await waitFor(() => expect(calls(cli).filter((args) => args.startsWith("session show"))).toHaveLength(1));
      expect(await screen.findByText(/Couldn’t confirm/)).toBeTruthy();
      expect(screen.queryByText(/Resolved elsewhere|No longer waiting/)).toBeNull();
    });

    it("keeps the rest and a typed note, but takes no answer, while they can’t be read again", async () => {
      const { preview, full } = chat(5);
      const cli = fakeCli({ attention: [preview, chat(4).preview], [FULL]: [full, fail("failed", "index is busy"), chat(4).full] });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(2));
      await waitFor(() => expect(rows()).toHaveLength(5));
      fireEvent.click(screen.getByRole("button", { name: /^Review change 1-4/ }));
      const note = () => within(screen.getByRole("group", { name: "Review change 1-4" })).getByRole<HTMLInputElement>("textbox");
      const keep = (n: number) => screen.getByRole<HTMLButtonElement>("button", { name: `Keep blocked: Review change 1-${n}` });
      fireEvent.change(note(), { target: { value: "Out of scope" } });
      fireEvent.focus(window);
      expect(await screen.findByText("Couldn’t refresh this chat’s decisions")).toBeTruthy();
      expect(note().value).toBe("Out of scope");
      expect(keep(4).disabled).toBe(true);
      expect(keep(1).disabled).toBe(false);
      expect(screen.getByRole("button", { name: /project-1/ }).textContent).toContain("4 waiting");
      fireEvent.click(screen.getByRole("button", { name: "Try again" }));
      await waitFor(() => expect(rows()).toHaveLength(4));
      expect(note().value).toBe("Out of scope");
      expect(keep(4).disabled).toBe(false);
      expect(screen.queryByText("Couldn’t refresh this chat’s decisions")).toBeNull();
    });

    it("keeps an unanswered one waiting when its answer is refused", async () => {
      const { preview, full } = chat(4);
      const answerArgs = `session answer --session-ref ${sessionRef(1)} Q-4 continue`;
      const cli = fakeCli({
        attention: preview, [FULL]: full, [answerArgs]: fail("failed", "locked"),
        [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1, [1, 2, 3, 4].map((n) => item(1, n))))] },
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      fireEvent.click(await more(1));
      await waitFor(() => expect(rows()).toHaveLength(4));
      fireEvent.click(screen.getByRole("button", { name: /^Review change 1-4/ }));
      const allow = screen.getByRole<HTMLButtonElement>("button", { name: /^Allow .*Review change 1-4/ });
      fireEvent.click(allow);
      await waitFor(() => expect(calls(cli).filter((args) => args === FULL)).toHaveLength(2));
      await waitFor(() => expect(screen.getByRole<HTMLButtonElement>("button", { name: /^Allow .*Review change 1-4/ }).disabled).toBe(false));
      expect(rows()).toHaveLength(4);
      expect(screen.queryByText(/Already resolved/)).toBeNull();
    });
  });

  it("groups each decision under its project, names the agent and goal, opens its session, and keeps Keep blocked as the default answer", async () => {
    const onOpen = vi.fn();
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(attention([group(2)]))] } }));
    const card = await screen.findByRole("region", { name: "project-2" });
    expect(within(card).getByRole("button", { name: /^project-2/ }).textContent).toContain("1 waiting");
    // The goal and the action are the developer's own words.
    const goal = within(card).getByText("Ship feature 2");
    expect(goal.closest("[data-user-content]")).toBeTruthy();
    expect(goal.parentElement?.textContent).toBe("Codex · Ship feature 2");
    expect(within(card).getByText("src/feature-2-1.ts").closest("[data-user-content]")).toBeTruthy();
    expect(within(card).getByText("Waiting")).toBeTruthy();
    fireEvent.click(within(card).getByRole("button", { name: "Open chat" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(2), "session-2");
    const allow = within(card).getByRole("button", { name: "Allow one retry: Review change 2-1" });
    const keep = within(card).getByRole("button", { name: "Keep blocked: Review change 2-1" });
    expect(keep.getAttribute("data-variant")).toBe("default");
    expect(allow.getAttribute("data-variant")).toBe("outline");
    expect(allow.compareDocumentPosition(keep) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("uses global provider counts while fetching only the selected provider", async () => {
    const cli = fakeCli({
      "attention": { lines: [doc(attention())] },
      "attention --provider codex": { lines: [doc({ ...attention([group(2), group(4)]), total_groups: 12, page: pageInfo(12, 1, 5) })] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await screen.findByText("project-1");
    const agent = screen.getByRole("radiogroup", { name: "Agent" });
    expect(within(agent).getAllByRole("radio").map((option) => option.textContent)).toEqual(["All", "Claude Code", "Codex"]);
    expect(within(agent).getByRole("radio", { name: "All" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(within(agent).getByRole("radio", { name: "Codex" }));
    await waitFor(() => expect(screen.queryByText("project-1")).toBeNull());
    expect(within(screen.getByRole("radiogroup", { name: "Agent" })).getByRole("radio", { name: "Codex" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("project-2")).toBeTruthy();
    expect(cli.argsOf()).toContain("attention --provider codex");
  });

  it("shows the agent pop-up only when decisions span more than one agent", async () => {
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc({ ...attention([group(2)]), provider_counts: { codex: 1 } })] } }));
    await screen.findByText("project-2");
    expect(screen.queryByRole("radiogroup", { name: "Agent" })).toBeNull();
  });

  it("resets a later live page to page 1 when the app returns to the foreground", async () => {
    const first = attention();
    const fourth = { ...attention([group(20)]), page: pageInfo(24, 4, 5) };
    const third = { ...attention([group(15)]), page: pageInfo(24, 3, 5) };
    const refreshed = { ...attention([group(6)]), total_groups: 24 };
    const cli = fakeCli({
      "attention": [{ lines: [doc(first)] }, { lines: [doc(refreshed)] }],
      [`attention --page 3 --as-of ${AS_OF}`]: { lines: [doc(third)] },
      [`attention --page 4 --as-of ${AS_OF}`]: { lines: [doc(fourth)] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await screen.findByText("project-1");
    fireEvent.click(screen.getByRole("button", { name: "3" }));
    expect(await screen.findByText("project-15")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "4" }));
    expect(await screen.findByText("project-20")).toBeTruthy();
    window.dispatchEvent(new Event("focus"));
    expect(await screen.findByText("project-6")).toBeTruthy();
    expect(screen.getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
  });

  it("keeps an answered item until refresh confirms removal", async () => {
    const one = attention([group(2)]);
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const reconcile = vi.fn();
    const cli = fakeCli({
      "attention": [{ lines: [doc(one)] }, { lines: [doc(empty)] }],
      [`session answer --session-ref ${sessionRef(2)} Q-1 continue`]: { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true })] },
      "status --summary": { lines: [doc(STATUS)] },
      [`session show --session-ref ${sessionRef(2)}`]: { lines: [doc({ session_id: "session-2", session_ref: sessionRef(2), tool: "codex", project_root: "/work/project-2", prompt_revision: 1, goal: { text: "Ship feature 2", status: "active", revision: 1 }, constraints: [], questions: [] })] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={reconcile} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Allow one retry: Review change 2-1" }));
    await waitFor(() => expect(screen.queryByText("Review change 2-1")).toBeNull());
    expect(reconcile).toHaveBeenCalledWith(sessionRef(2));
    expect(screen.getByText("Nothing needs your decision")).toBeTruthy();
    // Allow one retry changes no rule, and says how to carry on.
    expect(screen.getByText(/^Allowed once\. No rule changed\. Go back to .+ and tell it to continue\. If it tries this again later, Catalyst will ask you again\.$/)).toBeTruthy();
  });

  it("says what Keep blocked did, once it is saved", async () => {
    const one = { ...attention([group(2)]), total_groups: 1, total_items: 1 };
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const cli = fakeCli({
      "attention": [{ lines: [doc(one)] }, { lines: [doc(empty)] }],
      [`session answer --session-ref ${sessionRef(2)} Q-1 stop`]: { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true })] },
      "status --summary": { lines: [doc(STATUS)] },
      [`session show --session-ref ${sessionRef(2)}`]: { lines: [doc({ session_id: "session-2", session_ref: sessionRef(2), tool: "codex", project_root: "/work/project-2", prompt_revision: 1, goal: { text: "Ship feature 2", status: "active", revision: 1 }, constraints: [], questions: [] })] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Keep blocked: Review change 2-1" }));
    expect(await screen.findByText(/^Kept blocked\. .+ was told not to do this\.$/)).toBeTruthy();
  });

  it("leads a waiting card with the request and why it stopped, and keeps the bookkeeping under Details", async () => {
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(attention([group(2)]))] } }));
    const card = await screen.findByRole("group", { name: "Review change 2-1" });
    expect(within(card).getByText(/can carry on with other work/)).toBeTruthy();
    expect(within(card).queryByText(/matches the code in your agent’s chat/)).toBeNull();
    expect(within(card).queryByText("Did it run?")).toBeNull();
    fireEvent.click(within(card).getByRole("button", { name: "Details" }));
    expect(within(card).getByText(/matches the code in your agent’s chat/)).toBeTruthy();
    expect(within(card).getByText("Did it run?")).toBeTruthy();
    // The safe answer is the primary one.
    expect(within(card).getByRole("button", { name: "Keep blocked: Review change 2-1" }).getAttribute("data-variant")).toBe("default");
    expect(within(card).getByRole("button", { name: "Allow one retry: Review change 2-1" }).getAttribute("data-variant")).not.toBe("default");
  });

  it("preserves context and shows a recoverable error when answering fails", async () => {
    const cli = fakeCli({
      "attention": { lines: [doc(attention([group(2)]))] },
      [`session answer --session-ref ${sessionRef(2)} Q-1 stop`]: fail("write_failed", "The session could not be updated"),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Keep blocked: Review change 2-1" }));
    expect((await screen.findByRole("alert")).textContent).toContain("could not be updated");
    expect(screen.getByText("Review change 2-1")).toBeTruthy();
  });

  it("offers both answers at once, with no reason to type", async () => {
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(attention([group(2)]))] } }));
    expect((await screen.findByRole<HTMLButtonElement>("button", { name: /Allow one retry/ })).disabled).toBe(false);
    expect(screen.getByRole<HTMLButtonElement>("button", { name: /Keep blocked/ }).disabled).toBe(false);
    // A note is optional and saved with the answer.
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: "Note (optional)" }).required).toBe(false);
  });

  it("reconciles an older choice on a request resolved elsewhere: says who, clears it once and focuses the next", async () => {
    const both = attention([group(2), group(4)]);
    const after = { ...attention([group(4)]), total_groups: 1, total_items: 1 };
    const resolvedItem = { ...item(2, 1), actor: "human", outcome: "decline", resolved_at: "2026-11-13T10:43:00Z", action: { type: "open_session", session_ref: sessionRef(2) } };
    const history = { ...attention([]), groups: [{ ...group(2), items: [resolvedItem] }], history_snapshot: "snap" };
    const answerArgs = `session answer --session-ref ${sessionRef(2)} Q-1 continue`;
    const reconcile = vi.fn();
    const cli = fakeCli({
      "attention": [{ lines: [doc(both)] }, { lines: [doc(after)] }],
      [answerArgs]: fail("failed", "Q-1 was already answered: stop"),
      [`session show --session-ref ${sessionRef(2)}`]: { lines: [doc(sessionDetail(2))] },
      "attention --state resolved --history": { lines: [doc(history)] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={reconcile} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Allow one retry: Review change 2-1" }));
    const notice = await screen.findByText(/^Already resolved by Developer at .+: Kept blocked\. Your choice wasn’t applied\.$/);
    expect(notice).toBeTruthy();
    await waitFor(() => expect(screen.queryByText("Review change 2-1")).toBeNull());
    await waitFor(() => expect((document.activeElement as HTMLElement | null)?.dataset.decisionId).toBe(`${sessionRef(4)}:Q-1`));
    expect(screen.queryByRole("alert")).toBeNull();
    expect(reconcile).toHaveBeenCalledWith(sessionRef(2));
    // One reread of the waiting list (which the sidebar badge shares), and the answer is never replayed.
    expect(cli.argsOf().filter((args) => args === "attention").length).toBe(2);
    expect(cli.argsOf().filter((args) => args === answerArgs).length).toBe(1);
  });

  describe("focus after an answer", () => {
    const key = (n: number) => `${sessionRef(n)}:Q-1`;
    const focused = () => (document.activeElement as HTMLElement | null)?.dataset.decisionId;
    const press = (button: HTMLElement) => { button.focus(); fireEvent.click(button); };
    const lists = (...left: number[][]) => left.map((ns) => ({ lines: [doc({ ...attention(ns.map((n) => group(n))), total_groups: ns.length, total_items: ns.length, page: pageInfo(ns.length, 1, 5) })] }));
    const show = (answers: string[], ...left: number[][]) => {
      const cli = fakeCli({
        "attention": lists(...left),
        "status --summary": { lines: [doc(STATUS)] },
        ...Object.fromEntries(left[0]!.map((n) => [`session show --session-ref ${sessionRef(n)}`, { lines: [doc(sessionDetail(n))] }])),
        ...Object.fromEntries(answers.map((args) => [`session answer --session-ref ${args}`, { lines: [ev("result", { ok: true })] }])),
      });
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
      return cli;
    };

    // Codex, then Claude Code.
    it.each([[2, "Allow one retry", "continue"], [3, "Keep blocked", "stop"]] as const)("moves to the next request itself after %s: %s", async (n, answer, verdict) => {
      show([`${sessionRef(n)} Q-1 ${verdict}`], [n, 4], [4]);
      press(await screen.findByRole("button", { name: `${answer}: Review change ${n}-1` }));
      await waitFor(() => expect(focused()).toBe(key(4)));
      expect(document.activeElement?.getAttribute("aria-expanded")).not.toBeNull();
      expect(await screen.findByText(verdict === "stop" ? /^Kept blocked\./ : /^Allowed once\./)).toBeTruthy();
    });

    it("moves to the result message after the last request", async () => {
      show([`${sessionRef(2)} Q-1 stop`], [2], []);
      press(await screen.findByRole("button", { name: "Keep blocked: Review change 2-1" }));
      await waitFor(() => expect(document.activeElement?.textContent).toContain("Kept blocked. Codex was told not to do this."));
      expect(document.activeElement?.getAttribute("role")).toBe("status");
    });

    it("stays where the person moved it meanwhile, and does not come to someone who was elsewhere", async () => {
      const cli = show([`${sessionRef(2)} Q-1 stop`, `${sessionRef(4)} Q-1 stop`], [2, 4, 6], [4, 6], [6]);
      const release = cli.hold(`session answer --session-ref ${sessionRef(2)} Q-1 stop`);
      press(await screen.findByRole("button", { name: "Keep blocked: Review change 2-1" }));
      const tab = screen.getByRole("tab", { name: /^Waiting/ });
      tab.focus();
      release();
      await waitFor(() => expect(screen.queryByText("Review change 2-1")).toBeNull());
      await screen.findByText(/^Kept blocked\./);
      expect(document.activeElement).toBe(tab);
      tab.blur();
      fireEvent.click(await screen.findByRole("button", { name: "Keep blocked: Review change 4-1" }));
      await waitFor(() => expect(screen.queryByText("Review change 4-1")).toBeNull());
      expect(document.activeElement).toBe(document.body);
    });
  });

  it("says where and when an answer was given from the CLI's already_resolved error, when the history has no actor", async () => {
    const both = attention([group(2), group(4)]);
    const after = { ...attention([group(4)]), total_groups: 1, total_items: 1 };
    const history = { ...attention([]), groups: [], history_snapshot: "snap" };
    const answerArgs = `session answer --session-ref ${sessionRef(2)} Q-1 continue`;
    const cli = fakeCli({
      "attention": [{ lines: [doc(both)] }, { lines: [doc(after)] }],
      [answerArgs]: { lines: [ev("error", { code: "already_resolved", message: "Q-1 was already answered: stop", id: "Q-1", answer: "stop", answered_at: "2026-11-13T10:43:00Z", answered_via: "agent_chat" })], code: 1 },
      [`session show --session-ref ${sessionRef(2)}`]: { lines: [doc(sessionDetail(2))] },
      "attention --state resolved --history": { lines: [doc(history)] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Allow one retry: Review change 2-1" }));
    expect(await screen.findByText(/^Already resolved in the agent’s chat at .+\. Your choice wasn’t applied\.$/)).toBeTruthy();
    expect(cli.argsOf().filter((args) => args === answerArgs).length).toBe(1);
  });

  it("offers only Check again after a lost reply until the current status is read, and never resends", async () => {
    const one = attention([group(2)]);
    const answerArgs = `session answer --session-ref ${sessionRef(2)} Q-1 stop`;
    const cli = fakeCli({
      // The waiting list re-read after the lost reply fails too, so nothing confirms the request.
      "attention": [{ lines: [doc(one)] }, fail("read_failed", "Decisions refresh failed"), { lines: [doc(one)] }],
      [answerArgs]: { lines: [], code: 1, stderr: "signal: killed" },
      [`session show --session-ref ${sessionRef(2)}`]: [
        fail("read_failed", "Session refresh failed"),
        { lines: [doc(sessionDetail(2, [group(2).items[0]!]))] },
      ],
    });
    const release = cli.hold(answerArgs);
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    const keep = await screen.findByRole<HTMLButtonElement>("button", { name: "Keep blocked: Review change 2-1" });
    fireEvent.click(keep);
    await waitFor(() => expect(keep.disabled).toBe(true));
    fireEvent.click(keep);
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Allow one retry: Review change 2-1" }).disabled).toBe(true);
    release();
    expect(await screen.findByRole("button", { name: "Check again" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Keep blocked: Review change 2-1" })).toBeNull();
    expect((await screen.findAllByRole("alert")).map((node) => node.textContent).join(" ")).toContain("Check again before choosing");
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    expect(await screen.findByRole("button", { name: "Keep blocked: Review change 2-1" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(cli.argsOf().filter((args) => args === answerArgs).length).toBe(1);
  });

  it("requires a valid reason for both answers when the helper requests one", async () => {
    const waiting = group(2);
    const question = waiting.items[0]!;
    Object.assign(question.action, { reason_required: true });
    const cli = fakeCli({
      "attention": { lines: [doc(attention([waiting]))] },
      [`session answer --session-ref ${sessionRef(2)} --reason=Wrong checkout Q-1 stop`]: fail("write_failed", "The session could not be updated"),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    const input = await screen.findByRole<HTMLInputElement>("textbox", { name: "Reason (your organization requires one)" });
    const allow = screen.getByRole<HTMLButtonElement>("button", { name: /Allow one retry/ });
    const keep = screen.getByRole<HTMLButtonElement>("button", { name: /Keep blocked/ });

    for (const text of [" ", "é".repeat(161), "wrong\tcheckout"]) {
      fireEvent.change(input, { target: { value: text } });
      expect(allow.disabled).toBe(true);
      expect(keep.disabled).toBe(true);
    }
    expect(calls(cli)).toEqual(["attention"]);

    fireEvent.change(input, { target: { value: "  Wrong checkout  " } });
    expect(allow.disabled).toBe(false);
    expect(keep.disabled).toBe(false);
    fireEvent.click(keep);
    expect((await screen.findByRole("alert")).textContent).toContain("could not be updated");
    expect(cli.argsOf()).toContain(`session answer --session-ref ${sessionRef(2)} --reason=Wrong checkout Q-1 stop`);
    expect(input.value).toBe("  Wrong checkout  ");
  });

  it("keeps a successful answer stale and retries reads without repeating the mutation", async () => {
    const one = attention([group(2)]);
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const cli = fakeCli({
      "attention": [{ lines: [doc(one)] }, { lines: [doc(empty)] }],
      [`session answer --session-ref ${sessionRef(2)} Q-1 continue`]: { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true })] },
      "status --summary": { lines: [doc(STATUS)] },
      [`session show --session-ref ${sessionRef(2)}`]: fail("read_failed", "Session refresh failed"),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    const continueButton = await screen.findByRole("button", { name: "Allow one retry: Review change 2-1" }) as HTMLButtonElement;
    fireEvent.click(continueButton);
    expect(await screen.findByText("Answer saved. This chat will update in a moment.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Allow one retry: Review change 2-1" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Refresh again" }));
    await waitFor(() => expect(cli.argsOf().filter((args) => args.includes("session answer")).length).toBe(1));
  });

  it("preserves incomplete reconciliation across navigation", async () => {
    const one = attention([group(2)]);
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const cli = fakeCli({
      "attention": [{ lines: [doc(one)] }, { lines: [doc(empty)] }, { lines: [doc(empty)] }],
      [`session answer --session-ref ${sessionRef(2)} Q-1 continue`]: { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true })] },
      "status --summary": { lines: [doc(STATUS)] },
      [`session show --session-ref ${sessionRef(2)}`]: fail("read_failed", "Session refresh failed"),
    });
    renderWith(<AttentionHost />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Allow one retry: Review change 2-1" }));
    expect(await screen.findByText("Answer saved. This chat will update in a moment.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Leave Attention" }));
    fireEvent.click(screen.getByRole("button", { name: "Return to Attention" }));
    expect(await screen.findByText("Review change 2-1")).toBeTruthy();
    expect(screen.getByText("Answer saved. This chat will update in a moment.")).toBeTruthy();
  });

  it("does not treat first-page absence as resolved while session detail still has the question", async () => {
    const originalGroup = group(2);
    const originalItem = originalGroup.items[0] as Record<string, unknown>;
    const one = attention([originalGroup]);
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const cli = fakeCli({
      "attention": [{ lines: [doc(one)] }, { lines: [doc(empty)] }, { lines: [doc(empty)] }],
      [`session answer --session-ref ${sessionRef(2)} Q-1 continue`]: { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true })] },
      "status --summary": { lines: [doc(STATUS)] },
      [`session show --session-ref ${sessionRef(2)}`]: [
        { lines: [doc(sessionDetail(2, [originalItem]))] },
        { lines: [doc(sessionDetail(2))] },
      ],
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Allow one retry: Review change 2-1" }));
    expect(await screen.findByText("Answer saved. This chat will update in a moment.")).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Refresh again" }));
    await waitFor(() => expect(screen.queryByText("Review change 2-1")).toBeNull());
    expect(screen.getByText("Nothing needs your decision")).toBeTruthy();
    expect(cli.argsOf().filter((args) => args.includes("session answer")).length).toBe(1);
  });
});

const REVIEW_ID = "D-1234567890ABCDEF";
/** A goal-drift pause as the CLI lists it: a drift review (D-) this Mac can allow once, or a goal ask (Q-). */
const driftItem = (n: number, id: string, extra: Record<string, unknown> = {}) => ({
  id: `${sessionRef(n)}:${id}`,
  question_id: id,
  session_ref: sessionRef(n),
  provider: "claude-code",
  kind: "drift",
  target: `billing/invoice-${id}.go`,
  paths: [`billing/invoice-${id}.go`],
  summary: "Goal drift",
  reason: `Include billing/invoice-${id}.go in the login task?`,
  asked_at: "2026-11-22T03:00:00Z",
  action: id.startsWith("D-")
    ? { type: "allow_drift_once" as const, session_ref: sessionRef(n), question_id: id, goal_revision: 3 }
    : { type: "open_session" as const, session_ref: sessionRef(n) },
  ...extra,
});
const driftGroup = (n: number, items: Record<string, unknown>[]) => ({
  ...group(n, items.length),
  provider: "claude-code",
  kind: "drift",
  items,
  remaining_items: 0,
});
const driftDoc = (groups: Record<string, unknown>[]) => ({
  ...attention(groups as ReturnType<typeof group>[]),
  provider_counts: { "claude-code": groups.length },
  total_groups: groups.length,
  total_items: groups.reduce((sum, g) => sum + (g.items as unknown[]).length, 0),
  page: pageInfo(groups.length, 1, 5),
});
const ok = { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true })] };

it.each([
  ["Return for correction", "return-handoff"],
  ["Allow this handover once", "authorize-handoff"],
])("binds %s to the displayed handoff", async (label, verb) => {
  const binding = "b".repeat(64);
  const review = {
    ...item(1, 1), kind: "handoff", question_id: binding, summary: "Review unresolved rules before handoff",
    action: { type: "review_handoff", session_ref: sessionRef(1), question_id: binding },
  };
  const command = ["session", verb, sessionRef(1), binding].join(" ");
  const cli = fakeCli({ attention: { lines: [doc(driftDoc([driftGroup(1, [review])]))] }, [command]: ok });
  renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
  fireEvent.click(await screen.findByRole("button", { name: label }));
  await waitFor(() => expect(cli.argsOf()).toContain(command));
});
function handoffGroup(n: number, binding: string, provider = "claude-code") {
  const session_ref = sessionRef(n);
  const handoff = {
    ...item(n, 1), provider, id: `${session_ref}:handoff:${binding}`, kind: "handoff", question_id: binding,
    summary: "Review unresolved rules before handoff",
    action: binding === "unverified" ? { type: "open_session", session_ref }
      : { type: "review_handoff", session_ref, question_id: binding },
  };
  return { ...group(n, 1), provider, kind: "handoff", items: [handoff] };
}

function handoffPage(binding = "unverified", provider = "claude-code") {
  return { lines: [doc(driftDoc([handoffGroup(1, binding, provider)]))] };
}

describe("handoff recovery", () => {
  const retry = `session review-handoff ${sessionRef(1)}`;
  const sendBack = `session return-handoff ${sessionRef(1)} unverified`;
  const show = `session show --session-ref ${sessionRef(1)}`;
  const empty = { lines: [doc(driftDoc([]))] };
  const reviewed = (pending_handoff?: string, tool = "claude-code") => ({
    lines: [doc({ event: "result", ok: true, session: { ...sessionDetail(1), tool, pending_handoff } })],
  });

  it.each(["claude-code", "codex", "muse"])("rechecks an existing %s request before dismissing only the updated handover", async (provider) => {
    const old = "a".repeat(64);
    const fresh = "b".repeat(64);
    const recheck = `session recheck-handoff ${sessionRef(1)} ${old}`;
    const dismiss = `session dismiss-handoff ${sessionRef(1)} ${fresh}`;
    const cli = fakeCli({
      attention: [handoffPage(old, provider), handoffPage(fresh, provider), empty],
      [recheck]: reviewed(fresh, provider), [dismiss]: ok,
      "status --summary": { lines: [doc(STATUS)] }, [show]: { lines: [doc({ ...sessionDetail(1), tool: provider })] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    expect(await screen.findByText(/without approving it/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Review again" }));
    expect(await screen.findByText(/Verification finished/)).toBeTruthy();
    expect(screen.queryByText(/Answer saved/)).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "Dismiss handover" }));
    expect(await screen.findByText("Nothing needs your decision")).toBeTruthy();
    expect(cli.argsOf().filter((arg) => arg.includes("-handoff"))).toEqual([recheck, dismiss]);
  });

  it("keeps failures next to the triggering handoff and clears them on retry", async () => {
    const binding = "a".repeat(64);
    const cli = fakeCli({
      attention: { lines: [doc(driftDoc([handoffGroup(1, binding), handoffGroup(2, binding)]))] },
      [`session dismiss-handoff ${sessionRef(2)} ${binding}`]: fail("stale", "Dismissal failed."),
      [`session recheck-handoff ${sessionRef(2)} ${binding}`]: [
        fail("stale", "Review failed."),
        { lines: [doc({ event: "result", ok: true, session: { ...sessionDetail(2), pending_handoff: binding } })] },
      ],
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await screen.findAllByRole("button", { name: "Dismiss handover" });
    expandAll();
    const dismiss = screen.getAllByRole("button", { name: "Dismiss handover" });
    fireEvent.click(dismiss[1]!);
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("Dismissal failed.");
    expect(alert.parentElement?.contains(dismiss[1]!)).toBe(true);
    expect(alert.parentElement?.contains(dismiss[0]!)).toBe(false);
    fireEvent.click(screen.getAllByRole("button", { name: "Review again" })[1]!);
    expect(await screen.findByText("Review failed.")).toBeTruthy();
    expect(screen.getByRole("alert").parentElement?.contains(dismiss[1]!)).toBe(true);
    fireEvent.click(screen.getAllByRole("button", { name: "Review again" })[1]!);
    expect(await screen.findByText(/Verification finished/)).toBeTruthy();
    expect(screen.queryByText("Review failed.")).toBeNull();
  });

  it("explains how to recover when the original review is stale", async () => {
    const binding = "a".repeat(64);
    const cli = fakeCli({
      attention: handoffPage(binding),
      "attention --state resolved --history": empty,
      [`session return-handoff ${sessionRef(1)} ${binding}`]: fail("stale", "rules or checkout changed; request a fresh handoff review"),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Return for correction" }));
    expect(await screen.findByText(/Choose Review again.*Dismiss handover/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Allow this handover once" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Return for correction" })).toBeNull();
    showResolved();
    expect(await screen.findByText("No answered decisions")).toBeTruthy();
    expect(screen.queryByText(/Choose Review again/)).toBeNull();
  });

  it("keeps dismissal available when the checkout cannot be reviewed", async () => {
    const binding = "a".repeat(64);
    const cli = fakeCli({
      attention: handoffPage(binding),
      [`session recheck-handoff ${sessionRef(1)} ${binding}`]: fail("stale", "The checkout is unavailable."),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Review again" }));
    expect(await screen.findByText("The checkout is unavailable.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Allow this handover once" })).toBeNull();
    expect(screen.getByRole("button", { name: "Dismiss handover" }).hasAttribute("disabled")).toBe(false);
    expect(screen.queryByText(/Answer saved/)).toBeNull();
  });

  it.each(["claude-code", "codex", "muse"])("keeps an incomplete %s verification recoverable without authorization", async (provider) => {
    const onOpen = vi.fn();
    const cli = fakeCli({
      attention: handoffPage("unverified", provider), [retry]: reviewed("unverified", provider),
    });
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
    expect(await screen.findByText(/couldn’t check the work against your rules/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Authorize|Allow one retry|Dismiss handover|Review again/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open chat" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");
    fireEvent.click(screen.getByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText(/The check hasn’t finished/)).toBeTruthy();
    expect(cli.argsOf()).toContain(retry);
    expect(screen.queryByText(/Answer saved/)).toBeNull();
    expect(screen.getByRole("button", { name: "Return for correction" }).hasAttribute("disabled")).toBe(false);
  });

  it("shows a verified decision only after a fresh review produces a binding", async () => {
    const binding = "a".repeat(64);
    const cli = fakeCli({
      attention: [handoffPage(), handoffPage(binding)], [retry]: reviewed(binding),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText(/Verification finished/)).toBeTruthy();
    expect(await screen.findByRole("button", { name: /Allow this handover/ })).toBeTruthy();
    expect(cli.argsOf().some((arg) => arg.startsWith("session authorize-handoff"))).toBe(false);
  });

  it("rejects a retry response for another session and leaves recovery available", async () => {
    const cli = fakeCli({
      attention: handoffPage(), [retry]: { lines: [doc({ event: "result", ok: true, session: sessionDetail(2) })] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText(/Couldn’t read the updated handover/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Authorize/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Retry verification" }).hasAttribute("disabled")).toBe(false);
  });

  it("clears Waiting when retry leaves no pending handoff", async () => {
    const cli = fakeCli({ attention: [handoffPage(), empty], [retry]: reviewed() });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText("No handover decision is pending.")).toBeTruthy();
    expect(await screen.findByText("Nothing needs your decision")).toBeTruthy();
  });

  it("reconciles a stale return without submitting it twice", async () => {
    const cli = fakeCli({
      attention: [handoffPage(), handoffPage(), empty], [sendBack]: ok,
      "status --summary": { lines: [doc(STATUS)] }, [show]: { lines: [doc(sessionDetail(1))] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Return for correction" }));
    fireEvent.click(await screen.findByRole("button", { name: "Refresh again" }));
    expect(await screen.findByText("Nothing needs your decision")).toBeTruthy();
    expect(cli.argsOf().filter((arg) => arg === sendBack)).toHaveLength(1);
  });

  it("refreshes a changed request after a rejected return", async () => {
    const cli = fakeCli({ attention: [handoffPage(), empty], [sendBack]: fail("stale", "The handoff changed.") });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Return for correction" }));
    expect(await screen.findByText("The handoff changed.")).toBeTruthy();
    expect(await screen.findByText("Nothing needs your decision")).toBeTruthy();
  });
});

const resolvedItem = (id: string, outcome: string) => driftItem(1, id, {
  outcome,
  resolved_at: "2026-11-22T04:00:00Z",
  action: { type: "open_session", session_ref: sessionRef(1) },
});

describe("Attention: goal drift", () => {
  it("shows a drift pause as a plain sentence with Allow one retry, Keep blocked and Open chat", async () => {
    const onOpen = vi.fn();
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const reconcile = vi.fn();
    const cli = fakeCli({
      "attention": [{ lines: [doc(driftDoc([driftGroup(1, [driftItem(1, REVIEW_ID), driftItem(1, "Q-4")])]))] }, { lines: [doc(empty)] }],
      [`session drift allow-once --session-ref ${sessionRef(1)} --goal-revision 3 ${REVIEW_ID}`]: ok,
      "status --summary": { lines: [doc(STATUS)] },
      [`session show --session-ref ${sessionRef(1)}`]: { lines: [doc(sessionDetail(1))] },
    });
    renderWith(<Attention onOpen={onOpen} onReconcile={reconcile} />, cli);
    const card = await screen.findByRole("region", { name: "project-1" });
    expect(within(card).getAllByText(/ wants to work outside the goal$/)).toHaveLength(2);
    expandAll();
    expect(within(card).getByText(`Include billing/invoice-${REVIEW_ID}.go in the login task?`)).toBeTruthy();
    expect(within(card).getAllByText(/^Goal ·/).length).toBeGreaterThan(0);
    // Only the drift review this Mac can answer takes Keep blocked.
    expect(within(card).getAllByRole("button", { name: /Keep blocked/ })).toHaveLength(1);
    // The goal ask (Q-) is answered in its own session: Open Session only.
    expect(within(card).getAllByRole("button", { name: /Allow one retry/ })).toHaveLength(1);
    expect(within(card).getAllByRole("button", { name: "Open chat" })).toHaveLength(2);
    // The safe answer stays the default on the trailing edge; letting the action through never is.
    const allowDrift = within(card).getByRole("button", { name: new RegExp(`^Allow one retry: .* billing/invoice-${REVIEW_ID}\\.go$`) });
    const openDrift = within(card).getAllByRole("button", { name: "Open chat" })[0]!;
    expect(allowDrift.getAttribute("data-variant")).toBe("outline");
    expect(openDrift.getAttribute("data-variant")).toBe("default");
    expect(allowDrift.compareDocumentPosition(openDrift) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    fireEvent.click(openDrift);
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");

    fireEvent.click(within(card).getByRole("button", { name: new RegExp(`^Allow one retry: .* billing/invoice-${REVIEW_ID}\\.go$`) }));
    expect(await screen.findByText(DRIFT_ALLOWED)).toBeTruthy();
    expect(cli.argsOf()).toContain(`session drift allow-once --session-ref ${sessionRef(1)} --goal-revision 3 ${REVIEW_ID}`);
    expect(reconcile).toHaveBeenCalledWith(sessionRef(1));
    await waitFor(() => expect(screen.getByText("Nothing needs your decision")).toBeTruthy());
  });

  it("shows a waiting decision's reference as the agent chat's code, and copies exactly it", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    try {
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(driftDoc([driftGroup(1, [driftItem(1, REVIEW_ID)])]))] } }));
      const card = await screen.findByRole("region", { name: "project-1" });
      openDetails();
      const ref = within(card).getByText(REVIEW_ID);
      expect(ref.className).toContain("font-mono");
      expect(ref.closest("p")?.textContent).toBe(`Reference ${REVIEW_ID} (matches the code in your agent’s chat)`);
      expect(within(card).queryByRole("button", { name: "Technical details" })).toBeNull();
      expect(within(card).queryByText("Decision")).toBeNull();
      fireEvent.click(within(card).getByRole("button", { name: "Copy" }));
      expect(await within(card).findByRole("button", { name: "Copied" })).toBeTruthy();
      expect(writeText).toHaveBeenCalledTimes(1);
      expect(writeText).toHaveBeenCalledWith(REVIEW_ID);
    } finally {
      if (original) Object.defineProperty(navigator, "clipboard", original);
      else Reflect.deleteProperty(navigator, "clipboard");
    }
  });

  it("keeps a drift pause blocked without sending anything, closing its card", async () => {
    const cli = fakeCli({ "attention": { lines: [doc(driftDoc([driftGroup(1, [driftItem(1, REVIEW_ID)])]))] } });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    const card = await screen.findByRole("region", { name: "project-1" });
    const before = cli.argsOf().length;
    const keep = within(card).getByRole("button", { name: /^Keep blocked/ });
    keep.focus();
    fireEvent.click(keep);
    expect(await screen.findByText(/^Kept blocked\. .+ can’t do this unless you allow it\.$/)).toBeTruthy();
    // It is the only one, and still waiting: focus stays on it.
    expect(within(card).getByRole("button", { expanded: false })).toBe(document.activeElement);
    expect(cli.argsOf().length).toBe(before);
    expect(within(card).queryByRole("button", { name: /Allow one retry/ })).toBeNull();
  });

  it("offers Open Session only when this Mac cannot confirm a drift pause", async () => {
    const item = driftItem(1, REVIEW_ID, { action: { type: "open_session", session_ref: sessionRef(1) } });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(driftDoc([driftGroup(1, [item])]))] } }));
    const card = await screen.findByRole("region", { name: "project-1" });
    expect(within(card).queryByRole("button", { name: /Allow one retry|Keep blocked/ })).toBeNull();
    expect(within(card).getByRole("button", { name: "Open chat" })).toBeTruthy();
  });

  it("filters Waiting and Resolved, labelling each resolved decision with its outcome and time, with nothing to answer and no reference", async () => {
    const resolved = driftDoc([
      driftGroup(1, [resolvedItem(REVIEW_ID, "once"), resolvedItem("D-00000000000000A2", "wrong"), resolvedItem("Q-2", "decline")]),
      driftGroup(3, [resolvedItem("D-00000000000000A3", "closed_goal_changed"), resolvedItem("D-00000000000000A4", "closed_goal_complete"), resolvedItem("D-00000000000000A5", "closed_session_ended")]),
    ]);
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const cli = fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [doc(resolved)] },
    });
    const onOpen = vi.fn();
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
    // Waiting is shown first, even when it is empty; each tab counts its decisions.
    expect(await screen.findByText("Nothing needs your decision")).toBeTruthy();
    expect(screen.getByText("When an agent is stopped in any chat, it appears here with what it wants to do and why.")).toBeTruthy();
    expect(screen.getByRole("tab", { name: "Waiting · 0" }).getAttribute("aria-selected")).toBe("true");
    await screen.findByRole("tab", { name: "Answered · 6" });
    showResolved();
    await screen.findAllByRole("region", { name: /project-/ });
    expect(screen.getByRole("region", { name: "project-1" }).textContent).toContain("3 resolved");
    // Resolved decisions start closed: the outcome shows on the row.
    for (const label of ["once", "wrong", "decline", "closed_goal_changed", "closed_goal_complete", "closed_session_ended"].map(outcomeLabel)) {
      expect(screen.getByText(label)).toBeTruthy();
    }
    expect(screen.queryByRole("button", { name: "Open chat" })).toBeNull();
    expandAll();
    expect(screen.getByRole("button", { name: "Collapse all" })).toBeTruthy();
    expect(screen.queryByText("Blocked")).toBeNull();
    expect(screen.queryByRole("button", { name: /Allow one retry|Keep blocked/ })).toBeNull();
    expect(screen.queryByRole("textbox")).toBeNull();
    // A resolved decision answers nothing: no reference, no Technical details; it still opens its session.
    expect(screen.queryByRole("button", { name: /^Cop(y|ied)$/ })).toBeNull();
    expect(screen.queryByText(/matches the code in your agent’s chat/)).toBeNull();
    expect(screen.queryByText(REVIEW_ID)).toBeNull();
    expect(screen.queryByRole("button", { name: "Technical details" })).toBeNull();
    expect(document.querySelectorAll('time[datetime="2026-11-22T04:00:00Z"]')).toHaveLength(6);
    const card = screen.getByRole("region", { name: "project-1" });
    expect(within(card).getAllByRole("button", { name: "Open chat" })).toHaveLength(3);
    fireEvent.click(within(card).getAllByRole("button", { name: "Open chat" })[0]!);
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");
    expect(cli.argsOf()).toContain("attention --state resolved --history");
    fireEvent.click(screen.getByRole("tab", { name: /^Waiting/ }));
    expect(await screen.findByText("Nothing needs your decision")).toBeTruthy();
  });

  it("shows attributable outcomes and opens the linked finding in the timeline across history pages", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const falsePositive = {
      ...resolvedItem(REVIEW_ID, "agent_false_positive"),
      kind: "security",
      actor: "agent",
      execution: "succeeded",
      activity_id: "activity-1",
      decision_reason: "The value is a placeholder from the test fixture.",
    };
    const denied = {
      ...resolvedItem("Q-3", "harness_denied"),
      kind: "rule",
      actor: "harness",
    };
    const onOpen = vi.fn();
    const history = "attention --state resolved --history";
    const cli = fakeCli({
      "attention": { lines: [doc(empty)] },
      [history]: { lines: [doc({ ...driftDoc([driftGroup(1, [falsePositive])]), history_snapshot: "c25hcHNob3Q", page: pageInfo(6, 1, 5) })] },
      [`${history} --page 2 --as-of ${AS_OF} --history-snapshot c25hcHNob3Q`]: { lines: [doc({ ...driftDoc([driftGroup(1, [denied])]), page: pageInfo(6, 2, 5) })] },
    });
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
    await screen.findByText("Nothing needs your decision");
    showResolved();
    expect(await screen.findByText(outcomeLabel("agent_false_positive"))).toBeTruthy();
    expandAll();
    openDetails();
    // The agent's reason is its outcome's text, and its Decision reason under Details.
    expect(screen.getAllByText("The value is a placeholder from the test fixture.")).toHaveLength(2);
    expect(screen.getByText("Action ran")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Allow one retry|Keep blocked/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "See what led to this" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1", expect.objectContaining({ id: "activity-1" }));
    fireEvent.click(screen.getByRole("button", { name: "2" }));
    expect(await screen.findByText(outcomeLabel("harness_denied"))).toBeTruthy();
    expandAll();
    openDetails();
    expect(screen.getByText("Claude Code itself")).toBeTruthy();
    expect(screen.getByText("Claude Code reported a permission denial without a written reason.")).toBeTruthy();
    expect(screen.getAllByText("Didn’t run")).toHaveLength(2);
  });

  it("shows a Personal Warn decision independently from whether the retry ran", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const proceed = {
      ...resolvedItem("W-proceed", "agent_proceed_once"),
      kind: "rule",
      actor: "agent",
      execution: "not_observed",
      activity_id: "activity-1",
      decision_reason: "This is a disposable marker file.",
    };
    const stop = { ...resolvedItem("W-stop", "agent_stopped"), kind: "rule", actor: "agent", execution: "prevented" };
    const onOpen = vi.fn();
    const cli = fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [doc(driftDoc([driftGroup(1, [proceed, stop])]))] },
    });
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
    await screen.findByText("Nothing needs your decision");
    showResolved();
    expect(await screen.findByText(outcomeLabel("agent_proceed_once"))).toBeTruthy();
    expandAll();
    openDetails();
    expect(screen.getByText("We don’t know yet whether it ran")).toBeTruthy();
    expect(screen.getAllByText("This is a disposable marker file.")).toHaveLength(2);
    expect(screen.getAllByText(outcomeLabel("agent_stopped"))).toHaveLength(2);
    expect(screen.getAllByText("Didn’t run")).toHaveLength(2);
    expect(screen.getByText("The decision was recorded without an explanation.")).toBeTruthy();
    expect(screen.getAllByText("Claude Code coding agent")).toHaveLength(2);
    expect(screen.queryByText("Action ran")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "See what led to this" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1", expect.objectContaining({ id: "activity-1" }));
  });

  it("shows an agent-approved workflow retry with its original denial and independent execution status", async () => {
    const approved = {
      ...resolvedItem("workflow", "agent_proceed_once"), kind: "rule", actor: "agent", final_decision: "allow",
      decision_source: "catalyst", reason: "Outside the current workflow", execution: "not_observed", decision_reason: "The build needs this file.",
    };
    const cli = fakeCli({
      "attention": { lines: [doc(attention([]))] },
      "attention --state resolved --history": { lines: [doc(driftDoc([driftGroup(1, [approved])]))] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await screen.findByRole("tab", { name: /^Answered/ });
    showResolved();
    expect(await screen.findByText(outcomeLabel("once"))).toBeTruthy();
    expandAll();
    openDetails();
    for (const label of ["Denied", "Outside the current workflow", "Claude Code coding agent", "The build needs this file.", "We don’t know yet whether it ran"]) {
      expect(screen.getAllByText(label).length).toBeGreaterThan(0);
    }
    expect(screen.getByText("Outside the current workflow").parentElement?.textContent).toBe("Rule · Outside the current workflow");
  });

  it("shows the checker authorization and fallback independently of execution", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const checker = { actor: "model", checker_provider: "codex", checker_model: "gpt-6-codex", checker_effort: "medium" };
    const allowed = {
      ...resolvedItem("R-allow", "autonomous_allow"),
      ...checker,
      kind: "rule",
      rule_scope: "repo",
      configured_action: "block",
      summary: "Keep generated files unchanged",
    };
    const fallback = {
      ...resolvedItem("R-deny", "autonomous_deny"),
      ...checker,
      kind: "rule",
      rule_scope: "user",
      configured_action: "require_approval",
      fallback_reason: "checker timed out",
      summary: "Ask before replacing a report",
    };
    const warning = {
      ...resolvedItem("R-warn", "autonomous_warn"),
      ...checker,
      kind: "rule",
      configured_action: "warn",
      summary: "Check for an audience line",
    };
    const cli = fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [doc(driftDoc([driftGroup(1, [allowed, fallback, warning])]))] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await screen.findByText("Nothing needs your decision");
    showResolved();
    expect(await screen.findByText(outcomeLabel("autonomous_allow"))).toBeTruthy();
    expandAll();
    openDetails();
    expect(screen.getAllByText(outcomeLabel("autonomous_deny"))).toHaveLength(2);
    expect(screen.getAllByText(outcomeLabel("autonomous_warn"))).toHaveLength(2);
    expect(screen.getByText("Keep generated files unchanged")).toBeTruthy();
    expect(screen.getByText("This project")).toBeTruthy();
    expect(screen.getByText("Block")).toBeTruthy();
    expect(screen.getByText("Only me")).toBeTruthy();
    expect(screen.getByText("Ask")).toBeTruthy();
    expect(screen.getAllByText("Codex · gpt-6-codex · Medium")).toHaveLength(3);
    expect(screen.getAllByText("Your chosen checker")).toHaveLength(2);
    expect(screen.getByText("Catalyst (default)")).toBeTruthy();
    expect(screen.getByText("checker timed out")).toBeTruthy();
    // Each says so as its outcome and as its Run status.
    expect(screen.getAllByText("We don’t know yet whether it ran")).toHaveLength(6);
    expect(screen.queryByText("Action ran")).toBeNull();
    expect(screen.queryByRole("button", { name: /Allow one retry|Keep blocked/ })).toBeNull();
  });

  it("opens the previous helper's resolved history if history paging is unsupported", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const old = fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [], stderr: "flag provided but not defined: -history", code: 1 },
      "attention --state resolved": { lines: [doc(driftDoc([driftGroup(1, [resolvedItem(REVIEW_ID, "once")])]))] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, old);
    await screen.findByText("Nothing needs your decision");
    showResolved();
    expect(await screen.findByText(outcomeLabel("once"))).toBeTruthy();
  });

  it("says so when nothing is resolved yet", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [doc(empty)] },
    }));
    await screen.findByText("Nothing needs your decision");
    showResolved();
    expect(await screen.findByText("No answered decisions")).toBeTruthy();
    expect(screen.getByText("Decisions you answer appear here.")).toBeTruthy();
  });
});

it.each(["claude-code", "codex", "muse"])("shows readable %s handoff checks and keeps references in details", async (provider) => {
  const binding = "b".repeat(64);
  const review = {
    ...item(1, 1), provider, kind: "handoff", question_id: binding, reason: "R-private-reference",
    action: { type: "review_handoff", session_ref: sessionRef(1), question_id: binding },
    rule_reviews: [{
      title: "Check the tests", reason: "Current evidence is missing.", next_step: "Share the results.",
      refs: ["R-first", "R-second"], count: 2, outstanding: true,
      source: "repo", applicability: "applies", verification: "pending", applies_because: "Implementation requested.",
    }],
  };
  const cli = fakeCli({ attention: { lines: [doc(driftDoc([{ ...driftGroup(1, [review]), provider }]))] } });
  renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
  expect(await screen.findByText("Check the tests")).toBeTruthy();
  expect(screen.getByRole("button", { name: /^Handover review/ })).toBeTruthy();
  expect(screen.getByText("Repository")).toBeTruthy();
  expect(screen.getByText("Implementation requested.")).toBeTruthy();
  expect(screen.queryByText(/of 2 verified/)).toBeNull();
  expect(screen.getByText("2 checks")).toBeTruthy();
  expect(screen.getByText("Share the results.")).toBeTruthy();
  expect(screen.queryByText(binding)).toBeNull();
  expect(screen.queryByText(/R-private-reference|R-first|same code/)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Handover technical details" }));
  expect(screen.getByText(binding)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Copy handover reference" })).toBeTruthy();
});

describe("the team suggestion on Decisions", () => {
  const TITLE = "Need someone else to approve?";
  const clear = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };

  it("asks about another reviewer once the queue is clear, and calls nothing more", async () => {
    localStorage.clear();
    const cli = fakeCli({ attention: { lines: [doc(clear)] }, "attention --state resolved --history": { lines: [doc(clear)] } });
    renderWith(inShell(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeShell({ teamSuggestions: true })), cli);
    const card = await screen.findByRole("region", { name: TITLE });
    expect(card.textContent).toContain("Send requests to a colleague who can decide.");
    expect(calls(cli).every((a) => a.startsWith("attention"))).toBe(true);
  });

  it("shows nothing with a decision waiting", async () => {
    localStorage.clear();
    // Even were the window to allow it, the list shown has a decision waiting.
    const cli = fakeCli({ attention: { lines: [doc(attention())] } });
    renderWith(inShell(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeShell({ teamSuggestions: true })), cli);
    await screen.findByText("Review change 1-1");
    expect(screen.queryByRole("region", { name: TITLE })).toBeNull();
  });
});

describe("Decisions layout", () => {
  it("opens the first waiting decision, and expands, collapses and folds by project", async () => {
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ attention: { lines: [doc(attention([group(2), group(4)]))] } }));
    const toolbar = document.querySelector('[data-slot="toolbar"]') as HTMLElement;
    expect(within(toolbar).getByText("Every paused action, across all your projects")).toBeTruthy();
    const first = await screen.findByRole("button", { name: /^Review change 2-1/ });
    const second = screen.getByRole("button", { name: /^Review change 4-1/ });
    expect(first.getAttribute("aria-expanded")).toBe("true");
    expect(second.getAttribute("aria-expanded")).toBe("false");
    expect(screen.getAllByRole("button", { name: /^Keep blocked/ })).toHaveLength(1);
    expandAll();
    expect(screen.getAllByRole("button", { name: /^Keep blocked/ })).toHaveLength(2);
    fireEvent.click(screen.getByRole("button", { name: "Collapse all" }));
    expect(screen.queryByRole("button", { name: /^Keep blocked/ })).toBeNull();
    // A project folds to its header, with its count.
    const project = within(screen.getByRole("region", { name: "project-4" })).getByRole("button", { name: /^project-4/ });
    fireEvent.click(project);
    expect(project.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByRole("button", { name: /^Review change 4-1/ })).toBeNull();
    expect(project.textContent).toContain("1 waiting");
  });

  it("sends an optional note with the answer", async () => {
    const answer = `session answer --session-ref ${sessionRef(2)} --reason=Only this file Q-1 stop`;
    const cli = fakeCli({ attention: { lines: [doc(attention([group(2)]))] }, [answer]: fail("write_failed", "The session could not be updated") });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.change(await screen.findByRole("textbox", { name: "Note (optional)" }), { target: { value: "Only this file" } });
    fireEvent.click(screen.getByRole("button", { name: "Keep blocked: Review change 2-1" }));
    await waitFor(() => expect(cli.argsOf()).toContain(answer));
  });
});

describe("Let my agent decide", () => {
  const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };

  it("asks before letting the agent decide, then saves the machine-wide setting", async () => {
    const cli = fakeCli({
      attention: { lines: [doc(empty)] },
      "config get": [{ lines: [doc(config(false))] }, { lines: [doc(config(true))] }],
      "config set": ok,
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    const toggle = await screen.findByRole("switch", { name: "Let my agent decide" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(screen.getByText("You decide whether a paused action can be tried again.")).toBeTruthy();
    fireEvent.click(toggle);
    const dialog = await screen.findByRole("alertdialog", { name: "Let your agent decide?" });
    expect(cli.argsOf()).not.toContain("config set");
    fireEvent.click(within(dialog).getByRole("button", { name: "Let my agent decide" }));
    await waitFor(() => expect(cli.argsOf()).toContain("config set"));
    const set = cli.calls.find((call) => call.args.join(" ") === "config set")!;
    expect(JSON.parse(set.stdin!)).toEqual({ changes: { [AUTONOMOUS]: true } });
    expect(await screen.findByText("An agent can let itself try a stopped action once, without asking you (except for Block rules and protected files).")).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Let my agent decide" }).getAttribute("aria-checked")).toBe("true");
  });

  it("takes answers back without asking", async () => {
    const cli = fakeCli({
      attention: { lines: [doc(empty)] },
      "config get": [{ lines: [doc(config(true))] }, { lines: [doc(config(false))] }],
      "config set": ok,
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    const toggle = await screen.findByRole("switch", { name: "Let my agent decide" });
    await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"));
    fireEvent.click(toggle);
    expect(screen.queryByRole("alertdialog")).toBeNull();
    await waitFor(() => expect(cli.argsOf()).toContain("config set"));
    expect(JSON.parse(cli.calls.find((call) => call.args.join(" ") === "config set")!.stdin!)).toEqual({ changes: { [AUTONOMOUS]: false } });
  });

  it("shows a setting locked by managed settings as unchangeable", async () => {
    const cli = fakeCli({ attention: { lines: [doc(empty)] }, "config get": { lines: [doc(config(false, { read_only: true, source: "managed", reason: "/Library/Managed/openbox.json" }))] } });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    await waitFor(() => expect(screen.getByRole("switch", { name: "Let my agent decide" }).hasAttribute("disabled")).toBe(true));
    expect(screen.getByText("Locked by your organization")).toBeTruthy();
  });

  it("points to Settings when the setting can't be read", async () => {
    const openSettings = vi.fn();
    const cli = fakeCli({ attention: { lines: [doc(empty)] }, "config get": fail("read_failed", "config unavailable") });
    renderWith(inShell(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeShell({ openSettings })), cli);
    fireEvent.click(await screen.findByRole("button", { name: "Open Settings" }));
    expect(openSettings).toHaveBeenCalled();
    expect(screen.queryByRole("switch", { name: "Let my agent decide" })).toBeNull();
  });
});
