import { describe, expect, it } from "vitest";
import { action, activityDoc, activityId, listDoc, turn } from "../testing/timeline-documents";
import { isTimeline, type TimelineListDoc, type TimelineTurnGroup } from "./timeline-types";

const AT = "2026-11-18T16:16:00Z";
const items = [action(1, AT, "Bash", '{"command":"ls"}', "ok")];

/** A list document whose one turn carries `fields` over a plain captured prompt, a message and a reply. */
function withTurn(fields: Partial<TimelineTurnGroup> = {}): TimelineListDoc {
  const base = turn(items, {
    prompt: { state: "captured", text: "Tidy the timeline" },
    entries: [
      { kind: "message", at: AT, activity_id: activityId(10), text: "Looking" },
      { kind: "reply", at: "2026-11-18T16:18:00Z", activity_id: activityId(11), text: "Done" },
    ],
  });
  return listDoc([{ ...base, ...fields }], items);
}

it("accepts only known withholding reasons on unrecorded input", () => {
  const doc = activityDoc(items[0]!, { input: { state: "not_recorded", withheld_reason: "redaction_failed" } });
  expect(isTimeline(doc)).toBe(true);
  expect(isTimeline({ ...doc, content: { input: { state: "not_recorded", withheld_reason: "arbitrary text" } } })).toBe(false);
  expect(isTimeline({ ...doc, content: { input: { state: "capture_disabled", withheld_reason: "redaction_failed" } } })).toBe(false);
});

it("accepts explicit archive provenance on a restored timeline", () => {
  expect(isTimeline({ ...withTurn(), archived: true, backup_id: "backup-01" })).toBe(true);
  expect(isTimeline({ ...withTurn(), archived: true })).toBe(false);
  expect(isTimeline({ ...withTurn(), backup_id: "backup-01" })).toBe(false);
  expect(isTimeline({ ...withTurn(), archived: true, backup_id: "/unexpected/path" })).toBe(false);
});

describe("timeline list: cut text and omitted messages", () => {
  it("accepts a document from an older CLI that names none of them", () => {
    expect(isTimeline(withTurn())).toBe(true);
  });

  it("accepts a cut prompt, message and reply, the prompt's activity and the omitted count", () => {
    const doc = withTurn({
      prompt: { state: "captured", activity_id: activityId(9), text: "Tidy", truncated: true },
      entries: [
        { kind: "message", at: AT, activity_id: activityId(10), text: "Looking", truncated: true },
        { kind: "reply", at: "2026-11-18T16:18:00Z", activity_id: activityId(11), text: "Done", truncated: true },
      ],
      omitted_messages: 10,
    });
    expect(isTimeline(doc)).toBe(true);
    // A prompt whose text is not shown still names its activity.
    expect(isTimeline(withTurn({ prompt: { state: "withheld", activity_id: activityId(9) } }))).toBe(true);
  });

  it("rejects malformed values for the new fields", () => {
    const bad: Partial<TimelineTurnGroup>[] = [
      { prompt: { state: "captured", text: "Tidy", activity_id: "native-id" } },
      { prompt: { state: "captured", text: "Tidy", truncated: "yes" as unknown as boolean } },
      // Only a captured prompt's text can have been cut.
      { prompt: { state: "withheld", truncated: true } },
      { entries: [{ kind: "reply", at: AT, activity_id: activityId(11), text: "Done", truncated: 1 as unknown as boolean }] },
      { omitted_messages: 0 },
      { omitted_messages: -1 },
      { omitted_messages: 1.5 },
    ];
    for (const fields of bad) expect(isTimeline(withTurn(fields)), JSON.stringify(fields)).toBe(false);
  });
});

