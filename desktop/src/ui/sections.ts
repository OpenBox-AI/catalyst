import { hooksStateOf, type SessionDoc, type SessionListEntry, type StatusDoc, type StatusTool } from "../cli/types";
import type { IconName } from "./icons";
import { cliArgsOf, humanize, type Tone, toolName } from "./parts";

/** The main window's places: the ten sections, and Settings at the sidebar's foot. */
export type Section = "overview" | "attention" | "sessions" | "activity" | "finops" | "rules" | "protection" | "resources" | "storage" | "vault" | "settings";

/** The sidebar's groups of sections. */
export type SectionGroup = "Home" | "Work" | "Policy" | "Machine";

/** The sections in sidebar (and ⌘1–⌘9, ⌘0) order, with their group, icon and label. The Machine
 *  pages come last so the shortcuts before them keep their numbers. Settings is not one of them:
 *  it sits apart, at the sidebar's foot. */
export const SECTIONS: readonly { key: Exclude<Section, "settings">; icon: IconName; label: string; group: SectionGroup }[] = [
  { key: "overview", icon: "home", label: "Overview", group: "Home" },
  { key: "attention", icon: "bell", label: "Decisions", group: "Home" },
  { key: "sessions", icon: "sessions", label: "Sessions", group: "Work" },
  { key: "activity", icon: "pulse", label: "Activity", group: "Work" },
  { key: "finops", icon: "chart", label: "FinOps", group: "Work" },
  { key: "rules", icon: "book", label: "Rules", group: "Policy" },
  { key: "protection", icon: "shield", label: "Protection", group: "Policy" },
  { key: "resources", icon: "memory", label: "Resources", group: "Machine" },
  { key: "storage", icon: "disk", label: "Storage", group: "Machine" },
  { key: "vault", icon: "key", label: "Vault", group: "Machine" },
];

/* ---------- the words for states, the same on every surface ---------- */

/**
 * An agent with OpenBox on is Protected. One whose hooks are still in the developer's own settings
 * from an older install needs attention until they move to administrator-owned settings: they run
 * meanwhile, but the agent could switch them off.
 *
 * `lifecycle` is status's `protection_lifecycle`. Pause leaves the administrator-owned hooks in place,
 * so an agent stays governed while its hooks stand down: Paused while OpenBox is paused, and Changing…
 * while a pause or resume is under way, never Protected.
 */
export function toolState(tool: Pick<StatusTool, "governed" | "hooks_state">, lifecycle?: string): { tone: Extract<Tone, "ok" | "warn" | "gray">; label: string } {
  if (!tool.governed) return { tone: "gray", label: "Off" };
  const standingDown = lifecycleLabel(lifecycle);
  if (standingDown) return { tone: "warn", label: standingDown };
  if (hooksStateOf(tool) === "needs_migration") return { tone: "warn", label: "Needs Attention" };
  return { tone: "ok", label: "Protected" };
}

/** How a governed agent reads while a pause stands its hooks down: Paused, or Changing… while a pause or
 *  resume is under way; null when no pause holds (no phase, or one that needs recovery, whose hooks check). */
function lifecycleLabel(lifecycle: string | undefined): string | null {
  if (lifecycle === "paused") return "Paused";
  if (lifecycle === "preparing" || lifecycle === "pausing" || lifecycle === "resuming") return "Changing…";
  return null;
}

/** The governed agents, by provider, whose hooks check now: none while OpenBox is paused or changing. */
export function protectedProviders(status: Pick<StatusDoc, "tools" | "protection_lifecycle"> | null): string[] {
  if (!status || lifecycleLabel(status.protection_lifecycle)) return [];
  return status.tools.filter((tool) => tool.governed).map((tool) => tool.provider);
}

/** The names of the protected agents whose hooks still have to move to administrator-owned settings. */
export function agentsNeedingAttention(status: Pick<StatusDoc, "tools"> | null): string[] {
  return (status?.tools ?? []).filter((t) => hooksStateOf(t) === "needs_migration").map((t) => toolName(t.provider));
}

/** "Codex Needs Attention", or "2 Agents Need Attention". */
export function attentionLine(names: readonly string[]): string {
  return names.length === 1 ? `${names[0]} Needs Attention` : `${names.length} Agents Need Attention`;
}

/** The button that moves an agent's hooks to administrator-owned settings. */
export const MOVE_HOOKS_LABEL = "Move to Administrator Install";

/** What moving an agent's hooks to administrator-owned settings takes, in one sentence. */
export const MOVE_HOOKS_NOTE =
  "Moving its hooks to settings only an administrator can change takes one administrator prompt; the current hooks keep working until then.";

/** Where a protected agent's hooks are, in a word or two for a line of facts; null when not known. */
export function hooksFact(tool: Pick<StatusTool, "governed" | "hooks_state">): string | null {
  const state = hooksStateOf(tool);
  if (state === "managed") return "Administrator-owned";
  if (state === "needs_migration" || state === "user_level") return "In your own settings";
  return null;
}

/** Where a protected agent's hooks are, as a sentence; null when not known. */
export function hooksNote(tool: Pick<StatusTool, "provider" | "governed" | "hooks_state">, device: string): string | null {
  switch (hooksStateOf(tool)) {
    case "managed":
      return "Its hooks are in settings only an administrator can change.";
    case "needs_migration":
      return MOVE_HOOKS_NOTE;
    case "user_level":
      return `${toolName(tool.provider)} has no administrator-owned settings on this ${device}, so its hooks are in your own settings.`;
    default:
      return null;
  }
}

