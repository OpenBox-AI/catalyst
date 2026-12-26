// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import type { TimelineDecisions, TimelineListDoc } from "../cli/timeline-types";
import { fakeCli, renderWith } from "../testing/harness";
import { action, listDoc, TIMELINE_REF, TIMELINE_SNAPSHOT, turn } from "../testing/timeline-documents";
import SessionTimeline, { type TimelineView } from "./SessionTimeline";

const ran = action(1, "2026-11-18T16:01:00Z", "Bash", '{"command":"pwd"}', "ok");
const stopped = action(2, "2026-11-18T16:02:00Z", "Bash", '{"command":"rm -rf old"}', "blocked");
const page = (items: (typeof ran)[], decisions?: TimelineDecisions): TimelineListDoc =>
  listDoc(items.length ? [turn(items)] : [], items, { session: { instruction_files: [], ...(decisions && { decisions }) } });
const reply = (value: unknown) => ({ lines: [JSON.stringify(value)] });
const newest = `timeline --session-ref ${TIMELINE_REF} --from-end`;
const outcome = (name: string) => `timeline --session-ref ${TIMELINE_REF} --snapshot ${TIMELINE_SNAPSHOT} --from-end --outcome ${name}`;

function Host() {
  const [view, setView] = useState<TimelineView>("all");
  return <SessionTimeline sessionRef={TIMELINE_REF} provider="claude-code" view={view} onViewChange={setView} />;
}
const summary = () => screen.findByRole("group", { name: "Catalyst decisions in this session" });

describe("the session's decision summary", () => {
  it("opens the records that a number counts, and goes back", async () => {
    const decisions = { questions: 0, corrected: 1, stopped: 1 };
    const cli = fakeCli({
      [newest]: reply(page([ran, stopped], decisions)),
      [outcome("stopped")]: reply(page([stopped], decisions)),
      [`timeline --session-ref ${TIMELINE_REF} --snapshot ${TIMELINE_SNAPSHOT} --from-end`]: reply(page([ran, stopped], decisions)),
    });
    renderWith(<Host />, cli);
    const group = await summary();
    expect(group.textContent).toContain("One action can be in more than one number.");
    // There is nothing to open behind a 0.
    expect(within(group).queryByRole("button", { name: /Questions asked/ })).toBeNull();
    expect(within(group).getByText(/Questions asked/).textContent).toBe("Questions asked 0");
    fireEvent.click(within(group).getByRole("button", { name: "Actions stopped 1" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe(outcome("stopped")));
    expect(await screen.findByRole("button", { name: /rm -rf old/ })).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("button", { name: /pwd/ })).toBeNull());
    const open = within(await summary()).getByRole("button", { name: "Actions stopped 1" });
    expect(open.getAttribute("aria-pressed")).toBe("true");
    fireEvent.click(open);
    expect(await screen.findByRole("button", { name: /pwd/ })).toBeTruthy();
  });

  it("leaves out a number that was not recorded", async () => {
    renderWith(<Host />, fakeCli({ [newest]: reply(page([stopped], { questions: 1, stopped: 1 })) }));
    const group = await summary();
    expect(within(group).getByRole("button", { name: "Questions asked 1" })).toBeTruthy();
    expect(group.textContent).not.toMatch(/correct/i);
  });

  it("shows nothing for a session with no recorded numbers", async () => {
    const cli = fakeCli({ [newest]: reply(page([ran])) });
    renderWith(<Host />, cli);
    await screen.findByRole("button", { name: /pwd/ });
    expect(screen.queryByRole("group", { name: "Catalyst decisions in this session" })).toBeNull();
  });

  it("shows only the counts of a private session", async () => {
    renderWith(<Host />, fakeCli({ [newest]: reply(page([stopped], { questions: 1, corrected: 0, stopped: 2, private: true })) }));
    const group = await summary();
    expect(within(group).queryAllByRole("button")).toHaveLength(0);
    expect(group.textContent).toContain("Actions stopped 2");
    expect(group.textContent).toContain("only the counts are shown");
  });
});
