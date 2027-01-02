import { hooksStateOf, type SessionDoc, type SessionListEntry, type StatusDoc, type StatusTool } from "../cli/types";
import type { IconName } from "./icons";
import { cliArgsOf, humanize, type Tone, toolName } from "./parts";

/** The main window's places: the ten sections, and Settings at the sidebar's foot. */
export type Section = "overview" | "attention" | "sessions" | "activity" | "finops" | "rules" | "protection" | "resources" | "storage" | "vault" | "settings";

/** The sidebar's three groups. Resources, Storage and Vault are not in the sidebar: they are Settings tabs. */
export type SectionGroup = "Home" | "Work" | "Policy" | "Settings";

/** The sections in ⌘1–⌘9, ⌘0 order, with their group, icon and label. The order is the shortcuts', kept
 *  from earlier layouts so old shortcuts open the same pages. Settings is not one of them: it sits apart, at
 *  the sidebar's foot, and Resources, Storage and Vault (`settings`) open as its tabs. */
export const SECTIONS: readonly { key: Exclude<Section, "settings">; icon: IconName; label: string; group: SectionGroup }[] = [
  { key: "overview", icon: "home", label: "Overview", group: "Home" },
  { key: "attention", icon: "bell", label: "Decisions", group: "Home" },
  { key: "sessions", icon: "sessions", label: "Workspace", group: "Work" },
  { key: "activity", icon: "pulse", label: "Activity", group: "Work" },
  { key: "finops", icon: "chart", label: "Costs", group: "Work" },
  { key: "rules", icon: "book", label: "Rules", group: "Policy" },
  { key: "protection", icon: "shield", label: "Agents", group: "Policy" },
  { key: "resources", icon: "memory", label: "Resources", group: "Settings" },
  { key: "storage", icon: "disk", label: "Storage", group: "Settings" },
  { key: "vault", icon: "key", label: "Vault", group: "Settings" },
];

/** The sidebar's groups in order, each with its pages. */
export const NAV_GROUPS: readonly { name: Exclude<SectionGroup, "Settings">; items: readonly { key: Exclude<Section, "settings">; icon: IconName; label: string }[] }[] =
  (["Home", "Work", "Policy"] as const).map((name) => ({ name, items: SECTIONS.filter((s) => s.group === name) }));

/** The sections shown as Settings tabs, which keep Settings current in the sidebar. */
export const SETTINGS_SECTIONS: readonly Section[] = ["settings", "resources", "storage", "vault"];

/** The group a section is shown under. */
export function placeOf(section: Section): SectionGroup | null {
  if (section === "settings") return "Settings";
  return SECTIONS.find((s) => s.key === section)?.group ?? null;
}

/* ---------- the words for states, the same on every surface ---------- */

/**
 * An agent with OpenBox on is Protected. One whose hooks are still in the developer's own settings
 * from an older install needs attention until they move to administrator-owned settings: they run
 * meanwhile, but the agent could switch them off.
 *
 * `lifecycle` is status's `protection_lifecycle`. Pause leaves the administrator-owned hooks in place,
 * so an agent stays governed while its hooks stand down: Paused while OpenBox is paused, Changing…
 * while a pause is under way and Not resumed yet until a resume finishes, never Protected.
 */
export function toolState(tool: Pick<StatusTool, "governed" | "hooks_state">, lifecycle?: string): { tone: Extract<Tone, "ok" | "warn" | "gray">; label: string } {
  if (!tool.governed) return { tone: "gray", label: "Off" };
  const standingDown = lifecycleLabel(lifecycle);
  if (standingDown) return { tone: "warn", label: standingDown };
  if (hooksStateOf(tool) === "needs_migration") return { tone: "warn", label: "Needs attention" };
  return { tone: "ok", label: "On" };
}

/** How a governed agent reads while a pause stands its hooks down: Paused, Changing… while a pause is
 *  under way, or Not resumed yet until a resume finishes; null when no pause holds (no phase, or one that needs recovery, whose hooks check). */
