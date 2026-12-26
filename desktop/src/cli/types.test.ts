import { describe, expect, it } from "vitest";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import { action, activityDoc, activityId, captured, listDoc, markerGroup, markerItem, turn } from "../testing/timeline-documents";
import { isTimeline, timelineSkew, timelineStatuses, type TimelineTurnGroup } from "./types";

const AT = "2026-11-18T16:16:00Z";
function conversation() {
  const items = [action(1, AT, "Bash", '{"command":"ls"}', "ok"), action(2, "2026-11-18T16:17:00Z", "Write", '{"file_path":"a.ts"}', "blocked")];
  const compact = markerItem(3, "2026-11-18T16:20:00Z", { kind: "compact", trigger: "auto" });
  return listDoc([
    turn(items, {
      prompt: { state: "captured", text: "/ak-help now", command: "ak-help", args: "now" }, goal: "Help", model: "claude-opus-5-5",
      entries: [
        { kind: "message", at: AT, activity_id: activityId(10), text: "Looking" },
        { kind: "reply", at: "2026-11-18T16:18:00Z", activity_id: activityId(11), text: "Done" },
        { kind: "stop", at: "2026-11-18T16:18:30Z", activity_id: activityId(12), question: "the write", reached: true },
        { kind: "could_not_review", at: "2026-11-18T16:19:00Z", activity_id: activityId(13), flagged: 2, reason: "stop_hook_active" },
      ],
      summary: { blocked: 1, stops: 1 },
    }),
    markerGroup(compact),
  ], [...items, compact], {}, [{ path: "~/.claude/CLAUDE.md", memory_type: "User" }]);
}

