import { cn } from "cn";
import type { SessionListEntry } from "../cli/types";
import { OPENS, SettingRow, opens } from "./layout";
import { Badge, ToolLogo, clock, toolName } from "./parts";
import { firstLine, projectName, sessionState } from "./sections";

/**
 * One session in a list (Sessions, Overview's Recent Sessions): the agent's small logo, the goal's
 * first line (the whole goal in its tooltip, "No goal yet" when there is none), the project folder
 * and its rule count under it, then a badge only for a state that is not the default and the time.
 * The whole row opens the session (click or Return). The logo names the agent on screen; a visually
 * hidden ", <Agent>" keeps the name for VoiceOver. The goal and project are the developer's own
 * words, marked `data-user-content`; the row itself is `data-session-row`.
 */
export function SessionRow({ session: s, onOpen, tour }: { session: SessionListEntry; onOpen: () => void; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  const state = sessionState(s);
  const goal = firstLine(s.goal.text);
  const rules = s.active_constraints ? ` · ${s.active_constraints} rule${s.active_constraints === 1 ? "" : "s"}` : "";
  return (
    <SettingRow
      {...opens(onOpen)}
      data-session-row=""
      data-tour={tour}
      className={cn("items-center", OPENS)}
      icon={<ToolLogo provider={s.tool} small />}
      title={
        <span data-user-content="" className="block truncate font-normal" title={s.goal.text || undefined}>
          {goal || "No goal yet"}
        </span>
      }
      description={
        <span className="block truncate">
          <span data-user-content="">{projectName(s.project_root)}</span>
          <span className="sr-only">, {toolName(s.tool)}</span>
          {rules}
        </span>
      }
      control={
        <>
          {state && <Badge tone={state.tone}>{state.label}</Badge>}
          <time dateTime={s.updated_at} className="w-16 text-right text-xs text-muted-foreground tabular-nums">
            {clock(s.updated_at)}
          </time>
        </>
      }
    />
  );
}
