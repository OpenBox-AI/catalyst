// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { AttentionItem, SessionDoc } from "../../cli/types";
import type { TimelineItem } from "../../cli/timeline-types";
import { fakeCli, ok, renderWith } from "../../testing/harness";
import Governance, { canAnswer, checkCounts, evidenceLabel, matchesRun, stillPending } from "./Governance";
import type { Conversation } from "./store";

const ref = "sref1_" + "a".repeat(64);
const question: AttentionItem = {
  id: "one", question_id: "Q-1", session_ref: ref, provider: "codex", kind: "rule", summary: "Edit README?",
  asked_at: "2026-12-17T01:00:00Z", action: { type: "answer", session_ref: ref, question_id: "Q-1" },
};
const session = {
  schema_version: 1, session_ref: ref, session_id: "provider-thread", tool: "codex", project_root: "/app",
  prompt_revision: 1, goal: { text: "Fix README", revision: 1, status: "active", source: "hook" }, constraints: [], questions: [question],
} as SessionDoc;
const row = { provider: "codex", providerSessionId: session.session_id, folder: { path: "/app" } } as Conversation;

it("requires exact thread, provider, project, reference and live scope", () => {
  expect(matchesRun(row, session)).toBe(true);
  for (const change of [{ tool: "claude-code" }, { project_root: "/other/app" }, { session_id: "fork" }, { archived: true }, { backup_id: "old" }])
    expect(matchesRun(row, { ...session, ...change })).toBe(false);
  expect(matchesRun({ ...row, sessionRef: "elsewhere" }, session)).toBe(false);
  expect(matchesRun({ ...row, providerSessionId: undefined }, session)).toBe(false);
});

it("rejects crossed actions, duplicate items, stale goal revisions and changed requests", () => {
  expect(canAnswer(session, question)).toBe(true);
  expect(canAnswer(session, { ...question, action: { ...question.action, session_ref: "another" } })).toBe(false);
  expect(canAnswer({ ...session, questions: [question, question] }, question)).toBe(false);
  expect(canAnswer(session, { ...question, action: { type: "allow_drift_once", session_ref: ref, goal_revision: 2, question_id: "Q-1" } })).toBe(false);
  expect(stillPending(session, question, { ...session, questions: [{ ...question, target: "another" }] })).toBe(false);
});

it("distinguishes governance and execution even when they disagree", () => {
  const label = (status: TimelineItem["status"], execution: TimelineItem["execution"]) =>
    evidenceLabel({ kind: "tool", tool: "Edit", status, execution, governance: [], content_availability: {} } as unknown as TimelineItem, "codex");
  expect(label("halted", "prevented")).toMatch(/stopped the turn.*didn’t run/);
  expect(label("not_checked", "unreported")).toMatch(/inconclusive.*don’t know whether it ran/);
  expect(label("block_not_applied", "succeeded")).toMatch(/Block didn’t take effect.*It worked/);
  expect(label("denied", "cancelled")).toMatch(/Denied.*cancelled/);
  expect(label("failed", "failed")).toMatch(/Failed.*failed/);
});

const tool = (activity_id: string, status: string) => ({ activity_id, kind: "tool", tool: "Bash", status, execution: "succeeded", governance: [], content_availability: {}, recorded_at: "2026-12-17T01:00:00Z" }) as unknown as TimelineItem;

it("counts this session's checks as allowed, warned and stopped", () => {
  expect(checkCounts([tool("a", "ok"), tool("b", "allowed"), tool("c", "warning"), tool("d", "blocked"), tool("e", "held"), tool("f", "not_checked")]))
    .toEqual({ allowed: 2, warned: 1, stopped: 2 });
});

it("shows the goal, its checks and rules, and switches to Timeline and Receipts", async () => {
  const onTab = vi.fn();
  const withRules = { ...session, constraints: [{ id: "C-1", uid: "u", text: "Never touch .env", authority: "user", source: "prompt", revision: 1, released: false }] } as SessionDoc;
  renderWith(<Governance doc={withRules} tab="goal" onTab={onTab} revision={0} blocked={false} open={vi.fn()} refresh={vi.fn()} />, fakeCli({}));
  expect(screen.getByText("Main goal")).toBeTruthy();
  expect(screen.getByText("Fix README")).toBeTruthy();
  expect(screen.getByRole("heading", { name: "Checks in this chat" })).toBeTruthy();
  expect(screen.getByText("Never touch .env")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Manage" }));
  expect(screen.getByRole("button", { name: "Add or edit rules on the Rules page" })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Timeline" }));
  expect(onTab).toHaveBeenCalledWith("timeline");
});

it("shows each rule's id beside its text, and names Remove by it", async () => {
  const text = "Never edit the generated API clients without asking me first";
  const rule = { authority: "user", source: "prompt", revision: 1, released: false };
  const constraints = [{ ...rule, id: "C-25", uid: "u25", text }, { ...rule, id: "C-26", uid: "u26", text: `${text}.` }];
  const remove = "session constraint remove --session provider-thread C-26";
  const cli = fakeCli({ [remove]: ok() });
  const refresh = vi.fn();
  renderWith(<Governance doc={{ ...session, constraints }} tab="goal" onTab={vi.fn()} revision={0} blocked={false} open={vi.fn()} refresh={refresh} />, cli);
  const expectIds = () => {
    const rows = within(screen.getByRole("region", { name: "Rules" })).getAllByRole("listitem");
    expect(rows).toHaveLength(2);
    expect(within(rows[0]!).getByText(text)).toBeTruthy();
    expect(within(rows[0]!).getByText("C-25")).toBeTruthy();
    expect(within(rows[1]!).getByText(`${text}.`)).toBeTruthy();
    expect(within(rows[1]!).getByText("C-26")).toBeTruthy();
  };
  expectIds();
  fireEvent.click(screen.getByRole("button", { name: "Manage" }));
  expectIds();
  expect(screen.getByRole("button", { name: `Remove rule C-25: ${text}` })).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: `Remove rule C-26: ${text}.` }));
  await waitFor(() => expect(refresh).toHaveBeenCalled());
  expect(cli.argsOf()).toContain(remove);
});

it("shows rule ids on an archived chat, without Manage", () => {
  const constraints = [{ id: "C-25", uid: "u25", text: "Never touch .env", authority: "user", source: "prompt", revision: 1, released: false }];
  renderWith(<Governance doc={{ ...session, archived: true, constraints }} tab="goal" onTab={vi.fn()} revision={0} blocked={false} open={vi.fn()} refresh={vi.fn()} />, fakeCli({}));
  expect(screen.getByText("C-25")).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Manage" })).toBeNull();
});

it("edits the goal in place and saves it through the CLI", async () => {
  const save = "session goal set --session provider-thread Fix the README links";
  const cli = fakeCli({ [save]: ok() });
  const refresh = vi.fn();
  renderWith(<Governance doc={session} tab="goal" onTab={vi.fn()} revision={0} blocked={false} open={vi.fn()} refresh={refresh} />, cli);
  fireEvent.click(screen.getByRole("button", { name: "Edit goal" }));
  fireEvent.change(screen.getByLabelText("Goal"), { target: { value: "Fix the README links" } });
  fireEvent.click(screen.getByRole("button", { name: "Save" }));
  await waitFor(() => expect(refresh).toHaveBeenCalled());
  expect(cli.argsOf()).toContain(save);
});
