// The rule editor's pure logic. A rule is text with an optional file scope;
// OpenBox decides how to check it (`rules compile`) and the developer can
// correct it only by marking examples. Nothing here names a rule type.

export interface OperationSelector {
  version: 1 | 2;
  server: string;
  operation: string;
  review_above_pence?: number;
}

export interface Draft {
  selector?: OperationSelector;
  text: string;
  /** Comma- or newline-separated globs; empty means the whole repository. */
  paths: string;
}

export interface Example {
  action: string;
  expect: "block" | "allow";
}

export interface Compiled {
  payload: Record<string, unknown>;
  model?: string;
  candidate?: RecompileCandidate;
  method: "exact" | "judged";
  explanation: string;
  /** The exact check's expression, shown read-only on request. */
  expression: string | null;
  examples: Example[];
  /** The check replayed over this repository's recorded actions, when the CLI ran it. */
  history?: ReplayHistory;
}

/** A recorded action a replay names: the store's redacted one-line summary. */
export interface ReplayAction {
  at: string;
  action: string;
  held_then: boolean;
  marked_real?: boolean;
}

/** `history` of `rules compile --json`: the check replayed over recorded history. */
export interface ReplayHistory {
  status: string;
  message: string;
  window: { from: string; days: number };
  until: string;
  replayable: number;
  in_scope?: number;
  undecided?: number;
  judged?: { sampled: number };
  not_replayable: { total: number };
  matched: number;
  not_held_then: number;
  days: string[];
  counts_only: boolean;
  matches?: ReplayAction[];
  diff?: {
    previous_in_scope?: number;
    scope_compared?: number;
    newly_held?: ReplayAction[];
    newly_passed?: ReplayAction[];
    compared: boolean;
    decisions_compared?: number;
    decisions_skipped?: number;
    note?: string;
    newly_held_count: number;
    newly_passed_count: number;
    marked_real: number;
    marked_real_passed_count: number;
    /** Not listed in an agent session. */
    marked_real_passed?: ReplayAction[];
    evidence?: string;
  };
}

function historyOf(v: unknown): ReplayHistory | undefined {
  if (typeof v !== "object" || v === null) return undefined;
  const h = v as ReplayHistory;
  return typeof h.status === "string" && typeof h.message === "string" && typeof h.replayable === "number" && typeof h.until === "string" &&
    typeof h.window?.from === "string" && typeof h.not_replayable?.total === "number" && Array.isArray(h.days) ? h : undefined;
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;
const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1) + (s.endsWith(".") ? "" : ".");

/**
 * The replay in plain sentences, worded as `openbox rules test` words it: the window and how
 * much could be replayed come first, and an empty result is never read as safe.
 */
export function historyLines(h: ReplayHistory): string[] {
  const lines = [`From ${h.window.from.slice(0, 10)} to ${h.until.slice(0, 10)}, Catalyst could test this rule on ${plural(h.replayable, "past action")} (${h.not_replayable.total} couldn’t be tested).`];
  if (h.status !== "replayed") lines.push(sentence(h.message));
  if (h.status === "unsupported" || h.status === "not_checked_per_action") return lines;
  if (h.diff?.scope_compared && h.diff.scope_compared === h.replayable && h.in_scope !== undefined) {
    lines.push(`Actions in scope: ${h.diff.previous_in_scope ?? 0} before, ${h.in_scope} proposed.`);
  }
  if (h.judged?.sampled === 0 && h.replayable > 0) {
    const count = h.in_scope === undefined ? "Covered actions unknown" : `${plural(h.in_scope, "action")} covered`;
    lines.push(`${count}. This preview only shows which actions the rule covers, not whether it would stop them.`);
  } else if (h.undecided) {
    lines.push(`${h.undecided} couldn’t be decided from what was recorded. ${h.matched} matched.`);
  } else if (h.replayable > 0) {
    lines.push(h.matched === 0
      ? `This rule wouldn’t have stopped any of ${plural(h.replayable, "past action")}. Actions Catalyst didn’t record aren’t included.`
      : `This rule would have matched ${h.matched} of ${plural(h.replayable, "past action")} over ${plural(h.days.length, "day")}. ${h.not_held_then} of those weren’t stopped at the time.`);
  }
  const d = h.diff;
  if (d) {
    if (d.note) lines.push(d.note);
    if (d.compared) lines.push(`Compared with the current rule: ${d.newly_held_count} more would stop, ${d.newly_passed_count} more would go through.`);
    if (d.evidence) lines.push(`Actions you said it should have stopped: ${d.evidence}.`);
    else if (d.marked_real_passed_count > 0) lines.push(`The change lets through ${d.marked_real_passed_count} of the ${plural(d.marked_real, "action")} you said it should have stopped.`);
  }
  if (h.counts_only) lines.push("Only the numbers are shown here, not the actions themselves.");
  return lines;
}