describe("timeline documents", () => {
  const dir = join(__dirname, "__fixtures__");
  const names = readdirSync(dir).filter((name) => name.startsWith("timeline__"));
  it("accepts every CLI timeline document", () => {
    expect(names.length).toBeGreaterThanOrEqual(13);
    for (const name of names) {
      const doc = JSON.parse(readFileSync(join(dir, name), "utf8"));
      if (name.startsWith("timeline__error-")) {
        expect(doc).toMatchObject({ schema_version: 1, event: "error" });
        expect(isTimeline(doc)).toBe(false);
      } else expect(isTimeline(doc), name).toBe(true);
    }
  });
  it("rejects missing identities, invalid state, and contradictory modes", () => {
    const doc = conversation();
    expect(isTimeline(doc)).toBe(true);
    expect(isTimeline({ ...doc, schema_version: 2 })).toBe(false);
    expect(isTimeline({ ...doc, projection_version: 1 })).toBe(false);
    expect(isTimeline({ ...doc, projection_version: 3 })).toBe(false);
    expect(isTimeline({ ...doc, session_ref: "native-id" })).toBe(false);
    expect(isTimeline({ ...doc, rows: [] })).toBe(false);
    expect(isTimeline({ ...doc, mode: "raw_fresh" })).toBe(false);
    expect(isTimeline({ ...doc, items: [{ ...doc.items[0], activity_id: undefined }] })).toBe(false);
    expect(isTimeline({ ...doc, items: [{ ...doc.items[0], execution: "accepted" }] })).toBe(false);
    const detail = activityDoc(action(1, AT, "Bash", "ls", "ok"), { input: captured("ls") });
    expect(isTimeline(detail)).toBe(true);
    expect(isTimeline({ ...detail, projection_version: 1 })).toBe(false);
    expect(isTimeline({ ...detail, content: { input: { state: "capture_disabled", value: "private" } } })).toBe(false);
    expect(isTimeline({ ...detail, facts: undefined })).toBe(false);
  });
  it("reads the conversation list and keeps the earlier projection for raw, evidence and snapshot documents", () => {
    for (const name of ["raw", "raw-fresh", "evidence", "snapshot", "turns"]) {
      const doc = JSON.parse(readFileSync(join(dir, `timeline__${name}.json.golden`), "utf8"));
      expect(doc.projection_version, name).toBe(1);
      expect(isTimeline(doc), name).toBe(true);
      expect(isTimeline({ ...doc, projection_version: 2 }), `${name} at the list projection`).toBe(false);
    }
    const doc = conversation();
    // The list no longer carries usage or coverage.
    expect(isTimeline({ ...doc, usage: { scope: "reported", completeness: "unknown" } })).toBe(false);
    expect(isTimeline({ ...doc, coverage: { completeness: "partial", gaps: [] } })).toBe(false);
    expect(isTimeline({ ...doc, session: undefined })).toBe(false);
    expect(isTimeline({ ...doc, session: { instruction_files: [{ path: "" }] } })).toBe(false);
    expect(isTimeline({ ...doc, session: { instruction_files: [], decisions: { questions: 1, stopped: 0, private: true } } })).toBe(true);
    for (const decisions of [{ questions: -1 }, { stopped: "1" }, { private: "yes" }, 3]) {
      expect(isTimeline({ ...doc, session: { instruction_files: [], decisions } }), JSON.stringify(decisions)).toBe(false);
    }
  });
  it("validates every conversation field the list carries", () => {
    const doc = conversation();
    const [first] = doc.groups as TimelineTurnGroup[];
    const withGroup = (patch: Record<string, unknown>) => ({ ...doc, groups: [{ ...first, ...patch }, ...doc.groups.slice(1)] });
    const withItem = (patch: Record<string, unknown>) => ({ ...doc, items: [{ ...doc.items[0], ...patch }, ...doc.items.slice(1)] });
    expect(isTimeline(withGroup({ kind: "chapter" }))).toBe(false);
    expect(isTimeline(withGroup({ prompt: { state: "typed", text: "hi" } }))).toBe(false);
    expect(isTimeline(withGroup({ prompt: { state: "capture_disabled", text: "private" } }))).toBe(false);
    expect(isTimeline(withGroup({ prompt: { state: "withheld", text: "private" } }))).toBe(false);
    // Captured command arguments may come with any prompt state, still within the text cap.
    expect(isTimeline(withGroup({ prompt: { state: "capture_disabled", command: "ak-help", args: "the auth change" } }))).toBe(true);
    expect(isTimeline(withGroup({ prompt: { state: "injected", command: "ak-help", args: "x".repeat((64 << 10) + 1) } }))).toBe(false);
    expect(isTimeline(withGroup({ prompt: { state: "capture_disabled", command: "ak-help" } }))).toBe(true);
    for (const state of ["withheld", "none", "injected", "capture_disabled"]) expect(isTimeline(withGroup({ prompt: { state } })), state).toBe(true);
    expect(isTimeline(withGroup({ entries: [{ kind: "could_not_review", at: AT, activity_id: activityId(9), flagged: 1 }] }))).toBe(true);
    expect(isTimeline(withGroup({ entries: [{ kind: "could_not_review", at: AT, activity_id: activityId(9), flagged: 1, reason: "" }] }))).toBe(false);
    expect(isTimeline(withGroup({ summary: { actions: 1, blocked: 0, failed: 0, denied: 0 } }))).toBe(false);
    expect(isTimeline(withGroup({ entries: [{ kind: "reply", at: AT, activity_id: activityId(9) }] }))).toBe(false);
    expect(isTimeline(withGroup({ entries: [{ kind: "stop", at: AT, activity_id: activityId(9), question: "Why?" }] }))).toBe(false);
    expect(isTimeline(withGroup({ entries: [{ kind: "could_not_review", at: AT, activity_id: activityId(9), flagged: -1, reason: "state_error" }] }))).toBe(false);
    expect(isTimeline(withGroup({ entries: [{ kind: "thought", at: AT, activity_id: activityId(9), text: "hmm" }] }))).toBe(false);
    expect(isTimeline(withItem({ status: "unsupported" }))).toBe(false);
    for (const status of timelineStatuses) expect(isTimeline(withItem({ status })), status).toBe(true);
    expect(isTimeline(withItem({ tool: "" }))).toBe(false);
    expect(isTimeline(withItem({ marker: { kind: "restart" } }))).toBe(false);
    expect(isTimeline(withItem({ marker: { kind: "compact", trigger: "auto" } }))).toBe(true);
    // The goal check after the call: only the states, answers and codes the CLI writes.
    for (const goal_check of [{ state: "queued" }, { state: "answered", goal: "breaks", rules_broken: 2 }, { state: "not_answered", code: "model_unavailable" }]) {
      expect(isTimeline(withItem({ goal_check })), JSON.stringify(goal_check)).toBe(true);
    }
    for (const goal_check of [{ state: "pending" }, { state: "answered", goal: "maybe" }, { state: "answered", rules_broken: 0 }, { state: "not_answered", code: "two words" }, "queued"]) {
      expect(isTimeline(withItem({ goal_check })), JSON.stringify(goal_check)).toBe(false);
    }
    // The snapshot saved before a local destructive command: a twelve-hex id and a file count, nothing else.
    expect(isTimeline(withItem({ snapshot: { id: "3fa9c1d2b4e6", files: 3 } }))).toBe(true);
    for (const snapshot of [{ id: "xyz", files: 3 }, { id: "3fa9c1d2b4e6" }, { id: "3fa9c1d2b4e6", files: -1 }, { id: "3fa9c1d2b4e6", files: 1, path: "/x" }, "3fa9c1d2b4e6"]) {
      expect(isTimeline(withItem({ snapshot })), JSON.stringify(snapshot)).toBe(false);
    }
  });
  it("names the side that is behind when the projections differ", () => {
    const doc = conversation();
    expect(timelineSkew({ ...doc, projection_version: 1 })).toBe("cli");
    expect(timelineSkew({ ...doc, projection_version: 3 })).toBe("app");
    const raw = JSON.parse(readFileSync(join(dir, "timeline__raw.json.golden"), "utf8"));
    expect(timelineSkew({ ...raw, projection_version: 2 })).toBe("app");
    expect(timelineSkew({ schema_version: 1, mode: "list" })).toBe("cli");
  });
  it("preserves CLI-owned producer scopes and validates continuity references", () => {
    for (const name of ["evidence", "raw", "raw-fresh"]) {
      const doc = JSON.parse(readFileSync(join(dir, `timeline__${name}.json.golden`), "utf8"));
      const record = name === "evidence" ? doc.evidence.record : doc.rows[0].record;
      record.session_ref = "sref1_" + "b".repeat(64);
      expect(isTimeline(doc), name).toBe(true);
      record.correlation = { ...record.correlation, session_context_ref: doc.session_ref };
      expect(isTimeline(doc), `${name} continuity`).toBe(true);
      record.correlation.session_context_ref = "native-id";
      expect(isTimeline(doc), `${name} invalid continuity`).toBe(false);
      delete record.correlation.session_context_ref;
      delete record.activity;
      expect(isTimeline(doc), `${name} supporting record`).toBe(true);
      record.session_ref = "native-id";
      expect(isTimeline(doc), `${name} invalid scope`).toBe(false);
    }
  });
});
import { isActivity, isAttention, isPageInfo, isReview, isSafetyShow, isSession, isSessionList, isStatus, isToday, isTracePage } from "./types";

