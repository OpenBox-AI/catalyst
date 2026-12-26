// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useApp } from "../../app-context";
import { fakeCli, renderWith } from "../../testing/harness";
import PlanReview from "./PlanReview";
import type { Conversation } from "./store";

afterEach(cleanup);
const row: Conversation = {
  mode: "plan", run: "a", generation: 1, folder: { kind: "project", path: "/project", project: "key" },
  provider: "codex", messages: [{ turn: "one", text: "Propose", skill: false }],
  sequence: 2, scroll: {}, draft: { text: "" }, events: [
    { type: "text", run: "a", generation: 1, turn: "one", sequence: 1, text: "Original plan" },
    { type: "completed", run: "a", generation: 1, turn: "one", sequence: 2, text: "" },
  ],
};

it("requires explicit approval and forwards exactly the edited text", async () => {
  const approve = vi.fn().mockResolvedValue("new");
  const started = vi.fn();
  function Harness() {
    const { workspace } = useApp();
    workspace.executePlan = approve;
    return <PlanReview row={row} onStarted={started} />;
  }
  renderWith(<Harness />, fakeCli({}));
  const editor = screen.getByRole<HTMLTextAreaElement>("textbox", { name: "Plan" });
  expect(editor.value).toBe("Original plan");
  fireEvent.change(editor, { target: { value: "Edited plan\n" } });
  expect(approve).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Approve and start" }));
  await waitFor(() => expect(started).toHaveBeenCalledWith("new"));
  expect(approve).toHaveBeenCalledWith("a", "one", "Edited plan\n");
});

it.each<Partial<Conversation>>([{ mode: "ask" }, { mode: "execute" }, { turn: "next" }, { gap: true }, { events: [] },
  { queue: [{ id: "next", draft: { text: "Follow up" } }] }, { pending: "pending" }, { disconnected: true }, { error: "failed" }])(
  "withholds approval for ineligible state %o", change => {
    renderWith(<PlanReview row={{ ...row, ...change }} />, fakeCli({}));
    expect(screen.queryByRole("button", { name: "Approve and start" })?.hasAttribute("disabled") ?? true).toBe(true);
  });
