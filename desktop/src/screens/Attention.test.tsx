// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { AS_OF, STATUS, doc, fail, fakeCli, pageInfo, renderWith } from "../testing/harness";
import Attention from "./Attention";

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
    fireEvent.click(within(review).getByRole("button", { name: "Open Goal & Rules" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(2), "session-2");
    expect(cli.argsOf()).toEqual(["attention"]);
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
    expect(cli.argsOf()).toEqual(["attention"]);
  });

  it("omits the empty project header and labels a session without a goal", async () => {
    const unknownProject = { ...group(2), project: "", project_root: "", goal: "" };
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(attention([unknownProject]))] } }));
    const card = await screen.findByRole("region", { name: "Codex session" });
    expect(within(card).getByRole("button", { name: /Codex session/ })).toBeTruthy();
    expect(within(card).queryByRole("heading", { level: 3 })).toBeNull();
    expect(within(card).getByRole("heading", { name: "Review change 2-1" })).toBeTruthy();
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
    expect(within(first).getByRole("button", { name: "Show 4 More" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "1" }).getAttribute("aria-current")).toBe("page");
    expect(screen.queryByText(/Page 1 of 5/)).toBeNull();

    fireEvent.click(within(first).getByRole("button", { name: "Show 4 More" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");
    expect(cli.argsOf()).toEqual(["attention"]);
  });

  it("titles each decision with its project, opens its session from the goal row, and keeps Keep Blocked as the default answer", async () => {
    const onOpen = vi.fn();
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(attention([group(2)]))] } }));
    const card = await screen.findByRole("region", { name: "project-2" });
    expect(within(card).getByRole("heading", { name: "project-2" })).toBeTruthy();
    // The goal and the action are the developer's own words.
    const goal = within(card).getByText("Ship feature 2");
    expect(goal.closest("[data-user-content]")).toBeTruthy();
    expect(within(card).getByText("src/feature-2-1.ts").closest("[data-user-content]")).toBeTruthy();
    // The agent is named by its logo; its name stays for VoiceOver.
    expect(within(card).getByText("Codex").className).toContain("sr-only");
    fireEvent.click(goal);
    expect(onOpen).toHaveBeenCalledWith(sessionRef(2), "session-2");
    const allow = within(card).getByRole("button", { name: "Allow Once: Review change 2-1" });
    const keep = within(card).getByRole("button", { name: "Keep Blocked: Review change 2-1" });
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
    const agent = screen.getByRole("combobox", { name: "Agent" });
    expect(agent.textContent).toBe("All Agents");
    fireEvent.pointerDown(agent, { button: 0, ctrlKey: false, pointerType: "mouse" });
    expect(within(screen.getByRole("listbox")).getAllByRole("option").map((option) => option.textContent)).toEqual(["All Agents", "Claude Code", "Codex"]);
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Codex" }));
    await waitFor(() => expect(screen.queryByText("project-1")).toBeNull());
    expect(screen.getByRole("combobox", { name: "Agent" }).textContent).toBe("Codex");
    expect(screen.getByText("project-2")).toBeTruthy();
    expect(cli.argsOf()).toContain("attention --provider codex");
  });

  it("shows the agent pop-up only when decisions span more than one agent", async () => {
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc({ ...attention([group(2)]), provider_counts: { codex: 1 } })] } }));
    await screen.findByText("project-2");
    expect(screen.queryByRole("combobox", { name: "Agent" })).toBeNull();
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
    fireEvent.click(await screen.findByRole("button", { name: "Allow Once: Review change 2-1" }));
    await waitFor(() => expect(screen.queryByText("Review change 2-1")).toBeNull());
    expect(reconcile).toHaveBeenCalledWith(sessionRef(2));
    expect(screen.getByText("No decisions waiting")).toBeTruthy();
  });

  it("preserves context and shows a recoverable error when answering fails", async () => {
    const cli = fakeCli({
      "attention": { lines: [doc(attention([group(2)]))] },
      [`session answer --session-ref ${sessionRef(2)} Q-1 stop`]: fail("write_failed", "The session could not be updated"),
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Keep Blocked: Review change 2-1" }));
    expect((await screen.findByRole("alert")).textContent).toContain("could not be updated");
    expect(screen.getByText("Review change 2-1")).toBeTruthy();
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
    const input = await screen.findByRole<HTMLInputElement>("textbox", { name: "Decision reason" });
    const allow = screen.getByRole<HTMLButtonElement>("button", { name: /Allow Once/ });
    const keep = screen.getByRole<HTMLButtonElement>("button", { name: /Keep Blocked/ });

    for (const text of [" ", "é".repeat(161), "wrong\tcheckout"]) {
      fireEvent.change(input, { target: { value: text } });
      expect(allow.disabled).toBe(true);
      expect(keep.disabled).toBe(true);
    }
    expect(cli.argsOf()).toEqual(["attention"]);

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
    const continueButton = await screen.findByRole("button", { name: "Allow Once: Review change 2-1" }) as HTMLButtonElement;
    fireEvent.click(continueButton);
    expect(await screen.findByText("Answer saved. Refresh is still reconciling this session.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Allow Once: Review change 2-1" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Refresh Again" }));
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
    fireEvent.click(await screen.findByRole("button", { name: "Allow Once: Review change 2-1" }));
    expect(await screen.findByText("Answer saved. Refresh is still reconciling this session.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Leave Attention" }));
    fireEvent.click(screen.getByRole("button", { name: "Return to Attention" }));
    expect(await screen.findByText("Review change 2-1")).toBeTruthy();
    expect(screen.getByText("Answer saved. Refresh is still reconciling this session.")).toBeTruthy();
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
    fireEvent.click(await screen.findByRole("button", { name: "Allow Once: Review change 2-1" }));
    expect(await screen.findByText("Answer saved. Refresh is still reconciling this session.")).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Refresh Again" }));
    await waitFor(() => expect(screen.queryByText("Review change 2-1")).toBeNull());
    expect(screen.getByText("No decisions waiting")).toBeTruthy();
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
  ["Authorize this handoff once", "authorize-handoff"],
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

  it.each(["claude-code", "codex", "muse"])("rechecks an existing %s request before dismissing only the updated handoff", async (provider) => {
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
    expect(await screen.findByText(/without approving the handoff/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Review again" }));
    expect(await screen.findByText(/Verification finished/)).toBeTruthy();
    expect(screen.queryByText(/Answer saved/)).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: "Dismiss handoff" }));
    expect(await screen.findByText("No decisions waiting")).toBeTruthy();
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
    const dismiss = await screen.findAllByRole("button", { name: "Dismiss handoff" });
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
    expect(await screen.findByText(/Choose Review again.*Dismiss handoff/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Authorize this handoff once" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Return for correction" })).toBeNull();
    fireEvent.click(screen.getByRole("radio", { name: "History" }));
    expect(await screen.findByText("No resolved decisions")).toBeTruthy();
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
    expect(screen.queryByRole("button", { name: "Authorize this handoff once" })).toBeNull();
    expect(screen.getByRole("button", { name: "Dismiss handoff" }).hasAttribute("disabled")).toBe(false);
    expect(screen.queryByText(/Answer saved/)).toBeNull();
  });

  it.each(["claude-code", "codex", "muse"])("keeps an incomplete %s verification recoverable without authorization", async (provider) => {
    const onOpen = vi.fn();
    const cli = fakeCli({
      attention: handoffPage("unverified", provider), [retry]: reviewed("unverified", provider),
    });
    renderWith(<Attention onOpen={onOpen} onReconcile={vi.fn()} />, cli);
    expect(await screen.findByText(/couldn’t verify the current rules/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Authorize|Allow Once|Dismiss handoff|Review again/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open Session" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");
    fireEvent.click(screen.getByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText(/Verification is still incomplete/)).toBeTruthy();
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
    expect(await screen.findByRole("button", { name: /Authorize this handoff/ })).toBeTruthy();
    expect(cli.argsOf().some((arg) => arg.startsWith("session authorize-handoff"))).toBe(false);
  });

  it("rejects a retry response for another session and leaves recovery available", async () => {
    const cli = fakeCli({
      attention: handoffPage(), [retry]: { lines: [doc({ event: "result", ok: true, session: sessionDetail(2) })] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText(/Couldn’t read the updated handoff/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Authorize/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Retry verification" }).hasAttribute("disabled")).toBe(false);
  });

  it("clears Waiting when retry leaves no pending handoff", async () => {
    const cli = fakeCli({ attention: [handoffPage(), empty], [retry]: reviewed() });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Retry verification" }));
    expect(await screen.findByText("No handoff decision is pending.")).toBeTruthy();
    expect(await screen.findByText("No decisions waiting")).toBeTruthy();
  });

  it("reconciles a stale return without submitting it twice", async () => {
    const cli = fakeCli({
      attention: [handoffPage(), handoffPage(), empty], [sendBack]: ok,
      "status --summary": { lines: [doc(STATUS)] }, [show]: { lines: [doc(sessionDetail(1))] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Return for correction" }));
    fireEvent.click(await screen.findByRole("button", { name: "Refresh Again" }));
    expect(await screen.findByText("No decisions waiting")).toBeTruthy();
    expect(cli.argsOf().filter((arg) => arg === sendBack)).toHaveLength(1);
  });

  it("refreshes a changed request after a rejected return", async () => {
    const cli = fakeCli({ attention: [handoffPage(), empty], [sendBack]: fail("stale", "The handoff changed.") });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Return for correction" }));
    expect(await screen.findByText("The handoff changed.")).toBeTruthy();
    expect(await screen.findByText("No decisions waiting")).toBeTruthy();
  });
});

const resolvedItem = (id: string, outcome: string) => driftItem(1, id, {
  outcome,
  resolved_at: "2026-11-22T04:00:00Z",
  action: { type: "open_session", session_ref: sessionRef(1) },
});

describe("Attention: goal drift", () => {
  it("shows a drift pause as Goal drift with Allow Once and Open Session, and no Keep Blocked", async () => {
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
    expect(within(card).getAllByText("Goal drift")).toHaveLength(2);
    expect(within(card).getByText(`Include billing/invoice-${REVIEW_ID}.go in the login task?`)).toBeTruthy();
    expect(within(card).queryByRole("button", { name: /Keep Blocked/ })).toBeNull();
    // The goal ask (Q-) is answered in its own session: Open Session only.
    expect(within(card).getAllByRole("button", { name: /Allow Once/ })).toHaveLength(1);
    expect(within(card).getAllByRole("button", { name: "Open Session" })).toHaveLength(2);
    // The safe answer stays the default on the trailing edge; letting the action through never is.
    const allowDrift = within(card).getByRole("button", { name: `Allow Once: Goal drift billing/invoice-${REVIEW_ID}.go` });
    const openDrift = within(card).getAllByRole("button", { name: "Open Session" })[0]!;
    expect(allowDrift.getAttribute("data-variant")).toBe("outline");
    expect(openDrift.getAttribute("data-variant")).toBe("default");
    expect(allowDrift.compareDocumentPosition(openDrift) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    fireEvent.click(openDrift);
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");

    fireEvent.click(within(card).getByRole("button", { name: `Allow Once: Goal drift billing/invoice-${REVIEW_ID}.go` }));
    expect(await screen.findByText(/^Ready for one exact retry/)).toBeTruthy();
    expect(cli.argsOf()).toContain(`session drift allow-once --session-ref ${sessionRef(1)} --goal-revision 3 ${REVIEW_ID}`);
    expect(reconcile).toHaveBeenCalledWith(sessionRef(1));
    await waitFor(() => expect(screen.getByText("No decisions waiting")).toBeTruthy());
  });

  it("shows a waiting decision's reference as the agent chat's code, and copies exactly it", async () => {
    const writeText = vi.fn().mockResolvedValue(undefined);
    const original = Object.getOwnPropertyDescriptor(navigator, "clipboard");
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    try {
      renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(driftDoc([driftGroup(1, [driftItem(1, REVIEW_ID)])]))] } }));
      const card = await screen.findByRole("region", { name: "project-1" });
      const ref = within(card).getByText(REVIEW_ID);
      expect(ref.className).toContain("font-mono");
      expect(ref.closest("p")?.textContent).toBe(`Ref ${REVIEW_ID} · same code as in your agent chat`);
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

  it("offers Open Session only when this Mac cannot confirm a drift pause", async () => {
    const item = driftItem(1, REVIEW_ID, { action: { type: "open_session", session_ref: sessionRef(1) } });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({ "attention": { lines: [doc(driftDoc([driftGroup(1, [item])]))] } }));
    const card = await screen.findByRole("region", { name: "project-1" });
    expect(within(card).queryByRole("button", { name: /Allow Once|Keep Blocked/ })).toBeNull();
    expect(within(card).getByRole("button", { name: "Open Session" })).toBeTruthy();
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
    await screen.findAllByRole("region", { name: /project-/ });
    const filter = screen.getByRole("radiogroup", { name: "Show" });
    expect(within(filter).getByRole("radio", { name: "History" }).getAttribute("aria-checked")).toBe("true");
    for (const label of ["Allowed once", "Marked wrong", "Kept blocked", "Closed: goal changed", "Closed: goal complete", "Closed: session ended"]) {
      expect(screen.getByText(label)).toBeTruthy();
    }
    expect(screen.queryByText("Blocked")).toBeNull();
    expect(screen.queryByRole("button", { name: /Allow Once|Keep Blocked/ })).toBeNull();
    // A resolved card answers nothing: no Open Session of its own, no reference, no Technical details.
    expect(screen.queryByRole("button", { name: "Open Session" })).toBeNull();
    expect(screen.queryByRole("button", { name: /^Cop(y|ied)$/ })).toBeNull();
    expect(screen.queryByText(/same code as in your agent chat/)).toBeNull();
    expect(screen.queryByText(REVIEW_ID)).toBeNull();
    expect(screen.queryByRole("button", { name: "Technical details" })).toBeNull();
    expect(document.querySelectorAll('time[datetime="2026-11-22T04:00:00Z"]')).toHaveLength(6);
    // The session row at the top of each card still opens the session.
    const card = screen.getByRole("region", { name: "project-1" });
    fireEvent.click(within(card).getByRole("button", { name: /Ship feature 1/ }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1");
    expect(cli.argsOf()).toContain("attention --state resolved --history");
    fireEvent.click(within(filter).getByRole("radio", { name: "Waiting" }));
    expect(await screen.findByText("No decisions waiting")).toBeTruthy();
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
    expect(await screen.findByText("Agent treated it as a false positive")).toBeTruthy();
    expect(screen.getByText("The value is a placeholder from the test fixture.")).toBeTruthy();
    expect(screen.getByText("Action ran")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Allow Once|Keep Blocked/ })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "View in Timeline" }));
    expect(onOpen).toHaveBeenCalledWith(sessionRef(1), "session-1", expect.objectContaining({ id: "activity-1" }));
    fireEvent.click(screen.getByRole("button", { name: "2" }));
    expect(await screen.findByText("Harness denied the action")).toBeTruthy();
    expect(screen.getByText("Claude Code harness")).toBeTruthy();
    expect(screen.getByText("Claude Code reported a permission denial without a written reason.")).toBeTruthy();
    expect(screen.getByText("Execution prevented")).toBeTruthy();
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
    expect(await screen.findByText("Proceed once")).toBeTruthy();
    expect(screen.getByText("Execution not observed")).toBeTruthy();
    expect(screen.getByText("This is a disposable marker file.")).toBeTruthy();
    expect(screen.getByText("Stop")).toBeTruthy();
    expect(screen.getByText("Execution prevented")).toBeTruthy();
    expect(screen.getByText("The decision was recorded without an explanation.")).toBeTruthy();
    expect(screen.getAllByText("Claude Code coding agent")).toHaveLength(2);
    expect(screen.queryByText("Action ran")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "View in Timeline" }));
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
    fireEvent.click(await screen.findByRole("radio", { name: "History" }));
    expect(await screen.findByText("Allowed once")).toBeTruthy();
    for (const label of ["Denied", "Outside the current workflow", "Claude Code coding agent", "The build needs this file.", "Execution not observed"]) {
      expect(screen.getByText(label)).toBeTruthy();
    }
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
    expect(await screen.findByText("Allow this attempt")).toBeTruthy();
    expect(screen.getByText("Deny this attempt")).toBeTruthy();
    expect(screen.getByText("Warn on this attempt")).toBeTruthy();
    expect(screen.getByText("Keep generated files unchanged")).toBeTruthy();
    expect(screen.getByText("This Repository")).toBeTruthy();
    expect(screen.getByText("Block")).toBeTruthy();
    expect(screen.getByText("Only Me")).toBeTruthy();
    expect(screen.getByText("Require Approval")).toBeTruthy();
    expect(screen.getAllByText("Codex · gpt-6-codex · Medium")).toHaveLength(3);
    expect(screen.getAllByText("Selected checker")).toHaveLength(2);
    expect(screen.getByText("OpenBox fallback")).toBeTruthy();
    expect(screen.getByText("checker timed out")).toBeTruthy();
    expect(screen.getAllByText("Execution not observed")).toHaveLength(3);
    expect(screen.queryByText("Action ran")).toBeNull();
    expect(screen.queryByRole("button", { name: /Allow Once|Keep Blocked/ })).toBeNull();
  });

  it("opens the previous helper's resolved history if history paging is unsupported", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    const old = fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [], stderr: "flag provided but not defined: -history", code: 1 },
      "attention --state resolved": { lines: [doc(driftDoc([driftGroup(1, [resolvedItem(REVIEW_ID, "once")])]))] },
    });
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, old);
    expect(await screen.findByText("Allowed once")).toBeTruthy();
  });

  it("says so when nothing is resolved yet", async () => {
    const empty = { ...attention([]), total_groups: 0, total_items: 0, page: pageInfo(0, 1, 5) };
    renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, fakeCli({
      "attention": { lines: [doc(empty)] },
      "attention --state resolved --history": { lines: [doc(empty)] },
    }));
    expect(await screen.findByText("No resolved decisions")).toBeTruthy();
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
    }],
  };
  const cli = fakeCli({ attention: { lines: [doc(driftDoc([{ ...driftGroup(1, [review]), provider }]))] } });
  renderWith(<Attention onOpen={vi.fn()} onReconcile={vi.fn()} />, cli);
  expect(await screen.findByText("Check the tests")).toBeTruthy();
  expect(screen.getByText("2 checks")).toBeTruthy();
  expect(screen.getByText("Share the results.")).toBeTruthy();
  expect(screen.queryByText(binding)).toBeNull();
  expect(screen.queryByText(/R-private-reference|R-first|same code/)).toBeNull();
  fireEvent.click(screen.getByRole("button", { name: "Handoff technical details" }));
  expect(screen.getByText(binding)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Copy handoff reference" })).toBeTruthy();
});
