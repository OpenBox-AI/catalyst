// @vitest-environment jsdom
import { fireEvent, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { fakeCli, renderWith } from "../../testing/harness";
import { action, activityId, listDoc, TIMELINE_REF, TIMELINE_SNAPSHOT, turn } from "../../testing/timeline-documents";
import RecordedHistory from "./RecordedHistory";

const base = `timeline --session-ref ${TIMELINE_REF}`;
const newest = `${base} --from-end`;
const at = "2026-11-18T23:00:00Z";
const reply = (value: unknown) => ({ lines: [JSON.stringify(value)] });
const props = { sessionRef: TIMELINE_REF, tool: "codex", onTimeline: vi.fn() };

it("reads earlier records against the same snapshot and rejoins a split turn once", async () => {
  const a = action(1, at, "Read", "README.md", "ok");
  const b = action(2, at, "Bash", "echo [redacted]", "unknown", {
    execution: "unreported", content_availability: { input: { state: "captured", redacted: true, truncated: false } },
  });
  const entries = [{ kind: "reply" as const, activity_id: activityId(3), at, text: "Recorded reply", truncated: true }];
  const cli = fakeCli({
    [newest]: reply(listDoc([turn([b], { continued_before: true, entries })], [b],
      { page: { size: 25, total: 2, next_cursor: "", previous_cursor: "earlier" } })),
    [`${base} --snapshot ${TIMELINE_SNAPSHOT} --cursor earlier`]: reply(listDoc([turn([a], { continued_after: true, entries })], [a])),
  });
  renderWith(<RecordedHistory {...props} />, cli);
  expect(await screen.findByText(/Private details hidden · Unknown · We don’t know whether it ran/)).toBeTruthy();
  expect(screen.queryByText("Tidy the timeline")).toBeNull();
  fireEvent.click(screen.getByText("Load earlier history"));
  expect(await screen.findByText("Tidy the timeline")).toBeTruthy();
  expect(screen.getByText("Recorded reply")).toBeTruthy();
  expect(screen.getByText("Message shortened")).toBeTruthy();
  expect(screen.getAllByRole("code").map(el => el.textContent)).toEqual(["README.md", "echo [redacted]"]);
});

it("never substitutes the goal for withheld text and marks omissions", async () => {
  const group = { ...turn([], { prompt: { state: "withheld" }, goal: "Private goal" }), omitted_messages: 3 };
  renderWith(<RecordedHistory {...props} />, fakeCli({ [newest]: reply(listDoc([group], [])) }));
  expect(await screen.findByText("Prompt withheld")).toBeTruthy();
  expect(screen.queryByText("Private goal")).toBeNull();
  expect(screen.getByText(/Messages omitted from this view · 3/)).toBeTruthy();
  fireEvent.click(screen.getByText("View timeline"));
  expect(props.onTimeline).toHaveBeenCalledOnce();
});

it("rejects history from another session", async () => {
  const wrong = listDoc([turn([])], [], { session_ref: `sref1_${"b".repeat(64)}` });
  renderWith(<RecordedHistory {...props} />, fakeCli({ [newest]: reply(wrong) }));
  expect(await screen.findByText("Refresh")).toBeTruthy();
  expect(screen.queryByText("Tidy the timeline")).toBeNull();
});

it("provides a timeline path when the conversation is empty", async () => {
  renderWith(<RecordedHistory {...props} />, fakeCli({ [newest]: reply(listDoc([], [])) }));
  expect(await screen.findByText(/No recorded conversation/)).toBeTruthy();
  expect(screen.getByText("View timeline")).toBeTruthy();
});

it("shows recorded stops and missing reviews in time order even without a prompt", async () => {
  const group = turn([], { prompt: { state: "none" }, entries: [
    { kind: "could_not_review", activity_id: activityId(2), at: "2026-11-18T23:01:00Z", flagged: 2, reason: "review_unavailable" },
    { kind: "stop", activity_id: activityId(1), at, question: "Which files changed?", reached: false },
  ] });
  renderWith(<RecordedHistory {...props} />, fakeCli({ [newest]: reply(listDoc([group], [])) }));
  const notes = await screen.findAllByRole("note");
  expect(notes[0]?.textContent).toContain("Which files changed?");
  expect(notes[0]?.textContent).toContain("The request did not reach Codex.");
  expect(notes[1]?.textContent).toContain("Catalyst could not review 2 flagged changes");
  expect(notes[1]?.textContent).toContain("review unavailable");
  expect(screen.queryByText(/No recorded conversation/)).toBeNull();
});

it("retains messages in a continued turn with no loaded tool calls", async () => {
  const group = turn([], { continued_before: true, entries: [
    { kind: "message", activity_id: activityId(1), at, text: "Reviewing the files" },
    { kind: "reply", activity_id: activityId(2), at, text: "Review complete" },
  ] });
  renderWith(<RecordedHistory {...props} />, fakeCli({ [newest]: reply(listDoc([group], [])) }));
  expect(await screen.findByText("Reviewing the files")).toBeTruthy();
  expect(screen.getByText("Review complete")).toBeTruthy();
  expect(screen.queryByText("Tidy the timeline")).toBeNull();
});
