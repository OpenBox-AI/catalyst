import type { KeyboardEvent } from "react";
import { cn } from "cn";
import type { TodayEntry } from "../cli/types";
import { OPENS, SettingRow, opens } from "./layout";
import { Verdict, clock, humanize } from "./parts";

/** Outcomes that stopped the action: a blocked call, or a prompt held before it was sent. */
const STOPPED = new Set(["blocked", "held"]);
export const USEFUL_BLOCK_LABEL = "Prevented a mistake";

/** The verdict a `today` entry stands for: blocked or held, waiting for your answer, or let through by you. */
export function verdictOf(e: TodayEntry): string {
  if (STOPPED.has(e.outcome)) return "BLOCK";
  if (e.outcome === "needs_answer") return "REQUIRE_APPROVAL";
  return "ALLOW";
}

const OUTCOMES: Record<string, string> = {
  blocked: "Blocked before it ran",
  held: "Held before it was sent",
  needs_answer: "Blocked until you answer",
  allowed_once: "You allowed it once",
  allowed_always: "You allowed it always",
};

export function outcomeText(outcome: string): string {
  return OUTCOMES[outcome] ?? humanize(outcome);
}

/** What the action was: its tool, or the prompt for a finding in a prompt. */
export function actionOf(e: TodayEntry): string {
  return e.tool || "Prompt";
}

/** The structural path a shell command finding carries when its text was not kept. */
const COMMAND_PATH = "tool_input.command";

/** A readable title from the authoritative catalogue, with neutral fallbacks. */
export function headlineOf(e: TodayEntry): string {
  if (e.title?.trim()) return e.title.trim();
  return e.kind === "rule" ? "Rule block" : "Safety check";
}

/** Keep default rows readable without leaking captured commands or structural paths. */
export function actionDetailsText(e: TodayEntry): string {
  if (e.command) return "Command text saved";
  if (e.path === COMMAND_PATH) return "Command text not saved";
  if (e.path) return "Action details saved";
  return "No action details recorded";
}

/** Enter or Space on a focused clickable row acts like a click. */
export function rowKeys(open: () => void) {
  return (e: KeyboardEvent) => {
    if (e.key === "Enter" || e.key === " ") {
      e.preventDefault();
      open();
    }
  };
}

/**
 * Today's findings as one-line rows; a row opens the finding (click or Return). Under the headline,
 * what the action was and what was kept of it. The group's heading already names its verdict, so a
 * row carries a verdict tag only where it differs.
 */
export function FindingRows({ entries, verdict, onOpen, tour }: { entries: TodayEntry[]; verdict: string; onOpen: (e: TodayEntry) => void; /** The product tour's name for the first row (`data-tour`). */ tour?: string }) {
  return entries.map((e, index) => (
    <SettingRow
      key={`${e.finding_id}-${e.ts}`}
      {...opens(() => onOpen(e))}
      data-tour={index === 0 ? tour : undefined}
      className={cn("items-center", OPENS)}
      title={<span className="block truncate font-normal">{headlineOf(e)}</span>}
      description={<span className="block truncate">{[actionOf(e), actionDetailsText(e), e.report === "useful_block" && USEFUL_BLOCK_LABEL].filter(Boolean).join(" · ")}</span>}
      control={
        <>
          {verdictOf(e) !== verdict && <Verdict verdict={verdictOf(e)} />}
          <time dateTime={e.ts} className="w-16 text-right text-xs text-muted-foreground tabular-nums">{clock(e.ts)}</time>
        </>
      }
    />
  ));
}
