// The simulated CLI's earned-enforcement samples: one stopped action in the recorded conversation, with the
// two interruptions its checks issued (`checks wrong` marks them), and a safety check whose mode the
// developer's own answers moved. Simulated, so nothing here is recorded or sent anywhere.
import reviewGolden from "../../cli/__fixtures__/checks__review.json.golden?raw";
export const ruleReview = reviewGolden.trim();
const reviewItem = JSON.parse(ruleReview).items[0] as { decision_id: string; rule_id: string };

type Doc = Record<string, unknown>;

/** The stopped write the sample conversation gains, and the interruptions its checks issued for it. */
export const SAMPLE_BLOCK_ID = `a1_${"b".repeat(64)}`;
const SAFETY_OCCURRENCE = "5f0c1a7e9b3d4e2f8a6c0d1b2e3f4a5b";
const RULE_OCCURRENCE = "a1b2c3d4e5f60718293a4b5c6d7e8f90";
const OCCURRENCES = [
  { occurrence_id: SAFETY_OCCURRENCE, check: "safety", rule: "sensitive_files.env_file", action: "block" },
  { occurrence_id: RULE_OCCURRENCE, check: "rules", rule: "keep-legacy-api-frozen", action: "ask" },
];
const marked = new Set<string>();

/** A check whose mode the sample answers moved, as `safety show` reports it. */
const movedCheck = "dangerous_commands";
const movedNote = "dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days";

const item = (at: string) => ({
  activity_id: SAMPLE_BLOCK_ID, kind: "tool", source: "hook", title: "Tool: Write", tool: "Write",
  preview: '{"file_path":"/workspace/openbox/.env","content":"OPENBOX_DEBUG=1\\n"}',
  thread_id: "native", turn_id: "turn-1", occurred_at: at, recorded_at: at,
  governance: [{ verdict: "BLOCK", source: "safety", applied: "block", emitted: true, refused: true, write_state: "complete" }],
  execution: "prevented", delivery: ["recorded_local"], evidence_count: 1,
  content_availability: { input: { state: "captured", redacted: false, truncated: false }, reason: { state: "captured", redacted: false, truncated: false } },
  provenance: {}, status: "blocked",
});

/** The conversation, with the stopped write inside its first turn, half a minute after that turn's first action. */
export function withSampleBlock(text: string): string {
  const doc = JSON.parse(text) as { items: Doc[]; groups: Doc[] };
  const group = doc.groups.find((g) => g.kind === "turn");
  const first = doc.items.find((i) => !i.marker);
  if (!group || !first) return text;
  const at = new Date(Date.parse(first.recorded_at as string) + 30_000).toISOString();
  (group.activity_ids as string[]).push(SAMPLE_BLOCK_ID);
  const summary = group.summary as Record<string, number>;
  group.summary = { ...summary, actions: (summary.actions ?? 0) + 1, blocked: (summary.blocked ?? 0) + 1 };
  doc.items.push(item(at));
  return JSON.stringify(doc);
}

/** The stopped write's own read, in the snapshot the list was read at: what it tried, why it was stopped, and its
 *  interruptions, answered or not. */
export function sampleBlockActivity(text: string, snapshot: string): string {
  const doc = JSON.parse(text) as Doc & { activity: Doc };
  const stopped = item(doc.activity.recorded_at as string);
  return JSON.stringify({
    ...doc, snapshot, activity: stopped, checks: stopped.governance, facts: [], evidence: [], usage: [], timing: [], representation_truncated: { input: false },
    content: {
      input: { state: "captured", value: stopped.preview, redacted: false, truncated: false },
      reason: { state: "captured", value: "A safety check protects .env files: this write would have put a setting into one.", redacted: false, truncated: false },
    },
    occurrences: OCCURRENCES.map((o) => ({ ...o, marked_wrong: marked.has(o.occurrence_id) })),
  });
}

const RECORDED = "OpenBox: marked wrong. The answer is in your local record and the next corpus export; nothing left this machine.";

/** `checks wrong <id> [--reason=<text>]`: the CLI's own sentences. The safety check's answer also moves it back to monitor. */
export function checksWrong(args: string[]): string[] {
  const id = args.find((a, i) => i > 1 && !a.startsWith("-"));
  const occurrence = OCCURRENCES.find((o) => o.occurrence_id === id);
  const line = (value: Doc) => JSON.stringify({ schema_version: 1, event: "result", ok: true, ...value });
  if (id === reviewItem.decision_id) {
    const already = marked.has(id);
    marked.add(id);
    return [line({ occurrence_id: id, check: "safety", rule: reviewItem.rule_id, already, text: RECORDED })];
  }
  if (!occurrence) return [JSON.stringify({ schema_version: 1, event: "error", code: "failed", message: `no interruption ${id ?? ""} in the local record; \`openbox checks report --json\` lists them` })];
  const base = { occurrence_id: occurrence.occurrence_id, check: occurrence.check, rule: occurrence.rule };
  if (marked.has(occurrence.occurrence_id)) return [line({ ...base, already: true, text: "OpenBox: this was already marked wrong; nothing was recorded again." })];
  marked.add(occurrence.occurrence_id);
  if (occurrence.check !== "safety") return [line({ ...base, text: RECORDED })];
  return [line({ ...base, change: "demoted", text: `${RECORDED}\n${movedNote}; openbox safety set ${movedCheck} <mode> pins it.` })];
}

/** `safety show`, with the moved check reading as the CLI reports one: mode, source and the numbers behind it. */
export function withMeasuredCheck(text: string): string {
  const doc = JSON.parse(text) as { checks: Doc[] };
  return JSON.stringify({ ...doc, checks: doc.checks.map((c) => (c.check === movedCheck ? { ...c, mode: "monitor", source: "measured", measured: movedNote } : c)) });
}
