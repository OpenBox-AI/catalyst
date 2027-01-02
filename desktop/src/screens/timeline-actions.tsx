import type { TimelineAvailability, TimelineFinding, TimelineGovernance, TimelineGoalCheck, TimelineHoldOutcome, TimelineItem, TimelineResult, TimelineSnapshot, TimelineStatus } from "../cli/timeline-types";
import { Icon, type IconName } from "../ui/icons";
import { KeyValue } from "../ui/layout";
import { Badge, toolName, type Tone } from "../ui/parts";
import { decisionOutcome } from "../ui/sections";

/** The coding agent a session belongs to: its short name in sentences, its product name in labels. */
export type Agent = { name: string; product: string };
const AGENT_NAMES: Record<string, string> = { "claude-code": "Claude Code", codex: "Codex", muse: "Muse Code" };
export function agentOf(provider: string | undefined): Agent {
  const name = provider ? AGENT_NAMES[provider] : undefined;
  return name && provider ? { name, product: toolName(provider) } : { name: "the agent", product: "the agent" };
}
export const capitalised = (text: string) => text.charAt(0).toUpperCase() + text.slice(1);

/** One status per action, or none. Only Allowed + Succeeded earns the quiet check mark. A status
 *  without `attention` is informational: it is shown, but never asks for a look. */
export type Status = { label: string; tone: Tone; attention: boolean; short?: string } | "ok" | null;
const STATUS: Record<Exclude<TimelineStatus, "allowed" | "ok" | "denied" | "not_checked" | "reminded" | "snapshotted">, [string, Tone]> = {
  halted: ["Catalyst stopped the turn", "err"], block_not_applied: ["Block didn’t take effect", "err"], conflicting: ["Checks disagreed", "warn"],
  blocked: ["Catalyst stopped this", "err"], held: ["Waiting for you", "warn"], failed: ["Failed", "err"],
  warning: ["Warned", "warn"], unknown: ["Unknown", "warn"],
};
export function statusOf(key: TimelineStatus | undefined, agent: Agent, hold?: TimelineHoldOutcome): Status {
  if (!key) return null;
  if (key === "allowed" && hold?.decision?.confirmation === "unverified_chat") return { label: "A chat reply allowed one retry", short: "Retry allowed · Chat reply", tone: "ok", attention: false };
  if (key === "allowed" && hold?.decision?.actor === "developer") return { label: "You allowed one retry in the chat", short: "Retry allowed · You", tone: "ok", attention: false };
  if (key === "allowed") return { label: "One retry allowed by the coding agent", short: "Retry allowed · Coding agent", tone: "ok", attention: false };
  if (key === "ok") return "ok";
  if (key === "denied") return { label: `Denied by ${agent.product}`, tone: "warn", attention: true };
  // A check that could not decide noted the action and let it go: worth knowing, never a problem.
  if (key === "reminded") return { label: "Reminded", tone: "gray", attention: false };
  if (key === "not_checked") return { label: "Check inconclusive", tone: "gray", attention: false };
  // A local destructive git command ran after OpenBox saved the work tree: nothing to answer, but the row says how to undo it.
  if (key === "snapshotted") return { label: "Snapshot saved", tone: "brand", attention: true };
  const [label, tone] = STATUS[key];
  return { label, tone, attention: true };
}
/** A call that saved a snapshot while another snapshot of the same call was skipped or failed: it ran with some of its work not saved, so it never reads as protected. */
export const PARTLY_SAVED: Status = { label: "Some of this call was not saved", tone: "warn", attention: true, short: "Partly saved" };
export const isAttention = (status: Status) => status !== null && status !== "ok" && status.attention;

/** An MCP server's name as people know it: "claude_ai_Atlassian_Rovo" reads as "Atlassian Rovo". */
const serverName = (raw: string) => raw.replace(/^ccd_.*/, "Claude app").replace(/^claude_ai_/, "").replaceAll("_", " ");

/** "mcp__Claude_Browser__resize_window" reads as "Claude Browser · resize_window". */
export function toolLabel(tool: string): string {
  if (tool === "mcp__ccd_turn__update_plan") return "Task list";
  if (tool === "mcp__ccd_turn__wrap_up") return "Wrap-up note";
  const m = /^mcp__(.+?)__(.+)$/.exec(tool);
  if (!m) return tool;
  const server = serverName(m[1]!);
  return `${server} · ${m[2]}`;
}
/** The tool an item ran: the CLI's raw tool name, else its structural title. */
export const toolOf = (item: TimelineItem) => item.tool ?? item.title;