/**
 * The command that moves an agent's hooks to administrator-owned settings, as runner arguments: the
 * `init` named by status's `provider.<agent>.hooks_needs_admin_install` reason, or else the same
 * `init` the agent was set up with.
 */
export function hooksMoveArgs(status: Pick<StatusDoc, "health_reasons"> | null, provider: string, standalone: boolean): string[] {
  const action = status?.health_reasons?.find((r) => r.code === `provider.${provider}.hooks_needs_admin_install`)?.action;
  if (action?.type === "cli") return cliArgsOf(action.argv);
  return ["init", "--provider", provider, ...(standalone ? ["--standalone"] : [])];
}

/** A session's state when it is not the default (running on its goal); null otherwise, so only a
 *  state worth noticing gets a badge. */
export function sessionState(s: SessionListEntry): { tone: Extract<Tone, "warn" | "gray">; label: string } | null {
  if (s.pending_question) return { tone: "warn", label: "Waiting on You" };
  if (s.drifted) return { tone: "warn", label: "Off Goal" };
  if (s.goal.status === "released") return { tone: "gray", label: "Released" };
  if (s.goal.status === "complete") return { tone: "gray", label: "Done" };
  return null;
}

/** A goal's first line, trimmed, for a one-line title. */
export function firstLine(text: string): string {
  return (text.split("\n")[0] ?? "").trim();
}

/** A project's folder name, from its root path. */
export function projectName(root: string): string {
  return root.split("/").filter(Boolean).pop() ?? root;
}

/** A session waits on the developer when OpenBox has an open question. */
export function needsYou(s: SessionListEntry): boolean {
  return s.pending_question;
}

/** Why a session waits on the developer, in one line. */
export function needsYouReason(): string {
  return "OpenBox has a question for you";
}

/** How to answer a drift question: in the tool, or with the desktop dialog's Allow Once when it can show one. */
export function providerReply(tool: string, desktopApproval?: boolean): string {
  const reply = `Reply in ${toolName(tool)}`;
  return desktopApproval ? `${reply}, or choose Allow Once when the OpenBox dialog appears` : reply;
}

/** What raised a decision, in plain words: the goal check (a model's judgement), a rule, or the agent leaving its goal. */
export function decisionKind(kind: string): string {
  if (kind === "judged") return "Goal check";
  if (kind === "rule") return "Rule";
  if (kind === "drift") return "Goal drift";
  return humanize(kind);
}

/** How a decision was resolved, the same in Decisions and on a session's Goal & Rules: an answer, or why it closed
 *  unanswered. An allow reads ok, a refusal warn, a closing gray. */
const OUTCOMES: Record<string, { tone: Extract<Tone, "ok" | "warn" | "gray">; label: string }> = {
  agent_false_positive: { tone: "gray", label: "Agent treated it as a false positive" },
  autonomous_allow: { tone: "ok", label: "Allow this attempt" },
  autonomous_deny: { tone: "warn", label: "Deny this attempt" },
  autonomous_warn: { tone: "warn", label: "Warn on this attempt" },
  agent_changed_course: { tone: "gray", label: "Agent changed course" },
  agent_proceed_once: { tone: "gray", label: "Proceed once" },
  agent_stopped: { tone: "warn", label: "Stop" },
  developer_allow_once: { tone: "ok", label: "Allowed once in chat" },
  developer_declined: { tone: "warn", label: "Declined in chat" },
  harness_denied: { tone: "warn", label: "Harness denied the action" },
  once: { tone: "ok", label: "Allowed once" },
  exception: { tone: "ok", label: "Exception recorded" },
  task: { tone: "ok", label: "Task scope updated" },
  wrong: { tone: "gray", label: "Marked wrong" },
  decline: { tone: "warn", label: "Kept blocked" },
  closed_goal_changed: { tone: "gray", label: "Closed: goal changed" },
  closed_goal_complete: { tone: "gray", label: "Closed: goal complete" },
  // Goal alignment moved to Warn, which never holds an action for an answer.
  closed_mode_changed: { tone: "gray", label: "Closed: alignment set to Warn" },
  advisory_only: { tone: "gray", label: "Closed in Personal mode" },
  closed_session_ended: { tone: "gray", label: "Closed: session ended" },
};

export function decisionOutcome(outcome: string): { tone: Extract<Tone, "ok" | "warn" | "gray">; label: string } {
  return OUTCOMES[outcome] ?? { tone: "gray", label: humanize(outcome) };
}

/** The two answers to a held action. Keep Blocked refuses only that action; the agent carries on. */
export const ALLOW_ONCE = "Allow Once";
export const KEEP_BLOCKED = "Keep Blocked";

/** What Allow Once on a drift pause leaves the developer to do: retry it from the agent, which runs it once. */
export const DRIFT_ALLOWED = "Ready for one exact retry. Retry the paused action from the agent's chat; other off-goal checks remain active.";

export function driftQuestions(session: SessionDoc) {
  const answered = new Set(session.drift?.resolutions?.filter((r) => r.outcome === "applied").map((r) => r.id));
  return session.drift?.questions?.filter((q) => q.goal_revision === session.goal.revision && !answered.has(q.id));
}
