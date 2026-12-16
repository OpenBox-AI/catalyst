// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { doc, ev, fail, fakeCli, mismatch, renderWith } from "../testing/harness";
import SessionGoal from "./SessionGoal";

const SESSION_REF = `sref1_${"d".repeat(64)}`;

const view = (over: Record<string, unknown> = {}) => ({
  session_id: "s1",
  session_ref: SESSION_REF,
  tool: "codex",
  project_root: "/r/api",
  prompt_revision: 3,
  goal: { source: "cli", text: "Fix login", status: "active", revision: 2, updated_at: "2026-11-10T09:00:00Z" },
  constraints: [
    { authority: "accepted", id: "C-1", uid: "u1", text: "Do not touch billing", source: "prompt", revision: 1, released: false, check: "exact (active)" },
    { authority: "accepted", id: "C-2", uid: "u2", text: "Org: no prod creds", source: "org", revision: 1, released: false, check: "advisory" },
  ],
  ...over,
});
const show = (over?: Record<string, unknown>) => ({ lines: [doc(view(over))] });
/** A rule the last blocked action denied, as `session show` reports it while the denial is still answerable. */
const denied = (over: Record<string, unknown> = {}) => ({
  ...view().constraints[0],
  denial: { at: "2026-11-10T09:00:00Z", paths: ["src/billing.ts"], result: "violation" },
  ...over,
});
const changed = { lines: [ev("result", { ok: true, session: view() })] };
const drift = { status: "active", segment: 1, files_in_segment: 1, confirmations: 0 };
const askedAt = "2026-11-11T09:00:00Z";
const question = { id: "D-1234567890ABCDEF", question: "Should the task include the desktop?", at: askedAt, goal_revision: 2, paths: ["desktop/src"] };