const page = { number: 2, size: 10, total: 27, pages: 3, as_of: "2026-11-11T09:30:00Z" };
const today = { schema_version: 1, date: "2026-11-11", since: "", blocked: [], allowed: [], watched: [] };
const review = { schema_version: 1, window: "7d", since: "", rules: [{ rule: "R", blocked: 1, noisy: false }], settings_file: "" };
const sessions = { schema_version: 1, sessions: [] };

describe("page guards", () => {
  it("accepts absent readable titles and rejects malformed enrichment", () => {
    for (const title of [undefined, "Command could not be read", 42]) {
      expect(isToday({ ...today, blocked_page: page, allowed_page: page, blocked: [{ title }] })).toBe(title !== 42);
      expect(isReview({ ...review, page, rules: [{ ...review.rules[0], last_at: "2026-11-11T09:00:00Z", title }] })).toBe(title !== 42);
    }
  });
  it("accepts well-formed page metadata", () => {
    expect(isPageInfo(page)).toBe(true);
    expect(isTracePage({ schema_version: 1, page })).toBe(true);
  });

  it("refuses page metadata with a missing or mistyped field", () => {
    for (const k of Object.keys(page)) {
      const rest: Record<string, unknown> = { ...page };
      delete rest[k];
      expect(isPageInfo(rest), `without ${k}`).toBe(false);
    }
    expect(isPageInfo({ ...page, total: "27" })).toBe(false);
    expect(isPageInfo(null)).toBe(false);
    expect(isTracePage({ schema_version: 1, ts: "x", stage: "hook" })).toBe(false);
    expect(isTracePage({ page: { ...page, as_of: 1 } })).toBe(false);
  });

  it("accepts list documents with page metadata", () => {
    expect(isToday({ ...today, blocked_page: page, allowed_page: page })).toBe(true);
    expect(isReview({ ...review, page, rules: [{ ...review.rules[0], last_at: "2026-11-11T09:00:00Z" }] })).toBe(true);
    expect(isSessionList({ ...sessions, page })).toBe(true);
  });

  it("refuses list documents without page metadata", () => {
    expect(isToday(today)).toBe(false);
    expect(isToday({ ...today, blocked_page: page })).toBe(false);
    expect(isToday({ ...today, allowed_page: page })).toBe(false);
    expect(isReview({ ...review, rules: [{ ...review.rules[0], last_at: "2026-11-11T09:00:00Z" }] })).toBe(false);
    expect(isReview({ ...review, page })).toBe(false);
    expect(isSessionList(sessions)).toBe(false);
  });

  it("refuses list documents whose page metadata is malformed", () => {
    expect(isToday({ ...today, blocked_page: { number: 1 } })).toBe(false);
    expect(isToday({ ...today, allowed_page: "1" })).toBe(false);
    expect(isReview({ ...review, page: {} })).toBe(false);
    expect(isReview({ ...review, page, rules: [{ ...review.rules[0], last_at: 5 }] })).toBe(false);
    expect(isSessionList({ ...sessions, page: [] })).toBe(false);
  });
});