/** `recap` is a wrap-up note's text. */
const TARGET_KEYS = ["command", "cmd", "file_path", "path", "url", "pattern", "query", "description", "prompt", "recap"];
/** The one-line target a developer recognises: the command, the file, the URL, the query, a wrap-up's recap. */
export function targetOf(raw: string | undefined, projectRoot?: string): string {
  const text = raw ?? "";
  const root = projectRoot ? `${projectRoot.replace(/[\\/]+$/, "")}/` : "";
  const local = (value: string) => (root ? value.replaceAll(root, "") : value);
  try {
    const v: unknown = JSON.parse(text);
    if (v !== null && typeof v === "object" && !Array.isArray(v)) {
      const fields = v as Record<string, unknown>;
      for (const key of TARGET_KEYS) if (typeof fields[key] === "string") return local(fields[key]);
      if (Array.isArray(fields.items)) return fields.items.map((i: unknown) => (i !== null && typeof i === "object" && typeof (i as { content?: unknown }).content === "string" ? (i as { content: string }).content : "")).filter(Boolean).join(" · ");
      // No field a developer would name it by: its plain values, briefly ("width 1440 · height 900").
      const plain = Object.entries(fields).filter(([, value]) => ["string", "number", "boolean"].includes(typeof value)).slice(0, 3).map(([key, value]) => `${key} ${String(value)}`);
      if (plain.length) return local(plain.join(" · "));
      return "";
    }
  } catch {
    // A clipped JSON input still names its target near the start.
    const m = /"(command|cmd|file_path|path|url|pattern|query|description|prompt|recap)"\s*:\s*"((?:[^"\\]|\\.)*)/.exec(text);
    if (m) return local(m[2]!.replaceAll("\\n", "\n").replaceAll('\\"', '"'));
    // A clipped object with none of those: the first readable value in it (a task's text, say), never raw JSON.
    if (/^\s*[[{]/.test(text)) {
      const value = /"(?:content|name|title|text|message)"\s*:\s*"((?:[^"\\]|\\.)*)/.exec(text) ?? /"\w+"\s*:\s*"((?:[^"\\]|\\.)*)/.exec(text);
      return value ? local(value[1]!.replaceAll("\\n", " ").replaceAll('\\"', '"')) : "";
    }
  }
  return local(text);
}

