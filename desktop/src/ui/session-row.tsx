import type { MouseEvent } from "react";
import { cn } from "cn";
import type { SessionListEntry } from "../cli/types";
import { Button } from "./controls";
import { OPENS, SettingRow, opens } from "./layout";
import { Badge, ToolLogo, clock, toolName, type Tone } from "./parts";
import { firstLine, projectName, sessionState } from "./sections";

/** A session's badge on Overview: the state worth noticing, or On track while it runs on its goal. */
export function sessionBadge(s: SessionListEntry): { tone: Tone; label: string } {
  const state = sessionState(s);
  if (!state) return { tone: "ok", label: "On track" };
  // The Workspace's word for a chat that waits on its developer.
  if (s.pending_question) return { tone: "brand", label: "Waiting for you" };
  return state;
}

/** Whether the session still counts as active (on track, or waiting for you): the same split as the
 *  Active chats figure. */
export function sessionActive(s: SessionListEntry): boolean {
  const state = sessionState(s);
  return !state || s.pending_question;
}

/**
 * One chat in Overview's Recent chats: the agent's mark, the goal's first line (the whole goal in
 * its tooltip, "Goal not read yet" when there is none), then "project · agent · time" under it ("Active" in
 * place of the time while the session is active), the state badge and Open. The whole row opens the
 * session too (click or Return). The goal and project are the developer's own words, marked
 * `data-user-content`; the row itself is `data-session-row`.
 */
export function SessionRow({ session: s, onOpen, tour }: { session: SessionListEntry; onOpen: () => void; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  const badge = sessionBadge(s);
  const goal = firstLine(s.goal.text);
  const open = (e: MouseEvent) => {
    e.stopPropagation();
    onOpen();
  };
  return (
    <SettingRow
      {...opens(onOpen)}
      data-session-row=""
      data-tour={tour}
      className={cn("items-center", OPENS)}
      icon={<ToolLogo provider={s.tool} />}
      title={
        <span data-user-content="" className="block truncate" title={s.goal.text || undefined}>
          {goal || "Goal not read yet"}
        </span>
      }
      description={
        <span className="block truncate">
          <span data-user-content="">{projectName(s.project_root)}</span>
          {" · "}
          {toolName(s.tool)}
          {" · "}
          {sessionActive(s) ? "Active" : <time dateTime={s.updated_at} className="tabular-nums">{clock(s.updated_at)}</time>}
        </span>
      }
      control={
        <>
          <Badge tone={badge.tone}>{badge.label}</Badge>
          <Button variant="secondary" size="sm" aria-label={`Open ${goal || "chat"}`} onClick={open}>Open</Button>
        </>
      }
    />
  );
}