describe("bounded desktop contract guards", () => {
  it("accepts variable page sizes and strict Attention and Activity shapes", () => {
    const action = { type: "answer", session_ref: `sref1_${"a".repeat(64)}`, question_id: "Q-1" };
    const attention = {
      schema_version: 1,
      as_of: "2026-11-13T04:00:00Z",
      provider_counts: { codex: 7 },
      total_groups: 1,
      total_items: 7,
      groups: [{
        session_ref: action.session_ref, session_id: "s1", provider: "codex", project: "openbox", project_root: "/work/openbox",
        goal: "ship UX", kind: "judged", last_activity: "2026-11-13T04:00:00Z", item_count: 7, remaining_items: 4,
        items: [{ id: `${action.session_ref}:Q-1`, question_id: "Q-1", session_ref: action.session_ref, provider: "codex",
          kind: "judged", summary: "Review", asked_at: "2026-11-13T04:00:00Z", action }],
        route: { type: "open_session", session_ref: action.session_ref },
      }],
      page: { ...page, size: 5, total: 1, pages: 1 },
    };
    expect(isAttention(attention)).toBe(true);
    expect(isAttention({ ...attention, groups: [{ ...attention.groups[0], session_ref: "s1" }] })).toBe(false);
    expect(isAttention({ ...attention, groups: [{ ...attention.groups[0], kind: undefined }] })).toBe(false);

    // A goal-drift pause: Allow one retry carries a D- id and its goal revision; a resolved decision carries its
    // outcome and time together and is only ever opened.
    const withItem = (item: Record<string, unknown>) => ({ ...attention, groups: [{ ...attention.groups[0], items: [{ ...attention.groups[0]!.items[0], ...item }] }] });
    const allow = { type: "allow_drift_once", session_ref: action.session_ref, question_id: "D-1234567890ABCDEF", goal_revision: 2 };
    const open = { type: "open_session", session_ref: action.session_ref };
    expect(isAttention(withItem({ kind: "drift", question_id: "D-1234567890ABCDEF", paths: ["src/a.ts"], action: allow }))).toBe(true);
    expect(isAttention(withItem({ action: { ...allow, question_id: "Q-1" } }))).toBe(false);
    expect(isAttention(withItem({ action: { ...allow, goal_revision: 0 } }))).toBe(false);
    expect(isAttention(withItem({ paths: "src/a.ts" }))).toBe(false);
    expect(isAttention(withItem({ outcome: "once", resolved_at: "2026-11-13T05:00:00Z", action: open }))).toBe(true);
    expect(isAttention(withItem({ outcome: "once", action: open }))).toBe(false);
    expect(isAttention(withItem({ outcome: "once", resolved_at: "2026-11-13T05:00:00Z" }))).toBe(false);

    const activity = {
      schema_version: 1, since: "2026-11-06T04:00:00Z",
      summary: { blocked: 2, warned: 4, resolved: 1, retried: 0, history_gaps: 0 },
      groups: [{ session_ref: action.session_ref, session_id: "s1", provider: "codex", cause: "drift", goal_revision: 1,
        goal_context: "ship UX", count: 4, outcome_counts: { blocked: 0, warned: 4, resolved: 0, retried: 0 },
        last_at: "2026-11-13T04:00:00Z", samples: [{ id: "e1", at: "2026-11-13T04:00:00Z", outcome: "notify" }],
        route: { type: "open_session", session_ref: action.session_ref } }],
      page: { ...page, size: 6, total: 1, pages: 1 },
    };
    expect(isActivity(activity)).toBe(true);
    expect(isActivity({ ...activity, groups: [{ ...activity.groups[0], goal_text: "ship UX" }] })).toBe(true);
    expect(isActivity({ ...activity, groups: [{ ...activity.groups[0], goal_text: 42 }] })).toBe(false);
    expect(isActivity({ ...activity, summary: { ...activity.summary, warned: "4" } })).toBe(false);
  });

  it("requires selected provider state and structured closed health actions", () => {
    const status = {
      schema_version: 1, cli_version: "dev", cli_path: "/openbox", hook_cli_path: "", mode: "standalone", health: "warn",
      admin_pending: false, counts: { blocked_today: 0, findings_today: 0 }, recent_findings: [], questions: [], problems: ["fix"],
      tools: [{ provider: "codex", installed: true, selected: true, governed: false }], lanes: [],
      health_reasons: [{ code: "provider.codex.hooks_missing", severity: "danger", subject: "codex", summary: "fix",
        action: { type: "navigate", destination: "protection" } }],
    };
    expect(isStatus(status)).toBe(true);
    expect(isStatus({ ...status, tools: [{ provider: "codex", installed: true, governed: false }] })).toBe(false);
    expect(isStatus({ ...status, health_reasons: [{ ...status.health_reasons[0], severity: "red" }] })).toBe(false);
    expect(isStatus({ ...status, health_reasons: [{ ...status.health_reasons[0], action: { type: "shell", argv: ["rm"] } }] })).toBe(false);
  });
});