export interface RecompileCandidate {
  id: string;
  expected_revision: string;
  rule: { text: string; paths: string[] | null; selector?: OperationSelector; status: string; owner: string; on_violation: string; reference: string };
  current?: { method: string; explanation: string };
  compiled: Record<string, unknown>;
}

function candidateOf(v: unknown): RecompileCandidate | undefined {
  if (typeof v !== "object" || v === null) return undefined;
  const c = v as RecompileCandidate;
  return typeof c.id === "string" && typeof c.expected_revision === "string" && typeof c.rule?.text === "string" && typeof c.compiled === "object" ? c : undefined;
}

// A comma or line break inside braces belongs to the pattern (*.{ts,tsx}).
export function pathsOf(d: Draft): string[] {
  const paths = [""];
  let depth = 0;
  for (const c of d.paths) {
    if (depth === 0 && (c === "," || c === "\n")) {
      paths.push("");
      continue;
    }
    if (c === "{") depth++;
    else if (c === "}") depth = Math.max(0, depth - 1);
    paths[paths.length - 1] += c;
  }
  // White space beside a comma or brace is none of the file name: {ts, tsx}.
  return paths.map((p) => p.replace(/\{\s+/g, "{").replace(/\s+\}/g, "}").replace(/\s*[,\n]\s*/g, ",").trim()).filter((p) => p !== "");
}

function ruleOf(d: Draft): Record<string, unknown> {
  const rule: Record<string, unknown> = { text: d.text.trim() };
  const paths = pathsOf(d);
  if (d.selector) rule.scope = { paths, selector: d.selector };
  else if (paths.length > 0) rule.scope = { paths };
  return rule;
}

/** A correction as the CLI reads it: the example and what it should do. */
function feedbackOf(corrections: Example[]): { example: string; expected: Example["expect"] }[] {
  return corrections.map((e) => ({ example: e.action, expected: e.expect }));
}

/** stdin for `rules compile`: `{text, scope?, feedback?, replaces?}`. `replaces` names the saved rule
 *  an edit would replace, so the replay on recorded history compares the two. */
export function compileInput(d: Draft, corrections: Example[] = [], replaces?: { id: string; personal: boolean }): Record<string, unknown> {
  const input = ruleOf(d);
  if (corrections.length > 0) input.feedback = feedbackOf(corrections);
  if (replaces) input.replaces = replaces.personal ? { id: replaces.id, personal: true } : { id: replaces.id };
  return input;
}

/** Identifies what was checked; a different key means the shown check is stale. */
export function inputKey(d: Draft): string {
  return JSON.stringify(ruleOf(d));
}

function isVerdict(v: unknown): v is Example["expect"] {
  return v === "block" || v === "allow";
}

/** What the check does with an example: the CLI's `got`, else the labelled `expect`. */
function exampleOf(v: unknown): Example | null {
  if (typeof v !== "object" || v === null) return null;
  const e = v as Record<string, unknown>;
  if (typeof e.action !== "string") return null;
  const does = isVerdict(e.got) ? e.got : e.expect;
  return isVerdict(does) ? { action: e.action, expect: does } : null;
}

