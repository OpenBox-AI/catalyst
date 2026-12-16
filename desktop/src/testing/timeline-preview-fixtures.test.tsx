// @vitest-environment jsdom
import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { isTimeline, type TimelineActivityDoc, type TimelineListDoc, type TimelineTurnGroup } from "../cli/timeline-types";
import SessionActivityList from "../screens/SessionActivityList";
import { agentOf } from "../screens/timeline-actions";
import { prependOlder } from "../screens/timeline-pages";
import { CUT_TEXT, PREVIEW_SESSION_COUNT, previewTimelineLines, SESSION_RULE_BLOCK, TEXT_CAPS } from "./timeline-preview-fixtures";

const ROOT = "/workspace/example-workspace";
const ref = (n: number) => `sref1_${n.toString(16).padStart(64, "0")}`;
function read<T>(index: number, ...flags: string[]): T {
  const lines = previewTimelineLines(["timeline", "--session-ref", ref(index + 1), ...flags], flags.includes("--query-stdin") ? '{"query":"tour"}' : undefined, { index, root: ROOT });
  expect(lines, flags.join(" ")).toBeDefined();
  const doc: unknown = JSON.parse(lines![0]!);
  expect(isTimeline(doc), flags.join(" ")).toBe(true);
  return doc as T;
}
function pages(index: number, ...flags: string[]): TimelineListDoc[] {
  const out = [read<TimelineListDoc>(index, ...flags)];
  while (out.at(-1)!.page.next_cursor) out.push(read<TimelineListDoc>(index, "--snapshot", out[0]!.snapshot, "--cursor", out.at(-1)!.page.next_cursor, ...flags));
  return out;
}
/** The whole conversation as the app builds it: the newest page, then each older one stitched above it. */
function scrolledBack(index: number, ...flags: string[]): TimelineListDoc {
  let doc = read<TimelineListDoc>(index, "--from-end", ...flags);
  while (doc.page.previous_cursor) doc = prependOlder(read<TimelineListDoc>(index, "--snapshot", doc.snapshot, "--cursor", doc.page.previous_cursor, ...flags), doc);
  return doc;
}
/** The text the app itself writes: everything except what the developer and the agent wrote. */
const RECORDED = '[data-slot="prompt"], [data-slot="goal"], [data-slot="agent-text"], [data-slot="action-target"]';
function appText(container: HTMLElement): string {
  const walker = document.createTreeWalker(container, NodeFilter.SHOW_TEXT);
  let text = "";
  for (let node = walker.nextNode(); node; node = walker.nextNode()) if (!node.parentElement?.closest(RECORDED)) text += `${node.textContent} `;
  return text;
}
const ABSENT = ["Recorded observation", "Not recorded", "Result unavailable", "No result recorded", "Observations without a known turn", "The provider did not report", "evidence records", "Usage:", "Evidence", "Preserve evidence", "null", "undefined"];

