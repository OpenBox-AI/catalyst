import type { TimelineDecisions } from "../cli/timeline-types";
import { timelineOutcomes } from "../cli/types";
import { Button } from "../ui/controls";
import { Note } from "../ui/layout";

/** The timeline views that the numbers open. */
export type DecisionView = (typeof timelineOutcomes)[number];
export const isDecisionView = (view: string): view is DecisionView => (timelineOutcomes as readonly string[]).includes(view);

const NUMBERS: { view: DecisionView; field: "questions" | "corrected" | "stopped"; label: string; means: string }[] = [
  { view: "asked", field: "questions", label: "Questions asked", means: "Questions are the ones Catalyst asked you about a held action." },
  { view: "corrected", field: "corrected", label: "Corrected without you", means: "Corrected means the agent went on another way and you were not asked." },
  { view: "stopped", field: "stopped", label: "Actions stopped", means: "Stopped actions were held and have not run." },
];

/**
 * What Catalyst did about the session's actions, in numbers. Each number opens the records it counts, and
 * pressing it again goes back. A number that was not recorded is left out, never shown as 0.
 */
export function DecisionSummary({ decisions, view, onViewChange }: { decisions: TimelineDecisions; view: string; onViewChange: (view: DecisionView | "all") => void }) {
  const numbers = NUMBERS.flatMap((n) => { const count = decisions[n.field]; return count === undefined ? [] : [{ ...n, count }]; });
  if (numbers.length === 0) return null;
  const overlap = numbers.some((n) => n.view === "stopped") && numbers.length > 1;
  return <div data-slot="decision-summary" role="group" aria-label="Catalyst decisions in this session" className="flex min-w-0 flex-col gap-1 px-(--page-gutter) pt-3">
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      {numbers.map(({ view: opens, label, count }) => {
        const text = <>{label} <span className="font-semibold tabular-nums">{count}</span></>;
        // Nothing to open behind a 0, and a private session shows its counts only.
        return decisions.private || count === 0
          ? <span key={opens} className="px-2 text-sm text-muted-foreground">{text}</span>
          : <Button key={opens} variant={view === opens ? "secondary" : "tertiary"} size="sm" aria-pressed={view === opens} onClick={() => onViewChange(view === opens ? "all" : opens)}>{text}</Button>;
      })}
    </div>
    <Note>
      {numbers.map((n) => n.means).join(" ")}
      {overlap && " One action can be in more than one number."}
      {decisions.private && " Some of this session is private, so only the counts are shown."}
    </Note>
  </div>;
}