/** The text of a patch in a tool's input, which can be cut off anywhere. */
function patchOf(raw: string): string {
  try {
    const parsed: unknown = JSON.parse(raw);
    if (parsed === null || typeof parsed !== "object") return typeof parsed === "string" ? parsed : "";
    return Object.values(parsed).flat().find((value): value is string => typeof value === "string" && value.includes("*** ")) ?? "";
  } catch {
    if (!/^\s*[[{]/.test(raw)) return raw;
    const cut = /"((?:\*\*\* |[^"\\]*\\n\*\*\* )(?:[^"\\]|\\(?:u[0-9a-fA-F]{4}|[^u]))*)/.exec(raw);
    try { return cut ? JSON.parse(`"${cut[1]}"`) as string : ""; } catch { return ""; }
  }
}

/** The files a patch names, as it wrote them; a moved file by its new name. Empty when the input names none. */
export function patchFiles(raw: string | undefined): string[] {
  const lines = patchOf(raw ?? "").split("\n");
  const files: string[] = [];
  lines.forEach((line, i) => {
    const header = /^\*\*\* (Add File|Update File|Delete File|Move to): (.+)$/.exec(line.trimEnd());
    // The input was cut off in the middle of this name.
    if (!header || (i > 0 && i === lines.length - 1)) return;
    const path = header[2]!.trim();
    if (header[1] === "Move to") files.pop();
    files.push(path);
  });
  return files;
}

/** Paths the way rows show them: inside the project, each once. */
function shownFiles(files: string[], projectRoot?: string): string[] {
  const root = projectRoot ? `${projectRoot.replace(/[\\/]+$/, "")}/` : "";
  return [...new Set(files.map((file) => (root && file.startsWith(root) ? file.slice(root.length) : file.replace(/^\.\//, ""))))];
}

/** What a patch changed: its first file and how many more, never the patch itself. */
function patchTarget(files: string[], cut: boolean): string {
  const [first, ...more] = files;
  if (!first) return "";
  if (cut) return `${files.join(", ")} and possibly more`;
  return more.length ? `${first} and ${more.length} more` : first;
}

/** Preserve every captured argument. Shell commands get their original lines in a separate snippet. */
export function CapturedText({ value, tool, className, slot }: { value: string; tool?: string; className: string; slot: string }) {
  let text = value;
  let other: string | undefined;
  try {
    const parsed: unknown = JSON.parse(value);
    if (parsed !== null && typeof parsed === "object") {
      text = JSON.stringify(parsed, null, 2);
      if (tool && verbOf(tool).key === "cmd" && !Array.isArray(parsed)) {
        const args = parsed as Record<string, unknown>;
        const key = typeof args.command === "string" ? "command" : "cmd";
        const { [key]: command, ...rest } = args;
        if (typeof command === "string") {
          text = command;
          if (Object.keys(rest).length) other = JSON.stringify(rest, null, 2);
        }
      }
    }
  } catch { /* Plain or truncated input remains available as captured. */ }
  return <><pre data-slot={slot} className={className}>{text}</pre>
    {other && <><span className="text-xs text-muted-foreground">Other tool arguments</span><pre className={className}>{other}</pre></>}
  </>;
}

export function emittedAllow(check: TimelineGovernance): boolean {
  if (check.refused) return false;
  // An allowed action that no check has anything to say about sends the agent no text.
  if (!check.emitted && check.write_state === "empty") return !check.bytes_expected && !check.bytes_written && decide(check.applied || check.verdict) === "allow";
  if (!check.emitted || check.write_state !== "complete") return false;
  if (check.bytes_expected !== undefined && check.bytes_written !== undefined && check.bytes_expected !== check.bytes_written) return false;
  // Some complete hook replies record only the verdict. An explicit applied decision takes precedence.
  return decide(check.applied || check.verdict) === "allow";
}

export const executionText: Record<TimelineResult, string> = {
  succeeded: "It worked.", failed: "The tool failed.", prevented: "It didn’t run.",
  cancelled: "The tool was cancelled.", started: "The tool started.", result_received: "The tool returned a result.",
  not_observed: "We don’t know whether it ran.", unreported: "We don’t know whether it ran.",
};

/** How a routine action is counted in a folded run, Claude-style: "Ran 3 commands, read 2 files". */
export function verbOf(tool: string): { key: string; one: string; many: (n: number) => string; icon: IconName } {
  if (isCommand(tool)) return { key: "cmd", one: "Ran a command", many: (n) => `ran ${n} commands`, icon: "tools" };
  if (/^(Read|read_file|NotebookRead)$/.test(tool)) return { key: "read", one: "Read a file", many: (n) => `read ${n} files`, icon: "book" };
  if (isEdit(tool)) return { key: "edit", one: "Edited a file", many: (n) => `edited ${n} files`, icon: "clip" };
  if (/^(Grep|Glob|LS|grep|glob|search)$/.test(tool)) return { key: "search", one: "Searched the code", many: (n) => `searched ${n} times`, icon: "scan" };
  if (/^(WebFetch|WebSearch)$/.test(tool)) return { key: "web", one: "Looked something up", many: (n) => `made ${n} web lookups`, icon: "ext" };
  if (/^mcp__ccd_/.test(tool)) return { key: "app", one: "Updated its task list", many: (n) => `updated its task list ${n} times`, icon: "check" };
  if (/^(Agent|Task)$/.test(tool)) return { key: "agent", one: "Ran a subagent", many: (n) => `ran ${n} subagents`, icon: "sessions" };
  // Every tool of one MCP server counts as that server: "used Atlassian Rovo 5 times".
  const mcp = /^mcp__(.+?)__/.exec(tool);
  if (mcp) {
    const server = serverName(mcp[1]!);
    return { key: `mcp:${server}`, one: `Used ${server}`, many: (n) => `used ${server} ${n} times`, icon: "gear" };
  }
  return { key: `tool:${tool}`, one: `Used ${toolLabel(tool)}`, many: (n) => `used ${toolLabel(tool)} ${n} times`, icon: "gear" };
}
type ActionOutcome = Pick<TimelineAction, "tool" | "execution" | "key" | "files">;

export function actionVerbKind(action: ActionOutcome): "performed" | "called" | "attempted" {
  if (isStopped(action.key)) return "attempted";
  if (action.execution === "succeeded") return "performed";
  if (action.execution === "failed" || action.execution === "result_received") {
    return verbOf(action.tool).key === "cmd" ? "performed" : "called";
  }
  return action.execution === "started" ? "called" : "attempted";
}

/** A folded run in a few words: its two biggest kinds of work, most first, and how many other actions it
 *  holds ("Ran 32 commands, edited 9 files and 8 more"). */
export function summarise(actions: ActionOutcome[], kinds = 2): string {
  const counts = new Map<string, { n: number; v: ReturnType<typeof verbOf> }>();
  for (const action of actions) {
    const kind = actionVerbKind(action);
    const label = toolLabel(action.tool);
    const verb = kind === "called" ? "called" : "requested";
    const v = kind === "performed" ? verbOf(action.tool) : {
      key: `${verb}:${action.tool}`, one: `${verb} ${label}`, many: (n: number) => `${verb} ${label} ${n} times`, icon: verbOf(action.tool).icon,
    };
    const c = counts.get(v.key) ?? { n: 0, v };
    // A patch can change several files at once.
    c.n += v.key === "edit" ? action.files?.length || 1 : 1;
    counts.set(v.key, c);
  }
  // Most first; a tie keeps the order they first came in.
  const ranked = [...counts.values()].sort((a, b) => b.n - a.n);
  const shown = ranked.slice(0, kinds);
  const rest = ranked.slice(kinds).reduce((sum, c) => sum + c.n, 0);
  const text = shown.map(({ n, v }) => (n === 1 ? v.one.charAt(0).toLowerCase() + v.one.slice(1) : v.many(n))).join(", ");
  return capitalised(rest ? `${text} and ${rest} more` : text);
}

const DOING: Record<string, string> = { read: "reading", edit: "editing", cmd: "running commands", search: "searching", web: "looking things up", app: "updating its task list", agent: "running subagents" };

/** A folded run of ordinary actions as one line: "38 other actions: reading, editing and running commands". */
export function foldLine(actions: ActionOutcome[]): string {
  // A call the agent only requested, or one that came back, is not work done: it stays neutral.
  const kinds = [...new Set(actions.map((a) => actionVerbKind(a) === "performed" ? DOING[verbOf(a.tool).key] ?? "other work" : "calling tools"))];
  const list = kinds.length > 1 ? `${kinds.slice(0, -1).join(", ")} and ${kinds.at(-1)}` : kinds[0] ?? "";
  const n = actions.length;
  return `${n} other ${n === 1 ? "action" : "actions"}${list ? `: ${list}` : ""}`;
}

export function StatusMark({ status }: { status: Status }) {
  if (status === "ok") return <span className="text-badge-success-fg" title="Allowed by Catalyst and succeeded"><Icon name="check" size={16} /><span className="sr-only">Allowed, succeeded</span></span>;
  if (!status) return null;
  return <Badge tone={status.tone}>{status.label}</Badge>;
}

/** An OpenBox decision word in the app's terms. */
export function decide(verdict: string): "block" | "halt" | "hold" | "warn" | "allow" | "not_checked" | "unknown" {
  switch (verdict.toLowerCase()) {
    case "deny": case "block": return "block";
    case "halt": return "halt";
    case "require_approval": case "hold": return "hold";
    case "notify": case "constrain": case "remind": case "warn": return "warn";
    case "allow": return "allow";
    case "not_checked": return "not_checked";
    default: return "unknown";
  }
}

/** When an action happened: when it occurred, else when it was recorded. */
export const timeOf = (item: TimelineItem) => item.occurred_at ?? item.recorded_at;

/** A tool call as the timeline shows it: what ran, on what, when, and what OpenBox and the agent made of it.
 *  `key` is the CLI's own status, kept for the views that tell a block from a failure. */
export type TimelineAction = { id: string; label: string; at: string; status: Status; tool: string; target: string; /** What a patch changes. */ files?: string[]; inputPreview?: string; commandNotice?: string; execution: TimelineResult; allowed: boolean; key?: TimelineStatus; checkReason?: string; decider?: Decider; goalCheck?: TimelineGoalCheck; snapshot?: TimelineSnapshot; moreSnapshots?: TimelineSnapshot[]; snapshotPartial?: boolean; holdOutcome?: TimelineHoldOutcome; findings?: TimelineFinding[] };

/**
 * Who decided an action that needs a look, from the decision's recorded source: an OpenBox safety check
 * (`safety`), the session's rules and goal (`local_constraints`, the per-call goal check), the
 * organization's policy (`evaluate`, a session halt), an approval, or no one at OpenBox: the agent refused
 * on its own (denied) or the command itself failed. `mark` is its one-letter key in the legend; `change`
 * is where the developer changes what decided it.
 */
export type Decider = { mark: "S" | "R" | "O" | "P" | "W" | "A" | "C"; who: string; change?: "safety" | "goal" };
export function deciderOf(item: TimelineItem, agent: Agent): Decider | undefined {
  if (item.hold_outcome?.source === "catalyst") return { mark: "R", who: "Your rules and goal", change: "goal" };
  if (item.hold_outcome) return { mark: "W", who: "Catalyst" };
  if (item.status === "denied") return { mark: "A", who: `${capitalised(agent.product)} itself` };
  if (item.status === "failed") return { mark: "C", who: "The command failed" };
  if (item.status === "warning" && item.findings?.some((finding) => finding.category === "security")) {
    return { mark: "S", who: "Safety check", change: "safety" };
  }
  // Catalyst records allow for an action it let go on with a rule's warning; the findings name the rule.
  const catalystWarning = item.status === "warning" && (item.findings?.length ?? 0) > 0 ? item.governance.find((g) => g.source === "catalyst") : undefined;
  const check = item.governance.find((g) => decide(g.verdict) !== "allow") ?? catalystWarning ?? item.governance[0];
  const source = check?.source ?? "";
  if (source === "safety") return { mark: "S", who: "Safety check", change: "safety" };
  if (source === "local_constraints" || source === "per_call") return { mark: "R", who: "This chat’s rules and goal", change: "goal" };
  if (source === "catalyst") return { mark: "R", who: "Your rules and goal", change: "goal" };
  if (source.startsWith("approval")) return { mark: "P", who: "Approval" };
  if (source.startsWith("evaluate") || source === "session-halt") return { mark: "O", who: "Your organization’s rules" };
  return check ? { mark: "O", who: "Catalyst" } : undefined;
}
/** Only recorded metadata can explain a missing command. A verdict describes a separate decision. */
export function commandNotice(item: TimelineItem, input: TimelineAvailability | undefined = item.content_availability.input): string | undefined {
  if (item.kind !== "tool" || !isCommand(toolOf(item))) return;
  switch (input?.state) {
    case "captured": return;
    case "capture_disabled": return "Command capture was off.";
    case "provider_unreported": return "No command was saved with this event.";
    case "unreadable": return "Catalyst couldn’t read the saved command.";
    case "not_recorded":
      switch (input.withheld_reason) {
        case "safety_check_incomplete": return "Catalyst withheld the command because the safety check didn’t finish.";
        case "private_session": return "Catalyst didn’t save the command because this chat is private.";
        case "private_response": return "Catalyst withheld the command because it contained a private review response.";
        case "redaction_failed": return "Catalyst didn’t save the command because it couldn’t safely hide the private information in it.";
        case "command_unavailable": return "Catalyst couldn’t find the command in what the agent sent.";
      }
  }
  return "The command wasn’t saved. This record doesn’t say why.";
}

export function actionOf(item: TimelineItem, agent: Agent, projectRoot: string | undefined): TimelineAction {
  const tool = toolOf(item);
  const base = statusOf(item.status, agent, item.hold_outcome);
  // A routine status does not hide that part of the call was not saved; one that already needs a look keeps its own.
  const status = item.snapshot_partial && !isAttention(base) ? PARTLY_SAVED : base;
  const decider = isAttention(status) ? deciderOf(item, agent) : undefined;
  // The CLI may use the reason or output as its preview when input was unavailable.
  const previewIsInput = item.content_availability.input?.state === "captured" &&
    item.content_availability.prompt?.state !== "captured";
  const inputPreview = item.kind === "tool" && !previewIsInput ? undefined : item.preview;
  // The list names every file. Without it, the preview names only the first ones.
  const files = tool === "apply_patch" ? shownFiles(item.changed_files ?? patchFiles(inputPreview), projectRoot) : undefined;
  const target = files ? patchTarget(files, !item.changed_files && Boolean(item.preview_truncated)) : targetOf(inputPreview, projectRoot);
  return { id: item.activity_id, label: toolLabel(tool), tool, at: timeOf(item), target, ...(files && { files }), inputPreview, commandNotice: commandNotice(item), allowed: item.governance.some(emittedAllow), status, execution: item.execution, ...(item.check_reason && { checkReason: item.check_reason }), ...(item.status ? { key: item.status } : {}), ...(decider && { decider }), ...(item.goal_check && { goalCheck: item.goal_check }), ...(item.snapshot && { snapshot: item.snapshot }), ...(item.more_snapshots?.length && { moreSnapshots: item.more_snapshots }), ...(item.snapshot_partial && { snapshotPartial: true }), ...(item.hold_outcome && { holdOutcome: item.hold_outcome }), ...(item.findings?.length && { findings: item.findings }) };
}

const FINDING_CATEGORY: Record<TimelineFinding["category"], string> = {
  security: "Safety check", constraint: "Session rule", rule: "Rule", goal: "Session goal",
};

export function findingTrigger(finding: TimelineFinding): string {
  const category = FINDING_CATEGORY[finding.category];
  return finding.rule_id ? `${category} · ${finding.rule_id}` : category;
}

export const TOOL_OUTPUT_FINDING = "Catalyst found this in the tool output, after the tool returned.";

const RETRY_EXECUTION: Record<TimelineHoldOutcome["retry_execution"], string> = {
  not_observed: "The agent hasn’t tried again yet.",
  succeeded: "The matching retry succeeded.",
  failed: "The matching retry failed.",
  cancelled: "The matching retry was cancelled.",
  result_received: "A result was received for the matching retry.",
  prevented: "The retry didn’t run.",
};

export function HoldOutcomeDetails({ outcome, loading }: { outcome: TimelineHoldOutcome; loading?: boolean }) {
  const decision = outcome.decision;
  // The developer answers in the coding-agent chat, with no recorded reason.
  const developer = decision?.actor === "developer";
  const unverified = decision?.confirmation === "unverified_chat";
  const who = unverified ? "Chat reply" : developer ? "Developer" : "Coding agent";
  const allowed = unverified ? "A chat reply allowed one retry" : developer ? "You allowed one retry in the chat" : "One retry allowed by the coding agent";
  return <KeyValue variant="plain" items={[
    ...(outcome.source === "catalyst" ? [{ label: "Initial decision", value: "Denied" }] : []),
    { label: "Decision", value: outcome.final_decision === "allow" ? allowed : decision ? `${decisionOutcome(decision.outcome).label} · ${who}` : "No decision was recorded." },
    ...(decision?.confirmation ? [{ label: "Confirmation", value: unverified ? "Not confirmed. Catalyst can’t tell who typed the reply." : "Confirmed outside the chat, in a system prompt." }] : []),
    ...(decision?.protection_bypass ? [{ label: "Protection", value: "This allowed retry bypassed a Catalyst protection." }] : []),
    ...(decision && !developer ? [{ label: "Decision reason", value: decision.reason?.trim() || (loading ? "Reading…" : "Decision reason unavailable.") }] : []),
    { label: "Retry", value: RETRY_EXECUTION[outcome.retry_execution] },
  ]} />;
}

/** Where an action's after-the-call goal check stands, in a sentence. */
export function goalCheckText(check: TimelineGoalCheck): string {
  const rules = check.rules_broken ? `, and it breaks ${check.rules_broken === 1 ? "a rule for this chat" : `${check.rules_broken} rules for this chat`}` : "";
  switch (check.state) {
    case "queued": return "Goal check: waiting. The answer comes with the agent’s next action.";
    case "answered": return check.goal === "unsure" ? `Goal check: the model wasn’t sure${rules}.` : `Goal check: answered${check.goal === "ok" ? ", on goal" : check.goal === "breaks" ? ", off goal" : ""}${rules}.`;
    case "not_answered": return "Goal check didn’t finish, so Catalyst let the agent carry on.";
  }
}
/** An action OpenBox or the agent stopped before it did anything: the reader wants to know what came after. */
export const isStopped = (key: TimelineStatus | undefined) => key === "held" || key === "blocked" || key === "halted" || key === "denied";
/** A call that changes files: Claude Code's names, then those of Codex and Muse. */
export const isEdit = (tool: string) => /^(Edit|Write|MultiEdit|NotebookEdit|apply_patch|write_file|create_file|edit_file|multi_edit|patch_file)$/.test(tool);
/** A shell command. */
export const isCommand = (tool: string) => /^(Bash|bash|shell|exec_command|local_shell)$/.test(tool);