const card = (name: string) => screen.findByRole("region", { name });
const dialog = (name: string) => screen.getByRole("dialog", { name });
/** Opens a row's ⋯ menu and chooses one of its items. */
function rowMenu(row: HTMLElement, item: string) {
  fireEvent.pointerDown(within(row).getByRole("button", { name: "More" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(screen.getByRole("menuitem", { name: item }));
}
/** A rule's row in the Rules card (Answer a Block names the same rules). */
const rowOf = (text: string) => within(screen.getByRole("region", { name: "Rules" })).getByText(text).closest("[data-slot='setting-row']") as HTMLElement;
function openTechnicalDetails() {
  fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
}

describe("SessionGoal", () => {
  it.each([
    ["pending", "Waiting for confirmation"],
    ["approved", "Approved once"],
    ["refused", "Refused"],
    ["expired", "Expired"],
    ["consumed", "Approval used"],
    ["completed", "Receiver confirmed"],
    ["uncertain", "Delivery uncertain"],
    ["unverified", "Review unverified"],
    ["unknown-private-value", "Review unverified"],
  ])("shows %s transfer recovery without approval controls or private details", async (status, title) => {
    const transfer_review = { status, expires_at: "2099-01-01T12:30:00Z", recipient: "private-recipient" };
    const cli = fakeCli({ "session show --session s1": show({ transfer_review }) });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const review = await card("Transfer review");
    expect(review.textContent).toContain(title);
    expect(review.textContent).not.toContain("private");
    expect(review.querySelector("time")?.dateTime).toBe(transfer_review.expires_at);
    expect(within(review).queryByRole("button")).toBeNull();
    if (["consumed", "uncertain", "unverified"].includes(status)) expect(review.textContent).toContain("Do not retry");
    expect(cli.argsOf()).toEqual(["session show --session s1"]);
  });

  it("does not present a past approval as usable", async () => {
    const transfer_review = { status: "approved", expires_at: "2000-01-01T00:00:00Z" };
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ transfer_review }) }));
    expect((await card("Transfer review")).textContent).toContain("Expired");
  });

  it("loads by composite reference and keeps all seven session-owned decisions reachable", async () => {
    const questions = Array.from({ length: 7 }, (_, index) => ({
      id: `${SESSION_REF}:Q-${index + 1}`,
      question_id: `Q-${index + 1}`,
      session_ref: SESSION_REF,
      provider: "codex",
      kind: "judged",
      target: `src/file-${index + 1}.ts`,
      summary: `Review change ${index + 1}`,
      reason: "This action needs your decision.",
      asked_at: askedAt,
      action: { type: "answer", session_ref: SESSION_REF, question_id: `Q-${index + 1}` },
    }));
    const cli = fakeCli({
      [`session show --session-ref ${SESSION_REF}`]: show({ questions }),
      [`session answer --session-ref ${SESSION_REF} Q-7 continue`]: changed,
    });
    renderWith(<SessionGoal sessionId="duplicate-id" sessionRef={SESSION_REF} />, cli);
    const decisions = await card("Decisions");
    expect(within(decisions).getAllByText(/Review change/)).toHaveLength(7);
    // Each waiting decision shows its reference as the agent chat's code, as on Decisions; no Technical details.
    expect(within(decisions).getAllByText(/same code as in your agent chat/)).toHaveLength(7);
    expect(within(decisions).getByText("Q-7").closest("p")?.textContent).toBe("Ref Q-7 · same code as in your agent chat");
    expect(within(decisions).getAllByRole("button", { name: "Copy" })).toHaveLength(7);
    expect(within(decisions).queryByRole("button", { name: "Technical details" })).toBeNull();
    fireEvent.click(within(decisions).getByRole("button", { name: "Allow Once: Review change 7" }));
    await waitFor(() => expect(cli.argsOf()).toContain(`session answer --session-ref ${SESSION_REF} Q-7 continue`));
    expect(cli.argsOf()).not.toContain("session show --session duplicate-id");
  });

  it("keeps an answered decision disabled when detail reconciliation fails and retries reads only", async () => {
    const decision = {
      id: `${SESSION_REF}:Q-1`, question_id: "Q-1", session_ref: SESSION_REF, provider: "codex", kind: "judged",
      summary: "Review protected change", reason: "Needs a developer decision", asked_at: askedAt,
      action: { type: "answer", session_ref: SESSION_REF, question_id: "Q-1" },
    };
    const cli = fakeCli({
      [`session show --session-ref ${SESSION_REF}`]: [show({ questions: [decision] }), fail("read_failed", "Session refresh failed")],
      [`session answer --session-ref ${SESSION_REF} Q-1 stop`]: changed,
    });
    renderWith(<SessionGoal sessionId="s1" sessionRef={SESSION_REF} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Keep Blocked: Review protected change" }));
    expect(await screen.findByText("Answer saved. Refresh is still reconciling this session.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Keep Blocked: Review protected change" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Refresh Again" }));
    await waitFor(() => expect(cli.argsOf().filter((args) => args.includes("session answer")).length).toBe(1));
  });

  it("shows the goal from the prompts with one note, and edits it in a Modal", async () => {
    const goal = { source: "extracted", text: "Fix login and add tests", status: "active", revision: 3, updated_at: "2026-11-10T09:05:00Z", requirements: ["Exercise both clients"] };
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ goal }) }));
    const goalCard = await card("Goal");
    expect(within(goalCard).getByText("Fix login and add tests").closest("[data-user-content]")).toBeTruthy();
    expect(within(goalCard).getByRole("listitem").textContent).toBe("Exercise both clients");
    const note = within(goalCard).getByText(/^From your prompt · updated/);
    expect(note.textContent).not.toContain("revision");
    expect(screen.queryByRole("button", { name: /confirm/i })).toBeNull();
    // Release lives in the session's Session Actions menu, not on this card.
    expect(within(goalCard).queryByRole("button", { name: /Release/ })).toBeNull();
    fireEvent.click(within(goalCard).getByRole("button", { name: "Edit Goal…" }));
    const modal = dialog("Edit Goal");
    expect((within(modal).getByRole("textbox", { name: "Goal" }) as HTMLTextAreaElement).value).toBe("Fix login and add tests");
    // Save waits for a change.
    expect((within(modal).getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("labels a goal you set, and one with no recorded source, as set by you", async () => {
    const view1 = renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show() }));
    expect(await screen.findByText(/^Set by you · updated/)).toBeTruthy();
    view1.unmount();
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ goal: { text: "Fix login", status: "active", revision: 2 } }) }));
    expect(await screen.findByText(/^Set by you/)).toBeTruthy();
  });

  describe("the agent's plan", () => {
    const tasks = (count: number) => Array.from({ length: count }, (_, index) => `Task ${index + 1}`);

    it("lists the agent's own tasks under the goal, read-only, with what the plan is and is not", async () => {
      renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ agent_plan: ["Read the login handler", "Add the missing test"] }) }));
      const goalCard = await card("Goal");
      const plan = within(goalCard).getByRole("group", { name: "Agent's plan" });
      expect(within(plan).getByText("The agent's own task list. OpenBox weighs your goal first; this plan never widens it.")).toBeTruthy();
      const items = within(plan).getAllByRole("listitem");
      expect(items.map((item) => item.textContent)).toEqual(["Read the login handler", "Add the missing test"]);
      expect(items[0]?.closest("[data-user-content]")).toBeTruthy();
      expect(items[0]?.className).toContain("wrap-anywhere");
      expect(within(plan).queryByRole("button")).toBeNull();
      // Under the goal's own "Set by you" note, not above it.
      const note = within(goalCard).getByText(/^Set by you/);
      expect(note.compareDocumentPosition(plan) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    });

    it.each([["undefined", undefined], ["empty", []], ["blank tasks", ["", "  "]]])("shows nothing when the plan is %s", async (_name, agent_plan) => {
      renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ agent_plan }) }));
      const goalCard = await card("Goal");
      expect(within(goalCard).queryByText("Agent's plan")).toBeNull();
      expect(within(goalCard).queryByText(/never widens it/)).toBeNull();
    });

    it("shows five tasks at most and keeps the rest behind Show all", async () => {
      renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ agent_plan: tasks(8) }) }));
      const plan = within(await card("Goal")).getByRole("group", { name: "Agent's plan" });
      expect(within(plan).getAllByRole("listitem").map((item) => item.textContent)).toEqual(tasks(5));
      expect(within(plan).queryByText("Task 6")).toBeNull();
      fireEvent.click(within(plan).getByRole("button", { name: "Show all 8 tasks" }));
      expect(within(plan).getAllByRole("listitem").map((item) => item.textContent)).toEqual(tasks(8));
    });

    it("has no Show all for five tasks or fewer", async () => {
      renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ agent_plan: tasks(5) }) }));
      const plan = within(await card("Goal")).getByRole("group", { name: "Agent's plan" });
      expect(within(plan).getAllByRole("listitem")).toHaveLength(5);
      expect(within(plan).queryByRole("button")).toBeNull();
    });
  });

  it("shows a released goal until a prompt states a task, and still lets you set one", async () => {
    const goal = { source: "cli", text: "", status: "released", revision: 4 };
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ goal }) }));
    expect(await screen.findByText("Released until a prompt states a task.")).toBeTruthy();
    expect(screen.getByRole("button", { name: "Edit Goal…" })).toBeTruthy();
  });

  it("keeps the session's ids, goal revision, goal checks and checker under Technical details", async () => {
    const inference = { provider: "claude-code", model: "claude-opus-5-5", effort: "high" };
    const alignment_policy = { mode: "notify", source: "environment", observed_at: "2026-11-11T09:00:00Z", commit: "fedcba9876543210" };
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ inference, alignment_policy }) }));
    await screen.findByText("Fix login");
    // Closed, nothing internal shows: no hook build hash, no session id.
    expect(screen.queryByText(/fedcba9/)).toBeNull();
    expect(screen.queryByText("Alignment policy")).toBeNull();
    openTechnicalDetails();
    expect(screen.getByText("/r/api")).toBeTruthy();
    expect(screen.getByText("s1")).toBeTruthy();
    expect(screen.getByText("Goal revision").nextSibling?.textContent).toBe("2");
    expect(screen.getByText(/^Warn · Environment · .* · hook build fedcba9$/)).toBeTruthy();
    expect(screen.getByText("Claude Code · claude-opus-5-5 · high")).toBeTruthy();
  });

  it.each([
    ["absent", undefined],
    ["empty", { provider: "", model: "", effort: "" }],
    ["malformed", { provider: 7, model: null }],
  ])("leaves out the checker when the session's checker is %s", async (_, inference) => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show(inference === undefined ? {} : { inference }) }));
    expect(await screen.findByText("Fix login")).toBeTruthy();
    openTechnicalDetails();
    expect(screen.queryByText("Checked with")).toBeNull();
  });

  it("shows a pending off-goal question, scope and recorded answer without restoring a stale question", async () => {
    const cli = fakeCli({
      "session show --session s1": show({
        constraints: [denied()],
        drift: {
          ...drift,
          questions: [
            question,
            { ...question, id: "D-2", question: "Already answered" },
            { ...question, id: "D-3", question: "Previous revision question", goal_revision: 1 },
          ],
          pending_question: "Legacy duplicate",
          resolutions: [{ id: "D-2", outcome: "applied", form: "task", at: askedAt }],
        },
      }),
    });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const questions = await card("Off-Goal Questions");
    expect(within(questions).getByText(question.question)).toBeTruthy();
    expect(within(questions).getByText("Reply in Codex")).toBeTruthy();
    expect(within(questions).getByText("desktop/src")).toBeTruthy();
    expect(within(questions).getByText("Task scope updated")).toBeTruthy();
    expect(within(questions).queryByText("Already answered")).toBeNull();
    expect(within(questions).queryByText("Previous revision question")).toBeNull();
    expect(within(questions).queryByText("Legacy duplicate")).toBeNull();
    expect(within(questions).queryByRole("button")).toBeNull();
    expect(screen.getByLabelText("Acknowledge C-1")).toBeTruthy();
  });

  it("allows one exact pending off-goal action after native confirmation", async () => {
    const action = `session drift allow-once --session-ref ${SESSION_REF} --goal-revision 2 ${question.id}`;
    const cli = fakeCli({
      [`session show --session-ref ${SESSION_REF}`]: [
        show({ drift_approval: true, drift: { ...drift, questions: [question] } }),
        show({ drift: { ...drift, resolutions: [{ id: question.id, outcome: "applied", form: "once", at: askedAt }] } }),
      ],
      [action]: changed,
    });
    renderWith(<SessionGoal sessionId="s1" sessionRef={SESSION_REF} />, cli);
    expect(await screen.findByText(/Reply in Codex from any device/)).toBeTruthy();
    const release = cli.hold(action);
    fireEvent.click(screen.getByRole("button", { name: "Allow Once" }));
    expect(await screen.findByRole("button", { name: "Confirming…" })).toBeTruthy();
    release();
    expect((await screen.findByRole("status")).textContent).toContain("Ready for one exact retry");
    expect(cli.argsOf()).toContain(action);
  });

  it("keeps an off-goal question open when native confirmation fails", async () => {
    const action = `session drift allow-once --session-ref ${SESSION_REF} --goal-revision 2 ${question.id}`;
    const cli = fakeCli({
      [`session show --session-ref ${SESSION_REF}`]: show({ drift_approval: true, drift: { ...drift, questions: [question] } }),
      [action]: fail("not_confirmed", "The approval was cancelled; nothing was changed"),
    });
    renderWith(<SessionGoal sessionId="s1" sessionRef={SESSION_REF} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Allow Once" }));
    expect((await screen.findByRole("alert")).textContent).toContain("nothing was changed");
    expect(screen.getByText(question.question)).toBeTruthy();
    expect(cli.argsOf().filter((args) => args === action)).toHaveLength(1);
  });

  it("points a legacy off-goal question back to Claude Code", async () => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({
      "session show --session s1": show({ tool: "claude-code", drift: { ...drift, pending_question: question.question } }),
    }));
    expect(await screen.findByText("Reply in Claude Code")).toBeTruthy();
    expect(screen.getByText(question.question)).toBeTruthy();
  });

  it("coalesces focus reads and ignores a late response for a previous session", async () => {
    function SwitchSession() {
      const [id, setId] = useState("s1");
      return <><button onClick={() => setId("s2")}>Open next session</button><SessionGoal sessionId={id} /></>;
    }
    const cli = fakeCli({
      "session show --session s1": [
        show(),
        show({ drift: { ...drift, questions: [question] } }),
      ],
      "session show --session s2": show({
        session_id: "s2",
        goal: { source: "cli", text: "Update docs", status: "active", revision: 4 },
      }),
    });
    renderWith(<SwitchSession />, cli);
    await screen.findByText("Fix login");
    const release = cli.hold("session show --session s1");
    try {
      await act(async () => { window.dispatchEvent(new Event("focus")); window.dispatchEvent(new Event("focus")); });
      expect(cli.argsOf().filter((args) => args === "session show --session s1")).toHaveLength(2);
      fireEvent.click(screen.getByRole("button", { name: "Open next session" }));
      await screen.findByText("Update docs");
      await act(async () => { release(); });
      expect(screen.getByText("Update docs")).toBeTruthy();
      expect(screen.queryByText(question.question)).toBeNull();
    } finally {
      release();
    }
  });

  // There is one goal, OpenBox's reading of the latest intent: it shows its
  // scope and earlier goals, never a candidate to confirm.
  it("shows enforced scope and prior goal snapshots, with nothing to confirm", async () => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({
      "session show --session s1": show({
        goal: { source: "cli", text: "Fix login", status: "active", revision: 3, area_paths: ["cmd/openbox", "internal/readindex", "desktop/src"], requirements: ["Exercise both clients"], non_goals: ["Deploy"] },
        goal_history: [
          { source: "extracted", text: "Check login", status: "active", revision: 1, area_paths: ["cmd/openbox"] },
          { source: "cli", text: "Fix the login test", status: "active", revision: 2, non_goals: ["Release"] },
        ],
      }),
    }));
    const goalCard = await card("Goal");
    const enforced = within(goalCard).getByText("Enforced paths").closest("div") as HTMLElement;
    for (const path of ["cmd/openbox", "internal/readindex", "desktop/src"]) expect(within(enforced).getByText(path)).toBeTruthy();
    expect(within(goalCard).getByText("Exercise both clients")).toBeTruthy();
    expect(within(goalCard).getByText("Deploy")).toBeTruthy();
    expect(within(goalCard).queryByRole("button", { name: /confirm/i })).toBeNull();
    fireEvent.click(within(goalCard).getByRole("button", { name: "Previous Goals" }));
    const history = within(goalCard).getByText("Previous Goals").closest("[data-slot='collapsible']") as HTMLElement;
    expect(within(history).getByText("Check login")).toBeTruthy();
    expect(within(history).getByText("Revision 1 · From your prompt")).toBeTruthy();
    expect(within(history).getByText("Fix the login test")).toBeTruthy();
    expect(within(history).getByText("Revision 2 · Set by you")).toBeTruthy();
    expect(within(history).getByText("Release")).toBeTruthy();
  });

  it("shows missing plan capture beside the current goal, and says nothing once intent is captured", async () => {
    const first = renderWith(<SessionGoal sessionId="s1" />, fakeCli({
      "session show --session s1": show({ intent_capture: { status: "missing_plan", source: "developer_plan", prompt_revision: 3 } }),
    }));
    expect(await screen.findByText("Share the plan path in Codex to complete intent capture.")).toBeTruthy();
    expect(screen.getByText("Fix login")).toBeTruthy();
    expect(screen.queryByText("Previous Goals")).toBeNull();
    first.unmount();
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({
      "session show --session s1": show({ intent_capture: { status: "applied", source: "developer_prompt", prompt_revision: 3 } }),
    }));
    await screen.findByText("Fix login");
    expect(screen.queryByText(/Intent captured/)).toBeNull();
  });

  it("never asks to confirm a goal: a newer reading of the prompts is the goal", async () => {
    const goal = { source: "extracted", text: "Fix login and add tests", status: "active", revision: 3 };
    const cli = fakeCli({ "session show --session s1": show({ goal }) });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    expect(await screen.findByText("Fix login and add tests")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /confirm/i })).toBeNull();
    expect(cli.argsOf().some((args) => args.includes("goal confirm"))).toBe(false);
  });

  it("saves an edited goal and closes the Modal, with the agent's plan on the card", async () => {
    const cli = fakeCli({ "session show --session s1": show({ agent_plan: ["Read the login handler", "Add the missing test"] }), "session goal set --session s1 Fix login only": changed });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    // The plan is read-only: it has no control of its own, and Edit Goal still saves the goal alone.
    expect(within(await card("Goal")).getByText("Read the login handler")).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Edit Goal…" }));
    fireEvent.change(within(dialog("Edit Goal")).getByRole("textbox", { name: "Goal" }), { target: { value: "Fix login only" } });
    fireEvent.click(within(dialog("Edit Goal")).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session goal set --session s1 Fix login only"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("cancels a goal edit without saving", async () => {
    const cli = fakeCli({ "session show --session s1": show() });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Edit Goal…" }));
    fireEvent.change(within(dialog("Edit Goal")).getByRole("textbox", { name: "Goal" }), { target: { value: "Something else" } });
    fireEvent.click(within(dialog("Edit Goal")).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByText("Fix login")).toBeTruthy();
    expect(cli.argsOf().some((args) => args.includes("goal set"))).toBe(false);
  });

  it("keeps a failed save open with its error", async () => {
    const cli = fakeCli({ "session show --session s1": show(), "session goal set --session s1 Fix login only": fail("not_confirmed", "The change was not confirmed") });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Edit Goal…" }));
    fireEvent.change(within(dialog("Edit Goal")).getByRole("textbox", { name: "Goal" }), { target: { value: "Fix login only" } });
    fireEvent.click(within(dialog("Edit Goal")).getByRole("button", { name: "Save" }));
    expect((await within(dialog("Edit Goal")).findByRole("alert")).textContent).toContain("was not confirmed");
  });

  it("lists rules as one-line rows with a check badge and no ids; organization ones are locked", async () => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show() }));
    const rules = await card("Rules");
    expect(within(rules).queryByText("C-1")).toBeNull();
    const mine = rowOf("Do not touch billing");
    expect(mine.getAttribute("role")).toBe("button");
    expect(within(mine).getByText("Checked")).toBeTruthy();
    const org = rowOf("Org: no prod creds");
    expect(within(org).getByText("Reminder Only")).toBeTruthy();
    expect(within(org).getByLabelText(/can't be removed here/)).toBeTruthy();
    expect(org.getAttribute("role")).toBeNull();
  });

  it("shows identical status help in the tooltip and keyboard-accessible menu for a locked rule", async () => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show() }));
    await card("Rules");
    const org = rowOf("Org: no prod creds");
    const badge = within(org).getByText("Reminder Only").closest("[data-slot='tooltip-trigger']")!;
    fireEvent.pointerMove(badge, { pointerType: "mouse" });
    const tooltip = await screen.findByRole("tooltip");
    const explanation = tooltip.textContent;
    expect(explanation).toBe("OpenBox tells the agent about this rule without running an automatic violation check.");
    fireEvent.pointerLeave(badge);
    const more = within(org).getByRole("button", { name: "More" });
    fireEvent.keyDown(more, { key: "Enter" });
    const menu = screen.getByRole("menu");
    expect(within(menu).getAllByRole("menuitem")).toHaveLength(1);
    fireEvent.click(within(menu).getByRole("menuitem", { name: "About this status" }));
    const help = dialog("Reminder Only");
    expect(within(help).getByText(explanation!)).toBeTruthy();
    fireEvent.keyDown(help, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    await waitFor(() => expect(document.activeElement).toBe(more));
  });

  it("preserves released status and About access on an archived session", async () => {
    const rule = { ...view().constraints[0]!, released: true };
    const cli = fakeCli({ "session show --session s1": show({ archived: true, constraints: [rule] }) });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const rules = await card("Rules");
    expect(within(rules).queryByRole("button", { name: "Add Rule" })).toBeNull();
    const row = rowOf(rule.text);
    expect(within(row).getByText("Released")).toBeTruthy();
    const more = within(row).getByRole("button", { name: "More" });
    fireEvent.pointerDown(more, { button: 0, ctrlKey: false, pointerType: "touch" });
    const menu = screen.getByRole("menu");
    expect(within(menu).getAllByRole("menuitem")).toHaveLength(1);
    fireEvent.click(within(menu).getByRole("menuitem", { name: "About this status" }));
    expect(within(dialog("Released")).getByText("This rule is no longer active in this session.")).toBeTruthy();
  });

  it("refreshes a pending live rule while visible and stops short polling once classified", async () => {
    vi.useFakeTimers();
    try {
      const checked = view().constraints[0]!;
      const pending = { ...checked, check: "pending" };
      const cmd = "session show --session s1";
      const cli = fakeCli({ [cmd]: [show({ constraints: [pending] }), show({ constraints: [checked] })] });
      renderWith(<SessionGoal sessionId="s1" />, cli);
      await act(async () => { await vi.advanceTimersByTimeAsync(0); });
      expect(within(rowOf(pending.text)).getByText("Pending")).toBeTruthy();
      expect(within(rowOf(pending.text)).queryByText("Checked")).toBeNull();
      await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
      expect(within(rowOf(checked.text)).getByText("Checked")).toBeTruthy();
      await act(async () => { await vi.advanceTimersByTimeAsync(6_000); });
      expect(cli.argsOf().filter((args) => args === cmd)).toHaveLength(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("adds a rule from a Modal", async () => {
    const cli = fakeCli({ "session show --session s1": show(), "session constraint add --session s1 Never push to main": changed });
    const { platform } = renderWith(<SessionGoal sessionId="s1" />, cli);
    fireEvent.click(within(await card("Rules")).getByRole("button", { name: "Add Rule" }));
    const modal = dialog("Add Session Rule");
    fireEvent.change(within(modal).getByRole("textbox", { name: "Rule" }), { target: { value: "Never push to main" } });
    fireEvent.click(within(modal).getByRole("button", { name: "Add Rule" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session constraint add --session s1 Never push to main"));
    await waitFor(() => expect(platform.track).toHaveBeenCalledExactlyOnceWith("rule_changed", { action: "created" }));
  });

  it("opens a rule's Edit Modal on a click, and saves the new text in place of the old", async () => {
    const cli = fakeCli({
      "session show --session s1": show(),
      "session constraint add --session s1 Do not touch billing or invoices": changed,
      "session constraint remove --session s1 C-1": changed,
    });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    await card("Rules");
    fireEvent.click(rowOf("Do not touch billing"));
    const modal = dialog("Edit Session Rule");
    const text = within(modal).getByRole("textbox", { name: "Rule" }) as HTMLTextAreaElement;
    expect(text.value).toBe("Do not touch billing");
    fireEvent.change(text, { target: { value: "Do not touch billing or invoices" } });
    fireEvent.click(within(modal).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session constraint remove --session s1 C-1"));
    // The new rule is in place before the old one goes, so a refused removal never loses the rule.
    const args = cli.argsOf();
    expect(args.indexOf("session constraint add --session s1 Do not touch billing or invoices")).toBeLessThan(args.indexOf("session constraint remove --session s1 C-1"));
  });

  it("opens a rule's Edit Modal with Return, and removes a rule at once from its ⋯ menu", async () => {
    const cli = fakeCli({ "session show --session s1": show(), "session constraint remove --session s1 C-1": changed });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    await card("Rules");
    const row = rowOf("Do not touch billing");
    fireEvent.keyDown(row, { key: "Enter" });
    expect(dialog("Edit Session Rule")).toBeTruthy();
    fireEvent.click(within(dialog("Edit Session Rule")).getByRole("button", { name: "Cancel" }));
    rowMenu(row, "Remove");
    await waitFor(() => expect(cli.argsOf()).toContain("session constraint remove --session s1 C-1"));
  });

  it("opens the dialogs it is asked to by the session's menu", async () => {
    function Controlled() {
      const [open, setOpen] = useState<Parameters<typeof SessionGoal>[0]["dialog"]>({ kind: "rule" });
      return <SessionGoal sessionId="s1" dialog={open} onDialog={setOpen} />;
    }
    renderWith(<Controlled />, fakeCli({ "session show --session s1": show() }));
    expect(await screen.findByRole("dialog", { name: "Add Session Rule" })).toBeTruthy();
  });

  it("acknowledges a block with a required reason", async () => {
    const cli = fakeCli({ "session show --session s1": show({ constraints: [denied()] }), "session ack --session s1 C-1 exception approved by lead": changed });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const answer = await card("Answer a Block");
    // Each block is named by its rule, not its id, with the file it denied and when.
    expect(within(answer).getByText("Do not touch billing")).toBeTruthy();
    expect(within(answer).getByText(/^Denied a change to src\/billing\.ts · /)).toBeTruthy();
    fireEvent.click(screen.getByLabelText("Acknowledge C-1"));
    fireEvent.click(screen.getByRole("radio", { name: "Allow as an exception" }));
    const ack = screen.getByRole("button", { name: "Send Answer" }) as HTMLButtonElement;
    expect(ack.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "approved by lead" } });
    fireEvent.click(ack);
    await waitFor(() => expect(cli.argsOf()).toContain("session ack --session s1 C-1 exception approved by lead"));
  });

  it("shows no Answer a Block card while no rule has an open denial", async () => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show() }));
    await card("Rules");
    expect(screen.queryByRole("region", { name: "Answer a Block" })).toBeNull();
    expect(screen.queryByLabelText("Acknowledge C-1")).toBeNull();
  });

  it("lists only the rule that has an open denial, naming no path when it has none", async () => {
    const constraints = [denied(), { ...view().constraints[1], id: "C-2", uid: "u2" }, denied({ id: "C-3", uid: "u3", text: "Keep the schema", denial: { at: "2026-11-10T09:05:00Z", paths: [], result: "unavailable" } })];
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ constraints }) }));
    const answer = await card("Answer a Block");
    expect(within(answer).getByLabelText("Acknowledge C-1")).toBeTruthy();
    expect(within(answer).getByLabelText("Acknowledge C-3")).toBeTruthy();
    expect(within(answer).queryByLabelText("Acknowledge C-2")).toBeNull();
    expect(within(answer).queryByText("Org: no prod creds")).toBeNull();
    expect(within(answer).getByText(/^Denied an action · /)).toBeTruthy();
  });

  it("drops a rule from the card once its denial is gone, as after the rule is edited", async () => {
    // The CLI omits the denial for an earlier revision of the rule.
    const constraints = [{ ...denied(), denial: undefined, revision: 2 }];
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ constraints }) }));
    await card("Rules");
    expect(screen.queryByRole("region", { name: "Answer a Block" })).toBeNull();
  });

  it("lists a denied rule and an unanswered rule block together", async () => {
    const orgBlocks = [{ id: "O-1", label: "no-backend", result: "violation", path: "example-backend/src/auth.ts", replies: ["exception", "wrong"], at: "2026-11-10T09:00:00Z" }];
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ constraints: [denied()], org_blocks: orgBlocks }) }));
    const answer = await card("Answer a Block");
    expect(within(answer).getByLabelText("Acknowledge C-1")).toBeTruthy();
    expect(within(answer).getByLabelText("Acknowledge O-1")).toBeTruthy();
  });

  it("shows a rule block (O-n) with its rule and file and answers it here", async () => {
    const orgBlocks = [
      { id: "O-1", label: "no-backend", result: "violation", path: "example-backend/src/auth.ts", replies: ["exception", "wrong"], at: "2026-11-10T09:00:00Z" },
      { id: "O-2", label: "no-backend", result: "violation", path: "example-backend/src/db.ts", replies: ["exception", "wrong"], at: "2026-11-10T08:00:00Z", answer: "exception" },
    ];
    const cli = fakeCli({
      "session show --session s1": show({ constraints: [], org_blocks: orgBlocks }),
      "session ack --session s1 O-1 wrong the backend copy is generated": changed,
    });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const blocks = await card("Rule Blocks");
    const row = (await within(blocks).findByText("Violation at example-backend/src/auth.ts")).closest("[data-slot='setting-row']") as HTMLElement;
    expect(within(row).getByText("no-backend")).toBeTruthy();
    expect(within(row).getByText("Waiting on You")).toBeTruthy();
    expect(within(blocks).getByText("Answered: Exception")).toBeTruthy();
    // Only the unanswered block can be answered.
    expect(screen.queryByLabelText("Acknowledge O-2")).toBeNull();
    fireEvent.click(screen.getByLabelText("Acknowledge O-1"));
    fireEvent.click(screen.getByRole("radio", { name: "This block is wrong" }));
    fireEvent.change(screen.getByLabelText("Reason"), { target: { value: "the backend copy is generated" } });
    fireEvent.click(screen.getByRole("button", { name: "Send Answer" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session ack --session s1 O-1 wrong the backend copy is generated"));
  });

  it("offers recovery after lost state", async () => {
    const cli = fakeCli({ "session show --session s1": show({ history_gap: "state file was unreadable" }), "session recover --session s1": changed });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Keep What Is Shown" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session recover --session s1"));
  });

  it("explains a schema mismatch and disables actions while one runs", async () => {
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");

    const cli = fakeCli({ "session show --session s1": show(), "session constraint remove --session s1 C-1": changed });
    const release = cli.hold("session constraint remove --session s1 C-1");
    renderWith(<SessionGoal sessionId="s1" />, cli);
    await card("Rules");
    rowMenu(rowOf("Do not touch billing"), "Remove");
    await waitFor(() => expect((screen.getByRole("button", { name: "Edit Goal…" }) as HTMLButtonElement).disabled).toBe(true));
    release();
  });
});