describe("timeline preview fixtures", () => {
  it("serves the three approved preview sessions as valid conversation pages", () => {
    expect(PREVIEW_SESSION_COUNT).toBe(3);
    const [finops, planning, shortSession] = [0, 1, 2].map((index) => pages(index));
    expect(finops!.flatMap((p) => p.items)).toHaveLength(61);
    expect(planning!.length).toBeGreaterThan(5);
    expect(shortSession).toHaveLength(1);
    const first = finops![0]!;
    expect(first.session_ref).toBe(ref(1));
    expect(first.session.instruction_files).toHaveLength(12);
    expect(first.groups[0]).toMatchObject({ kind: "marker" });
    const turn = first.groups[1] as TimelineTurnGroup;
    expect(turn.prompt).toMatchObject({ state: "captured", text: "Review the example project and summarize the results." });
    expect(turn.summary).toEqual({ actions: 59, blocked: 1, failed: 2, denied: 0, stops: 1 });
    expect(turn.entries.some((e) => e.kind === "stop" && e.question === "a change it could not read")).toBe(true);
    // A turn split across pages carries the same group fields on each.
    for (const page of finops!.slice(1)) {
      const continued = page.groups.find((g): g is TimelineTurnGroup => g.kind === "turn")!;
      expect(continued.summary).toEqual(turn.summary);
      expect(continued.continued_before).toBe(true);
    }
    for (const page of [...finops!, ...planning!, ...shortSession!]) expect(page.items.length).toBeLessThanOrEqual(25);
  });

  it("opens every action as a valid detail with what was captured", () => {
    for (const index of [0, 1, 2]) {
      for (const page of pages(index)) {
        for (const item of page.items.filter((i) => !i.marker)) {
          const detail = read<TimelineActivityDoc>(index, "--snapshot", page.snapshot, "--activity-id", item.activity_id);
          expect(detail.activity).toEqual(item);
          expect(detail.content.input?.state).toBe("captured");
        }
      }
    }
    const raw = read<{ mode: string }>(0, "--snapshot", "visual_snapshot", "--raw");
    expect(raw.mode).toBe("raw");
    expect(read<{ mode: string; valid: boolean }>(0, "--check-snapshot", "visual_snapshot")).toMatchObject({ mode: "snapshot", valid: true });
  });

  it("carries one block by the session's own rules whose detail has the reason OpenBox gave", () => {
    const items = pages(1).flatMap((p) => p.items);
    const blocked = items.filter((i) => i.governance.some((g) => g.source === "local_constraints" && g.verdict === "deny"));
    expect(blocked).toHaveLength(1);
    const item = blocked[0]!;
    expect(item).toMatchObject({ status: "blocked", execution: "prevented", tool: "Write", preview: `{"file_path":"${ROOT}/.env","content":"OPENBOX_DEBUG=1\\n"}` });
    const detail = read<TimelineActivityDoc>(1, "--snapshot", "visual_snapshot", "--activity-id", item.activity_id);
    expect(detail.content.reason).toEqual({ state: "captured", value: SESSION_RULE_BLOCK.item.reason, redacted: false, truncated: false });
    expect(detail.checks).toEqual([{ verdict: "deny", source: "local_constraints", applied: "deny", emitted: true, refused: true, write_state: "complete" }]);
    // It sits between the turn's recorded actions and is counted in the turn's summary.
    const turn = pages(1).flatMap((p) => p.groups).find((g): g is TimelineTurnGroup => g.kind === "turn" && g.turn_id === `turn-${SESSION_RULE_BLOCK.turn + 1}`)!;
    expect(turn.summary).toMatchObject({ actions: 61, blocked: 3 });
    const inTurn = items.filter((i) => i.turn_id === turn.turn_id);
    expect(inTurn).toHaveLength(61);
    expect(inTurn[SESSION_RULE_BLOCK.after + 1]).toBe(item);
    expect(inTurn.map((i) => i.occurred_at)).toEqual([...inTurn.map((i) => i.occurred_at)].sort());
    // No other session gains it.
    for (const index of [0, 2]) expect(pages(index).flatMap((p) => p.items).some((i) => i.governance.some((g) => g.source === "local_constraints" && g.verdict === "deny"))).toBe(false);
  });

  it("carries one turn of text the CLI's caps cut, whose details serve the full stored text", () => {
    // ASCII, single-spaced lines, no trailing space and no run of blank lines: cleaning changes none of
    // it, so the CLI's cut is a plain byte slice and the expectations below are exact.
    for (const text of [CUT_TEXT.prompt, CUT_TEXT.message, CUT_TEXT.reply]) {
      expect(/^[\x20-\x7e\n]+$/.test(text)).toBe(true);
      expect(text).not.toMatch(/ {2}| \n|\n{3}/);
    }
    expect(CUT_TEXT.prompt.length).toBeGreaterThan(TEXT_CAPS.prompt);
    expect(CUT_TEXT.prompt.length).toBeLessThanOrEqual(TEXT_CAPS.detail);
    expect(CUT_TEXT.message.length).toBeGreaterThan(TEXT_CAPS.message);
    expect(CUT_TEXT.reply.length).toBeGreaterThan(TEXT_CAPS.detail);
    const [page, ...more] = pages(CUT_TEXT.session);
    expect(more).toHaveLength(0);
    const cut = page!.groups.find((g): g is TimelineTurnGroup => g.kind === "turn" && g.turn_id === "turn-2")!;
    const detail = (id: string, ...flags: string[]) => read<TimelineActivityDoc>(CUT_TEXT.session, "--snapshot", page!.snapshot, "--activity-id", id, ...flags);
    // The prompt: whitespace collapsed and cut at the prompt cap; its own activity holds all of it.
    expect(cut.prompt).toMatchObject({ state: "captured", truncated: true, text: CUT_TEXT.prompt.split(/\s+/).join(" ").slice(0, TEXT_CAPS.prompt) });
    const prompt = detail(cut.prompt.activity_id!);
    expect(prompt.activity).toMatchObject({ kind: "prompt", title: "Prompt submitted", turn_id: "turn-2" });
    expect(prompt.content.prompt?.value).toBe(CUT_TEXT.prompt);
    expect(prompt.representation_truncated).toBeUndefined();
    // The earliest 50 messages, the rest counted; one cut at the message cap, the others whole.
    const messages = cut.entries.filter((e) => e.kind === "message");
    expect(messages).toHaveLength(TEXT_CAPS.messages);
    expect(cut.omitted_messages).toBe(CUT_TEXT.omitted);
    const [long, ...short] = [messages.find((e) => e.truncated)!, ...messages.filter((e) => !e.truncated)];
    expect(short).toHaveLength(TEXT_CAPS.messages - 1);
    expect(short.every((e) => !("truncated" in e))).toBe(true);
    expect(long.text).toBe(CUT_TEXT.message.slice(0, TEXT_CAPS.message));
    expect(detail(long.activity_id).content.message?.value).toBe(CUT_TEXT.message);
    // The reply: cut at the reply cap in the list, at the bounded body in its detail, whole with --bodies.
    const reply = cut.entries.find((e) => e.kind === "reply")!;
    expect(reply).toMatchObject({ truncated: true, text: CUT_TEXT.reply.slice(0, TEXT_CAPS.reply) });
    const bounded = detail(reply.activity_id);
    expect(bounded.activity).toMatchObject({ kind: "model", turn_id: "turn-2" });
    expect(bounded.content.output?.value).toBe(CUT_TEXT.reply.slice(0, TEXT_CAPS.detail));
    expect(bounded.representation_truncated).toEqual({ output: true });
    const whole = detail(reply.activity_id, "--bodies");
    expect(whole.content.output?.value).toBe(CUT_TEXT.reply);
    expect(whole.representation_truncated).toBeUndefined();
    // No other session gains cut text.
    for (const index of [0, 1]) {
      const groups = pages(index).flatMap((p) => p.groups).filter((g): g is TimelineTurnGroup => g.kind === "turn");
      expect(groups.some((g) => g.prompt.truncated || g.omitted_messages || g.entries.some((e) => "truncated" in e))).toBe(false);
    }
  });

  it("shows the cut turn's prompt on one line, opening its own activity, where it reads in full", () => {
    const onSelect = vi.fn();
    render(<SessionActivityList document={scrolledBack(CUT_TEXT.session)} agent={agentOf("claude-code")} projectRoot={ROOT} filter={null} selected={null} onSelect={onSelect} />);
    // A log, not a chat: the agent's messages and replies stay in the detail.
    expect(screen.queryByRole("button", { name: "Show full text" })).toBeNull();
    const divider = screen.getAllByRole("button").find((b) => b.querySelector('[data-slot="prompt"]')?.textContent?.includes(CUT_TEXT.prompt.split(/\s+/).slice(0, 4).join(" ")));
    expect(divider).toBeTruthy();
    const full = within(divider!.closest('[data-slot="turn"]') as HTMLElement).getByRole("button", { name: "Full Prompt" });
    fireEvent.click(full);
    expect(onSelect).toHaveBeenCalledWith(expect.objectContaining({ label: "Your prompt" }), full);
  });

  it("filters to what needs attention and to a search the way the CLI does", () => {
    const attention = pages(1, "--attention").flatMap((p) => p.items);
    expect(attention.length).toBeGreaterThan(0);
    expect(attention.every((i) => i.status && i.status !== "ok")).toBe(true);
    const turnsWithStops = pages(1, "--attention").flatMap((p) => p.groups).filter((g): g is TimelineTurnGroup => g.kind === "turn" && g.entries.some((e) => e.kind === "stop"));
    expect(turnsWithStops.length).toBeGreaterThan(0);
    const found = pages(0, "--query-stdin").flatMap((p) => p.items);
    expect(found.length).toBeGreaterThan(0);
    expect(found.every((i) => !i.marker && `${i.tool} ${i.preview}`.toLowerCase().includes("tour"))).toBe(true);
  });

  it("scrolled back from the newest page, each session is the same conversation a forward read gives, one group per turn", () => {
    for (const index of [0, 1, 2]) {
      for (const flags of [[], ["--attention"], ["--query-stdin"]]) {
        const whole = scrolledBack(index, ...flags);
        const forward = pages(index, ...flags);
        expect(whole.items.map((i) => i.activity_id), `${index} ${flags}`).toEqual(forward.flatMap((p) => p.items.map((i) => i.activity_id)));
        const turns = whole.groups.filter((g) => g.kind === "turn").map((g) => g.turn_id);
        expect(new Set(turns).size, `${index} ${flags}`).toBe(turns.length);
        expect(whole.groups.some((g) => g.continued_before || g.continued_after)).toBe(false);
      }
    }
  });

  it("renders every preview session, scrolled back to its start, without an absence line", () => {
    for (const index of [0, 1, 2]) {
      const view = render(<SessionActivityList document={scrolledBack(index)} agent={agentOf("claude-code")} projectRoot={ROOT} filter={null} selected={null} onSelect={() => {}} />);
      for (const button of screen.queryAllByRole("button", { expanded: false })) fireEvent.click(button);
      const written = appText(view.container);
      expect(written.trim()).not.toBe("");
      for (const text of ABSENT) expect(written, `${index}: ${text}`).not.toContain(text);
      expect(view.container.textContent).not.toContain("$ROOT");
      view.unmount();
    }
  });
});
