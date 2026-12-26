import type { KeyboardEvent } from "react";
import type { TodayEntry } from "../cli/types";
import { humanize } from "./parts";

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
  held: "Stopped before it was sent",
  needs_answer: "Waiting for you",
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
  return e.kind === "rule" ? "Rule block" : e.kind === "catalyst" ? "Catalyst check" : "Safety check";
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