function lifecycleLabel(lifecycle: string | undefined): string | null {
  if (lifecycle === "paused") return "Paused";
  if (lifecycle === "preparing" || lifecycle === "pausing") return "Changing…";
  if (lifecycle === "resuming") return "Not resumed yet";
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

/** "Codex needs attention", or "2 agents need attention". */
export function attentionLine(names: readonly string[]): string {
  return names.length === 1 ? `${names[0]} needs attention` : `${names.length} agents need attention`;
}

/** The button that moves an agent's hooks to administrator-owned settings. */
export const MOVE_HOOKS_LABEL = "Lock Catalyst’s checks";

/** What moving an agent's hooks to administrator-owned settings takes, in one sentence. */
export const MOVE_HOOKS_NOTE =
  "Locking the checks so agents can’t turn them off needs an administrator password once. Catalyst keeps checking until then.";

/** A protected agent's checks that an agent could still turn off, in a word or two for a line of facts;
 *  null when not known. */
export function hooksFact(tool: Pick<StatusTool, "governed" | "hooks_state">): string | null {
  const state = hooksStateOf(tool);
  if (state === "managed") return "Locked";
  if (state === "needs_migration" || state === "user_level") return "Not locked";
  return null;
}

/** Where a protected agent's hooks are, as a sentence; null when not known. */
export function hooksNote(tool: Pick<StatusTool, "provider" | "governed" | "hooks_state">, device: string): string | null {
  switch (hooksStateOf(tool)) {
    case "managed":
      return "Catalyst’s checks are locked, so agents can’t turn them off.";
    case "needs_migration":
      if (tool.provider === "muse" && device === "Mac")
        return "Muse Code’s checks run a copy of Catalyst that an agent could change. Fixing that needs an administrator password once. Catalyst keeps checking until then.";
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
  if (s.pending_question) return { tone: "warn", label: "Waiting for you" };
  if (s.drifted) return { tone: "warn", label: "Off goal" };
  if (s.goal.status === "released") return { tone: "gray", label: "Not checking goal" };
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
  return "Catalyst has a question for you";
}

/** How to answer a drift question: in the tool, or with the desktop dialog's Allow one retry when it can show one. */
export function providerReply(tool: string, desktopApproval?: boolean): string {
  const reply = `Reply in ${toolName(tool)}`;
  return desktopApproval ? `${reply}, or choose Allow one retry when Catalyst asks.` : reply;
}

/** What raised a decision, in plain words: the goal check (a model's judgement), a rule, or the agent leaving its goal. */
export function decisionKind(kind: string): string {
  if (kind === "judged") return "Goal check";
  if (kind === "rule") return "Rule";
  if (kind === "drift") return "Off goal";
  return humanize(kind);
}

/** How a decision was resolved, the same in Decisions and on a session's Goal & Rules: an answer, or why it closed
 *  unanswered. An allow reads ok, a refusal warn, a closing gray. */
const OUTCOMES: Record<string, { tone: Extract<Tone, "ok" | "warn" | "gray">; label: string }> = {
  agent_false_positive: { tone: "gray", label: "Agent decided it was a false alarm" },
  autonomous_allow: { tone: "ok", label: "Allow this time" },
  autonomous_deny: { tone: "warn", label: "Block this time" },
  autonomous_warn: { tone: "warn", label: "Warn this time" },
  agent_changed_course: { tone: "gray", label: "Agent changed course" },
  agent_proceed_once: { tone: "gray", label: "Allow once" },
  agent_stopped: { tone: "warn", label: "Stop" },
  developer_allow_once: { tone: "ok", label: "One retry allowed in chat" },
  developer_declined: { tone: "warn", label: "Declined in chat" },
  harness_denied: { tone: "warn", label: "Agent refused it" },
  once: { tone: "ok", label: "One retry allowed · waiting for result" },
  exception: { tone: "ok", label: "Exception saved" },
  task: { tone: "ok", label: "Goal updated" },
  wrong: { tone: "gray", label: "Marked wrong" },
  decline: { tone: "warn", label: "Kept blocked" },
  closed_goal_changed: { tone: "gray", label: "Closed: goal changed" },
  closed_goal_complete: { tone: "gray", label: "Closed: goal complete" },
  // Goal alignment moved to Warn, which never holds an action for an answer.
  closed_mode_changed: { tone: "gray", label: "Closed: goal checks set to Warn" },
  advisory_only: { tone: "gray", label: "Closed: personal plan" },
  closed_session_ended: { tone: "gray", label: "Closed: chat ended" },
  expired: { tone: "gray", label: "Closed: no answer in time" },
};

export function decisionOutcome(outcome: string): { tone: Extract<Tone, "ok" | "warn" | "gray">; label: string } {
  return OUTCOMES[outcome] ?? { tone: "gray", label: humanize(outcome) };
}

/** The two answers to a held action. Keep blocked refuses only that action; the agent carries on. */
export const ALLOW_ONCE = "Allow one retry";
export const KEEP_BLOCKED = "Keep blocked";

/** What Allow one retry on a drift pause leaves the developer to do: retry it from the agent, which runs it once. */
export const DRIFT_ALLOWED = "Allowed once. Ask the agent to try again in its chat. Other goal checks still apply.";

export function driftQuestions(session: SessionDoc) {
  const answered = new Set(session.drift?.resolutions?.filter((r) => r.outcome === "applied").map((r) => r.id));
  return session.drift?.questions?.filter((q) => q.goal_revision === session.goal.revision && !answered.has(q.id));
}
