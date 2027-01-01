import type { ReactNode } from "react";
import { useDevice } from "../app-context";
import type { ConfigValue } from "../cli/types";
import { ConfirmDialog, toolName } from "../ui/parts";

/** One part of the switch's explanation: a short heading and its points. */
function Part({ title, children }: { title: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-1">
      <p className="font-medium text-foreground">{title}</p>
      <ul className="list-disc pl-5">{children}</ul>
    </div>
  );
}

/**
 * Asks before every protected agent is set up again in Personal mode, and says what that changes:
 * what stops going to the organization, what applies on this device instead, and what the
 * organization keeps. Each point follows Capabilities and Data and privacy; nothing changes until
 * Switch.
 */
export function SwitchToPersonal({ agents, controlPlane, onConfirm, onCancel }: { agents: string[]; controlPlane?: string; onConfirm: () => void; onCancel: () => void }) {
  const device = useDevice();
  const names = agents.map(toolName);
  return (
    <ConfirmDialog title="Switch to the Personal plan?" confirmLabel="Switch" destructive onConfirm={onConfirm} onCancel={onCancel}>
      <p>
        {names.length === 1 ? `${names[0]} is` : `${names.slice(0, -1).join(", ")} and ${names[names.length - 1]} are`} set up again in Personal mode.
        {controlPlane && <> You stay connected to <span data-user-content className="font-mono text-xs break-all">{controlPlane}</span> until you choose Switch.</>}
      </p>
      <Part title="What stops">
        <li>Your activity, rule checks and approval requests stop going to your organization.</li>
        <li>Your organization&rsquo;s policy no longer decides these agents&rsquo; actions.</li>
      </Part>
      <Part title="What applies in Personal mode">
        <li>Local safety checks. Only clear harms, such as running a downloaded script unread, are blocked. Any other check set to Block warns instead.</li>
        <li>Project and personal rules, chat goals, history, usage and costs. Records stay on this {device}.</li>
        <li>The AI model you chose (for example Claude) still receives the parts of your requests Catalyst needs to check them.</li>
      </Part>
      <Part title="What your organization keeps">
        <li>Events it already received and the decisions recorded there. Switching doesn&rsquo;t delete them.</li>
        <li>Each agent&rsquo;s registration stays on this {device}, so signing in again later reuses it.</li>
      </Part>
    </ConfirmDialog>
  );
}

/**
 * Who keeps this device in Organization mode, when it isn't the developer's choice: an organization's
 * managed settings, or OPENBOX_MODE from the developer's shell profile or Claude Code's settings. Those
 * win over a switch, so none is offered while one is set.
 */
export function modeLockOf(value?: ConfigValue): string | null {
  if (value?.source === "managed") return "Your organization doesn’t allow switching to the Personal plan.";
  if (value?.source === "env") {
    const where = value.reason?.includes("Claude Code settings") ? "Claude Code's settings" : "your shell profile";
    return `This is set by ${where}, so you can’t switch here.`;
  }
  return null;
}