export function parseCompiled(body: Record<string, unknown>): Compiled | null {
  if (body.method !== "exact" && body.method !== "judged") return null;
  const check = (typeof body.check === "object" && body.check !== null ? body.check : {}) as Record<string, unknown>;
  return {
    payload: Object.fromEntries(["model", "method", "check", "explanation", "examples", "reason"].filter(k => body[k] !== undefined).map(k => [k, body[k]])),
    model: typeof body.model === "string" ? body.model : undefined,
    candidate: candidateOf(body.candidate),
    method: body.method,
    explanation: typeof body.explanation === "string" ? body.explanation : "",
    expression: body.method === "exact" && typeof check.expr === "string" ? check.expr : null,
    examples: Array.isArray(body.examples) ? body.examples.flatMap((e) => exampleOf(e) ?? []) : [],
    history: historyOf(body.history),
  };
}

export function flip(e: Example): Example {
  return { action: e.action, expect: e.expect === "block" ? "allow" : "block" };
}

/** What happens when a rule is broken, as the rule file's `on_violation` says it. `approve` (the
 *  rule's approver answers; in Personal mode, the developer) is kept and shown, never offered as a
 *  new choice. */
export type RuleAction = "warn" | "acknowledge" | "block" | "approve";

/** The choices Edit Rule offers, least strict first. */
/** In the order the editor offers them: the strongest first, as Block is the default for a clear rule. */
export const RULE_ACTIONS: readonly RuleAction[] = ["block", "acknowledge", "warn"];

/** A new rule blocks; a rule that turns out to need judgement asks instead, since it can't block. */
export const NEW_RULE_ACTION: RuleAction = "block";

const ACTION_LABEL: Record<RuleAction, string> = { warn: "Warn", acknowledge: "Ask", block: "Block", approve: "Approval required" };
const ACTION_HINT: Record<RuleAction, string> = {
  warn: "Show a warning and let the action continue.",
  acknowledge: "Pause the action until you decide. If you let your agent decide, it can answer instead.",
  block: "Stop the action. No retry can be approved.",
  approve: "Paused until someone approves it.",
};

/** A model's judgement never refuses a change outright. */
export const JUDGED_ACTIONS_HINT = "This rule needs judgement and we could get it wrong, so it can’t block on its own.";

/** Whether an AI-judged rule may take this action; the CLI refuses Block and Approval Required on one. */
export const judgedAllows = (a: RuleAction): boolean => a === "warn" || a === "acknowledge";

export function isRuleAction(v: unknown): v is RuleAction {
  return v === "warn" || v === "acknowledge" || v === "block" || v === "approve";
}

/**
 * What a rule does when broken. The CLI reports each rule's effective `on_violation`; a rule without
 * one falls back to the default for how it is checked (an exact check blocks, any other asks).
 * Null for a value this app does not know, so it is never shown as something it is not.
 */
export function ruleActionOf(onViolation: unknown, method?: unknown): RuleAction | null {
  if (isRuleAction(onViolation)) return onViolation;
  if (onViolation === undefined || onViolation === null || onViolation === "") return method === "exact" ? "block" : "acknowledge";
  return null;
}

/** Short label for the requested response. */
export const ruleActionLabel = (a: RuleAction): string => ACTION_LABEL[a];
/** One line on what the choice does, under the picker. */
export const ruleActionHint = (a: RuleAction): string => ACTION_HINT[a];

/** stdin for `rules set`: the rule, flat, with any example corrections as feedback. `onViolation` is
 *  sent only when it should be written (a new rule, or a changed choice); left out, the CLI keeps
 *  the rule's own. */
export function setInput(d: Draft, id: string | undefined, corrections: Example[], onViolation?: RuleAction): Record<string, unknown> {
  const input: Record<string, unknown> = id ? { id, ...ruleOf(d) } : ruleOf(d);
  if (onViolation) input.on_violation = onViolation;
  if (corrections.length > 0) input.feedback = feedbackOf(corrections);
  return input;
}

/** The installed CLI predates the rule verbs: it printed its usage instead of a result. */
export function unsupported(out: { kind: string; code?: string; message?: string }): boolean {
  return out.kind === "error" && (out.code === "cli_failed" || out.code === "usage") && /usage/i.test(out.message ?? "");
}