describe("timeline activity: occurrences", () => {
  const occurrence = { occurrence_id: "0123456789abcdef0123456789abcdef", check: "safety", rule: "dangerous_commands.rm_rf", action: "block", marked_wrong: false };
  const read = (occurrences?: unknown) => ({ ...activityDoc(items[0]!), ...(occurrences === undefined ? {} : { occurrences }) });

  it("accepts a document without them, with none, and with up to eight", () => {
    expect(isTimeline(read())).toBe(true);
    expect(isTimeline(read([]))).toBe(true);
    expect(isTimeline(read([occurrence, { ...occurrence, occurrence_id: "b", action: "ask", marked_wrong: true }]))).toBe(true);
    expect(isTimeline(read(Array.from({ length: 8 }, (_, i) => ({ ...occurrence, occurrence_id: `o${i}` }))))).toBe(true);
    expect(isTimeline(read(Array.from({ length: 9 }, (_, i) => ({ ...occurrence, occurrence_id: `o${i}` }))))).toBe(false);
  });

  it("rejects a malformed occurrence", () => {
    for (const bad of [
      { ...occurrence, occurrence_id: "" }, { ...occurrence, occurrence_id: "x".repeat(129) }, { ...occurrence, check: "" }, { ...occurrence, rule: "r".repeat(257) },
      { ...occurrence, action: "" }, { ...occurrence, marked_wrong: "no" }, { ...occurrence, extra: 1 }, { check: "safety" }, "nope",
    ]) expect(isTimeline(read([bad])), JSON.stringify(bad)).toBe(false);
    expect(isTimeline(read({ not: "a list" }))).toBe(false);
  });

  it("is not accepted on another mode", () => {
    expect(isTimeline({ ...withTurn(), occurrences: [] })).toBe(false);
  });
});

describe("timeline item: snapshot_partial", () => {
  const withPartial = (value: unknown) => {
    const partial = [action(1, AT, "Bash", '{"command":"git reset --hard"}', "ok", { snapshot: { id: "3fa9c1d2b4e6", files: 3 }, snapshot_partial: value as boolean })];
    return listDoc([turn(partial, {})], partial);
  };
  it("accepts a boolean and an item without it, and rejects anything else", () => {
    expect(isTimeline(withPartial(true))).toBe(true);
    expect(isTimeline(withPartial(undefined))).toBe(true);
    expect(isTimeline(withPartial("yes"))).toBe(false);
    expect(isTimeline(withPartial(1))).toBe(false);
  });
});

describe("timeline item: hold decisions", () => {
  const withDecision = (decision: unknown) => {
    const held = [action(1, AT, "Bash", '{"command":"printf held"}', "blocked", {
      hold_outcome: { source: "catalyst", retry_execution: "not_observed", decision } as never,
    })];
    return listDoc([turn(held, {})], held);
  };
  it("accepts the coding agent's review and the developer's chat answer, with a protection bypass", () => {
    expect(isTimeline(withDecision({ actor: "coding_agent", outcome: "agent_proceed_once" }))).toBe(true);
    expect(isTimeline(withDecision({ actor: "developer", outcome: "developer_allow_once", protection_bypass: true }))).toBe(true);
    expect(isTimeline(withDecision({ actor: "developer", outcome: "developer_declined" }))).toBe(true);
    for (const confirmation of ["system_prompt", "unverified_chat"])
      expect(isTimeline(withDecision({ actor: "developer", outcome: "developer_allow_once", confirmation }))).toBe(true);
  });
  it("rejects an answer attributed to the wrong actor or a malformed bypass mark", () => {
    expect(isTimeline(withDecision({ actor: "coding_agent", outcome: "developer_allow_once" }))).toBe(false);
    expect(isTimeline(withDecision({ actor: "developer", outcome: "agent_proceed_once" }))).toBe(false);
    expect(isTimeline(withDecision({ actor: "developer", outcome: "developer_allow_once", protection_bypass: "yes" }))).toBe(false);
    expect(isTimeline(withDecision({ actor: "developer", outcome: "developer_allow_once", confirmation: "probably" }))).toBe(false);
    expect(isTimeline(withDecision({ actor: "coding_agent", outcome: "agent_proceed_once", confirmation: "system_prompt" }))).toBe(false);
  });
});