import { coverageOf, retentionOf, captureStateOf } from "./coverage-types";

const observedCoverage = {
  schema_version: 1, provider_version: null,
  capabilities: [{ key: "pre_tool_use", supported: true }],
  hooks: { state: "observed", observed_at: "2026-11-15T17:00:00Z", source: "local_trace" },
  goal: { state: "unknown" }, outcomes: { state: "unreported", source: "provider_capability_profile" },
  sandbox: { state: "unknown", source: "not_recorded" },
};
const retentionPolicy = {
  retain_days: 7, window_basis: "utc_calendar_days", estimated_cutoff: "2026-11-09T00:00:00Z",
  body_cap_bytes: 524288, soft_limit_bytes: 1073741824, store_bytes: 52428800, size_pressure: "within_budget",
  availability: "present", preservation_available: false,
};

describe("optional coverage and retention", () => {
  it("accepts bounded observations without inventing provider versions or outcomes", () => {
    expect(coverageOf(observedCoverage)).toEqual(observedCoverage);
    expect(coverageOf({ ...observedCoverage, goal: { state: "observed", mode: "inactive", source: "no-goal", session_id: "s", observed_at: "2026-11-15T17:00:00Z" } })?.goal.mode).toBe("inactive");
    expect(retentionOf(retentionPolicy)).toEqual(retentionPolicy);
    expect(captureStateOf({ state: "disabled" })).toBe("disabled");
  });
  it("degrades old, unsupported and malformed additions independently", () => {
    for (const value of [undefined, null, {}, { ...observedCoverage, schema_version: 2 },
      { ...observedCoverage, hooks: { ...observedCoverage.hooks, state: "active" } },
      { ...observedCoverage, hooks: { ...observedCoverage.hooks, observed_at: "yesterday" } },
      { ...observedCoverage, hooks: { state: "observed", source: "local_trace" } },
      { ...observedCoverage, hooks: { state: "stale", source: "local_trace" } },
      { ...observedCoverage, hooks: { state: "interrupted", source: "local_trace" } },
      { ...observedCoverage, capabilities: [{ key: "tool", supported: "yes" }] },
      { ...observedCoverage, provider_version: "x".repeat(4097) }]) expect(coverageOf(value)).toBeUndefined();
    for (const value of [undefined, {}, { ...retentionPolicy, retain_days: -1 },
      { ...retentionPolicy, estimated_cutoff: "later" }, { ...retentionPolicy, size_pressure: "safe" },
      { ...retentionPolicy, soft_limit_bytes: 0 }, { ...retentionPolicy, store_bytes: -1 }, { ...retentionPolicy, store_bytes: "1 MiB" }]) expect(retentionOf(value)).toBeUndefined();
    // An empty store is zero bytes, which is valid.
    expect(retentionOf({ ...retentionPolicy, store_bytes: 0, availability: "missing" })).toBeDefined();
    expect(captureStateOf({ state: "future" })).toBe("unknown");
    const status = { schema_version: 1, cli_version: "old", hook_cli_path: "", mode: "standalone", health: "ok", admin_pending: false, counts: {}, tools: [{ provider: "codex", installed: true, selected: true, governed: true }], lanes: [], recent_findings: [], health_reasons: [] };
    expect(isStatus({ ...status, retention: { nonsense: true }, tools: status.tools.map((tool: object) => ({ ...tool, coverage: { nonsense: true } })) })).toBe(true);
  });
});