describe("session file protection", () => {
  const protection = { schema_version: 1, revision: 4, presets: [{ id: "p1", paths: [".github/workflows/**"], origin: "developer", lifetime: "until_session_end", status: "active", created_at: "2026-11-15T12:00:00Z" }] };
  const openProtect = async () => {
    const region = await card("Protected Files");
    fireEvent.click(within(region).getByRole("button", { name: "Protect Files" }));
    return dialog("Protect Files");
  };

  it("lists protected paths and protects more from a Modal, with the exact session and revision", async () => {
    const cli = fakeCli({ "session show --session s1": show({ protection }), "session protection set": changed });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const region = await card("Protected Files");
    expect(within(region).getByText(".github/workflows/**").closest("[data-user-content]")).toBeTruthy();
    const modal = await openProtect();
    expect(within(modal).getByText("The agent can't change these until the session ends. 31 left.")).toBeTruthy();
    fireEvent.change(within(modal).getByLabelText("Paths, one per line"), { target: { value: "src/private/**\nconfig.json" } });
    fireEvent.click(within(modal).getByRole("button", { name: "Protect" }));
    await waitFor(() => expect(cli.argsOf()).toContain("session protection set"));
    const call = cli.calls.find((c) => c.args.join(" ") === "session protection set");
    expect(JSON.parse(call?.stdin ?? "{}")).toEqual({ session_ref: SESSION_REF, expected_revision: 4, paths: ["src/private/**", "config.json"], lifetime: "until_session_end" });
    // The session is read again, so the new paths show.
    await waitFor(() => expect(cli.argsOf().filter((args) => args === "session show --session s1").length).toBeGreaterThan(1));
  });

  it("refuses a path outside the project and more than 32 paths", async () => {
    const full = { ...protection, presets: [{ ...protection.presets[0], paths: Array.from({ length: 31 }, (_, i) => `src/${i}.ts`) }] };
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ protection: full }) }));
    const modal = await openProtect();
    const paths = within(modal).getByLabelText("Paths, one per line");
    const protect = within(modal).getByRole("button", { name: "Protect" }) as HTMLButtonElement;
    fireEvent.change(paths, { target: { value: "../outside" } });
    expect(protect.disabled).toBe(true);
    fireEvent.change(paths, { target: { value: "a.ts\nb.ts" } });
    expect(protect.disabled).toBe(true);
    expect(within(modal).getByText("Only 1 more can be protected.")).toBeTruthy();
    fireEvent.change(paths, { target: { value: "a.ts" } });
    expect(protect.disabled).toBe(false);
  });

  it("disables Protect Files once 32 paths are protected", async () => {
    const full = { ...protection, presets: [{ ...protection.presets[0], paths: Array.from({ length: 32 }, (_, i) => `src/${i}.ts`) }] };
    renderWith(<SessionGoal sessionId="s1" />, fakeCli({ "session show --session s1": show({ protection: full }) }));
    const region = await card("Protected Files");
    expect((within(region).getByRole("button", { name: "Protect Files" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("dispatches a same-batch double submit only once", async () => {
    const cli = fakeCli({ "session show --session s1": show({ protection }), "session protection set": changed });
    const release = cli.hold("session protection set");
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const modal = await openProtect();
    fireEvent.change(within(modal).getByLabelText("Paths, one per line"), { target: { value: "src/**" } });
    const button = within(modal).getByRole("button", { name: "Protect" });
    act(() => { button.click(); button.click(); });
    try {
      await waitFor(() => expect(cli.argsOf().filter((args) => args === "session protection set")).toHaveLength(1));
    } finally { await act(async () => release()); }
  });

  it("removes a path at once and keeps it, with the error, when removal fails", async () => {
    const cli = fakeCli({ "session show --session s1": show({ protection }), "session protection remove": fail("stale_revision", "Protection changed. Refresh and try again.") });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Remove protection for .github/workflows/**" }));
    expect(await screen.findByText("Protection changed. Refresh and try again.")).toBeTruthy();
    expect(screen.getByText(".github/workflows/**")).toBeTruthy();
    const call = cli.calls.find((c) => c.args.join(" ") === "session protection remove");
    expect(JSON.parse(call?.stdin ?? "{}")).toEqual({ session_ref: SESSION_REF, expected_revision: 4, id: "p1" });
  });

  it.each([undefined, { ...protection, schema_version: 2 }, ...[42, "../outside", "/absolute", "x".repeat(513), "a\nb"].map((path) => ({ ...protection, presets: [{ ...protection.presets[0], paths: [path] }] }))])("keeps unavailable protection read-only", async (value) => {
    const cli = fakeCli({ "session show --session s1": show({ protection: value }) });
    renderWith(<SessionGoal sessionId="s1" />, cli);
    const region = await card("Protected Files");
    expect(within(region).getByText("Protected files need a newer OpenBox CLI.")).toBeTruthy();
    expect(within(region).queryByRole("button")).toBeNull();
    expect(cli.argsOf().some((args) => args.startsWith("session protection"))).toBe(false);
  });
});

it("shows acknowledgment separately from unresolved handoff evidence", async () => {
  const cli = fakeCli({ "session show --session s1": show({ pending_handoff: "unverified", tracked_rules: [
    {ref:"R-test", rule_uid:"guide-check", mode:"reminder", outcome:"unverified", acknowledged:true},
  ] }) });
  renderWith(<SessionGoal sessionId="s1" />, cli);
  const review = within(await card("Handoff review"));
  expect(review.queryByText("guide-check")).toBeNull();
  fireEvent.click(review.getByRole("button", { name: "Handoff technical details" }));
  expect(review.getByText("guide-check")).toBeTruthy();
  expect(review.getByText(/Acknowledged/)).toBeTruthy();
  expect(review.getByText(/· unverified$/i)).toBeTruthy();
  expect(review.getByText(/Handoff is pending/)).toBeTruthy();
});

it("groups repeated checks and separates outstanding work from completed checks", async () => {
  const uid = "7cc674af-2312-4370-b4a8-f28c380394e7";
  const cli = fakeCli({ "session show --session s1": show({
    pending_handoff: "a".repeat(64),
    tracked_rules: ["R-one", "R-two", "R-three"].map((ref, i) => ({
      ref, rule_uid: uid, mode: "reminder", outcome: i === 2 ? "satisfied" : "unverified", acknowledged: true,
    })),
    rule_reviews: [
      { title: "Check the test results", reason: "Current evidence is missing.", next_step: "Share the test results.", count: 2, refs: ["R-one", "R-two"], outstanding: true },
      { title: "Inspect the code", reason: "Evidence recorded.", next_step: "", count: 1, refs: ["R-three"], outstanding: false },
    ],
  }) });
  renderWith(<SessionGoal sessionId="s1" />, cli);
  const review = within(await card("Handoff review"));
  expect(review.getByText("Check the test results")).toBeTruthy();
  expect(review.getByText("2 checks")).toBeTruthy();
  expect(review.getByText("Current evidence is missing.")).toBeTruthy();
  expect(review.getByText("Share the test results.")).toBeTruthy();
  expect(review.getByText(/Acknowledged/)).toBeTruthy();
  expect(review.queryByText(uid)).toBeNull();
  expect(review.queryByText("Inspect the code")).toBeNull();
  fireEvent.click(review.getByRole("button", { name: /No action needed/ }));
  expect(review.getByText("Inspect the code")).toBeTruthy();
});