it("decodes optional coverage and retention from real CLI status goldens", () => {
  for (const state of ["pending", "observed", "interrupted", "unknown"]) {
    const value = JSON.parse(readFileSync(join(__dirname, "__fixtures__", `status__${state}.json.golden`), "utf8"));
    expect(isStatus(value), state).toBe(true);
    expect(retentionOf(value.retention), state).toBeDefined();
    for (const tool of value.tools) {
      expect(coverageOf(tool.coverage), `${state}:${tool.name}`).toBeDefined();
      expect(["enabled", "disabled", "unknown"]).toContain(tool.capture.state);
      expect(captureStateOf(tool.capture), state).toBe(tool.capture.state);
    }
  }
});

import { sessionProtection, protectionPath } from "./protection-types";
it("decodes real protection output and rejects unsupported path contracts", () => {
  const value = JSON.parse(readFileSync(join(__dirname, "__fixtures__", "session__protection.json.golden"), "utf8"));
  expect(sessionProtection(value)).toEqual(value);
  for (const path of ["src/**", "a?.go", "test[0-9].ts", "test[^x].ts", "資料/例.go"]) expect(protectionPath(path), path).toBe(true);
  for (const path of ["src/../x", "src//x", "src/ab**", "a[", "a[]", "a[^]", "C:/x", "x\\y", "x\u0000y"]) expect(protectionPath(path), path).toBe(false);
});

import allowList from "../testing/cli-allow-list.json";
import { timelineFilterChoices, timelineFilterNames, timelineOutcomes } from "./types";

it("filters the timeline only by the values the desktop allow-list and the CLI accept", () => {
  const timeline = allowList.commands.find((c) => c.path.join(" ") === "timeline")!;
  for (const name of timelineFilterNames) {
    const flag = timeline.flags.find((f) => f.name === `--${name}`) as { choices?: string[] } | undefined;
    expect(flag?.choices, name).toEqual([...timelineFilterChoices[name]]);
  }
  // The decision summary's numbers open with their own flag, which is not one of the filters.
  expect((timeline.flags.find((f) => f.name === "--outcome") as { choices?: string[] } | undefined)?.choices).toEqual([...timelineOutcomes]);
  expect(timelineFilterNames).toEqual(["kind", "verdict", "result", "evidence-state", "source"]);
});

import { isConfigGet, signInOf } from "./types";

describe("sign_in from a newer CLI", () => {
  const status = {
    schema_version: 1, cli_version: "dev", cli_path: "/openbox", hook_cli_path: "", mode: "standalone", health: "ok",
    admin_pending: false, counts: { blocked_today: 0, findings_today: 0 }, recent_findings: [], lanes: [], health_reasons: [],
    tools: [{ provider: "codex", installed: true, selected: true, governed: false, sign_in: "expired" }],
  };

  it("never makes the status or config document unreadable, whatever state it names", () => {
    expect(isStatus(status)).toBe(true);
    expect(isConfigGet({ schema_version: 1, values: [], checker_options: [{ provider: "codex", available: false, sign_in: "expired", models: [] }] })).toBe(true);
    expect(isStatus({ ...status, tools: [{ ...status.tools[0], sign_in: 3 }] })).toBe(false);
  });

  it("reads a state this app does not know as no state", () => {
    expect(signInOf("expired")).toBeUndefined();
    expect(signInOf(undefined)).toBeUndefined();
    expect(signInOf("signed_out")).toBe("signed_out");
    expect(signInOf("signed_in")).toBe("signed_in");
  });
});

import { isDoctor } from "./types";

describe("doctor's fix.sign_in from a newer CLI", () => {
  it("never makes the doctor document unreadable", () => {
    const finding = { id: "inference.codex.unavailable", severity: "warn", summary: "codex", fix: { needs_admin: false, sign_in: { provider: "codex" } } };
    expect(isDoctor({ schema_version: 1, findings: [finding] })).toBe(true);
  });
});

describe("review quality and measured safety checks", () => {
  const reviewDoc = { ...review, page, rules: [{ ...review.rules[0], last_at: "2026-11-11T09:00:00Z" }] };
  const quality = {
    since: "2026-11-04T09:00:00Z", calls_checked: 12, stopped: 2, asked: 1, noted: 0, marked_wrong: 1, restored: 0, promoted: 0, demoted: 1,
    items: [
      { kind: "demoted", at: "2026-11-10T09:00:00Z", check: "dangerous_commands", text: "dangerous_commands steps back to monitor" },
      { kind: "stopped", at: "2026-11-09T09:00:00Z", session_ref: `sref1_${"a".repeat(64)}`, check: "safety", rule: "dangerous_commands.rm_rf", occurrence_id: "abc" },
    ],
  };

  it("accepts a review with the quality card, and without", () => {
    expect(isReview(reviewDoc)).toBe(true);
    expect(isReview({ ...reviewDoc, quality })).toBe(true);
    expect(isReview({ ...reviewDoc, quality: { ...quality, items: [] } })).toBe(true);
    // A kind this app does not know is still shown, not refused.
    expect(isReview({ ...reviewDoc, quality: { ...quality, items: [{ kind: "snoozed", at: "2026-11-10T09:00:00Z" }] } })).toBe(true);
  });

  it("refuses a malformed quality card", () => {
    expect(isReview({ ...reviewDoc, quality: "none" })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, stopped: "2" } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, calls_checked: -1 } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, items: [{ kind: "stopped" }] } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, items: [{ kind: "stopped", at: "x", check: 3 }] } })).toBe(false);
    const { items: _, ...noItems } = quality;
    expect(isReview({ ...reviewDoc, quality: noItems })).toBe(false);
  });

  // The activity figures are the same object `checks report --json` prints; read it from the Go-pinned bytes.
  const activity = (JSON.parse(readFileSync(join(__dirname, "__fixtures__/checks__report.json.golden"), "utf8")) as { activity: Record<string, unknown> }).activity;

  it("accepts the quality card's activity figures, and a group this app does not know", () => {
    expect(activity).toBeTruthy();
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity } })).toBe(true);
    const groups = [...(activity.groups as object[]), { group: "fleet", checked: 1, nothing_said: 1, noted: 0, held: 0 }];
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity: { ...activity, groups } } })).toBe(true);
  });

  it("refuses malformed activity figures", () => {
    const rules = activity.rules as Record<string, unknown>[];
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity: "none" } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity: { ...activity, window: { ...(activity.window as object), days: -1 } } } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity: { ...activity, groups: [{ group: "all", checked: "7" }] } } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity: { ...activity, rules: [{ ...rules[0], repeated: 1.5 }] } } })).toBe(false);
    expect(isReview({ ...reviewDoc, quality: { ...quality, activity: { ...activity, rules: [{ ...rules[0], often_undecided: "no" }] } } })).toBe(false);
  });

  it("reads a safety check whose mode your answers moved", () => {
    const checks = [{ check: "dangerous_commands", mode: "monitor", source: "measured", evaluated: true, measured: "dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days" }];
    expect(isSafetyShow({ schema_version: 1, enabled: true, preset: "recommended", checks })).toBe(true);
  });
});

it("accepts legacy session rows and validates optional readiness fields", () => {
  const base = { schema_version: 1, session_id: "s", session_ref: `sref1_${"a".repeat(64)}`, goal: {}, constraints: [] };
  const row = { title: "Run tests", reason: "", next_step: "", count: 1, refs: ["R-1"], outstanding: true };
  expect(isSession({ ...base, rule_reviews: [row] })).toBe(true);
  expect(isSession({ ...base, readiness_complete: true, readiness_checked_at: AT, rule_reviews: [
    { ...row, applicability: "uncertain", verification: "unverified", source: "session", constraint_id: "C-1" },
  ] })).toBe(true);
  expect(isSession({ ...base, readiness_complete: "true" })).toBe(false);
  for (const invalid of [{ applicability: "maybe" }, { verification: "ok" }, { source: {} }, { constraint_id: 1 }, { applies_because: false }]) {
    expect(isSession({ ...base, rule_reviews: [{ ...row, ...invalid }] })).toBe(false);
  }
});

it("checks the source and reference of historical violations with an optional check time", () => {
  const base = { schema_version: 1, session_id: "s", session_ref: `sref1_${"a".repeat(64)}`, goal: {}, constraints: [] };
  const item = { source: "repo", ref: "R-prior" };
  expect(isSession({ ...base, retired_violations: [item, { ...item, ref: "R-other", checked_at: AT }] })).toBe(true);
  for (const invalid of [null, {}, [{ source: "session" }], [{ ref: "R-prior" }], [{ ...item, checked_at: 1 }]]) {
    expect(isSession({ ...base, retired_violations: invalid })).toBe(false);
  }
});
