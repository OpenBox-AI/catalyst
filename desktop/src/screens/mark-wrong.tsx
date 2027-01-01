import { useId, useState } from "react";
import { Textarea } from "@/components/ui/textarea";
import { useApp, useCli } from "../app-context";
import { withDevice } from "../platform/strings";
import type { TimelineOccurrence } from "../cli/timeline-types";
import { Callout } from "../ui/callout";
import { Button, Field } from "../ui/controls";
import { Badge, ErrorNote, Modal, Spinner, humanize } from "../ui/parts";

/** The longest reason `openbox checks wrong` keeps. */
export const MAX_REASON = 500;

/** What the check did, as the row's own word for it. */
const DID: Record<string, string> = { block: "Stopped it", ask: "Asked you first", note: "Noted it" };
const didOf = (occurrence: TimelineOccurrence) => DID[occurrence.action] ?? humanize(occurrence.action);
/** The sentence's verb for the dialog: what the check did to the action. */
const WHAT: Record<string, string> = { block: "stopped this", ask: "asked you about this", note: "noted this" };
/** The rule's title: the rule's id in words. */
export const ruleTitleOf = (occurrence: TimelineOccurrence) => humanize(occurrence.rule);

/** The CLI's answer, as the dialog shows it: its first line, and what else it said (a check stepping back). */
function answerOf(text: string): { first: string; more: string } {
  const [first = "", ...rest] = text.replace(/^(?:OpenBox|Catalyst):\s*/, "").split("\n");
  return { first: first.charAt(0).toUpperCase() + first.slice(1), more: rest.join("\n").trim() };
}
/** What the CLI's second line is, by the fields it came with: a step back, a step up, a step back held for the
 *  developer's confirmation, or a mark the key could not count. Any other second line is only a note. */
function noteHeading({ change, held }: { change?: string; held?: "confirm" | "uncounted" }): string {
  if (held === "confirm") return "Turn a check down to a warning?";
  if (held === "uncounted") return "Your answer wasn’t saved";
  if (change === "promoted") return "A check now blocks";
  if (change === "demoted") return "A check now only warns";
  return "More from Catalyst";
}
const RECORDED = "Marked wrong. Your answer is saved on this {device} only.";

/** Asks why an interruption was wrong, marks it, and says what the CLI answered. The screen that opens it
 *  closes it; marking reports through `onMarked` as soon as the CLI has recorded it. */
export function MarkWrongDialog({ occurrence, onClose, onMarked, labelOnly }: { occurrence: TimelineOccurrence; labelOnly?: boolean; onClose: () => void; onMarked: () => void }) {
  const cli = useCli();
  const { platform } = useApp();
  const [reason, setReason] = useState("");
  const [answer, setAnswer] = useState<{ text: string; change?: string; held?: "confirm" | "uncounted" } | null>(null);
  const field = useId();
  const title = ruleTitleOf(occurrence);

  async function submit() {
    const why = reason.trim();
    const out = await cli.run(["checks", "wrong", occurrence.occurrence_id, ...(why ? ["--reason", why] : [])]);
    if (!out || out.kind === "error") return;
    if (out.kind !== "result" || !out.ok) { cli.setError("Catalyst couldn’t record this answer. Try again."); return; }
    const { text, change, needs_confirmation, not_counted } = out.body;
    setAnswer({
      text: typeof text === "string" && text !== "" ? text : withDevice(RECORDED, platform.strings.device),
      ...(typeof change === "string" && { change }),
      ...(needs_confirmation === true ? { held: "confirm" as const } : not_counted === true ? { held: "uncounted" as const } : {}),
    });
    onMarked();
  }

  if (answer) {
    const { first, more } = answerOf(answer.text);
    return (
      <Modal label="Marked wrong" title="Marked wrong" icon="check" onClose={onClose} actions={<Button variant="primary" autoFocus onClick={onClose}>Done</Button>}>
        <div className="flex flex-col gap-3 text-sm text-secondary-foreground">
          <p data-slot="wrong-answer">{first}</p>
          {more && <Callout tone={answer.held ? "warn" : "brand"} icon="shield" title={noteHeading(answer)}><span data-slot="wrong-change" className="whitespace-pre-line">{more}</span></Callout>}
        </div>
      </Modal>
    );
  }
  return (
    <Modal label="This is wrong" title="Mark this as wrong?" icon="shield"
      actions={<>
        <Button onClick={onClose} disabled={cli.busy}>Cancel</Button>
        <Button variant="primary" onClick={() => void submit()} disabled={cli.busy}>{cli.busy && <Spinner />}{cli.error ? "Try again" : "Mark as wrong"}</Button>
      </>}>
      <div className="flex flex-col gap-4 text-sm text-secondary-foreground">
        <p>{title} {WHAT[occurrence.action] ?? "flagged this"}. If it shouldn’t have, tell us. Your answer stays on this {platform.strings.device}{labelOnly ? " and does not change the check’s mode." : ". If a check is wrong often enough, Catalyst turns it down to a warning."}</p>
        <Field label="Why was it wrong? (optional)" htmlFor={field} hint={<span aria-live="polite">{reason.length} of {MAX_REASON}</span>}>
          <Textarea id={field} value={reason} maxLength={MAX_REASON} rows={3} autoFocus disabled={cli.busy} onChange={(event) => setReason(event.target.value)} />
        </Field>
        <ErrorNote message={cli.error} />
      </div>
    </Modal>
  );
}

/**
 * The interruptions a check issued for one action, each with its own "This is wrong" button, or a quiet
 * "Marked wrong" once answered. A row with several lists one per interruption, named by its rule. Marking
 * shows at once without reading the timeline again, and reports through `onMarked` so the screen that
 * kept the document keeps the answer too.
 */
export function OccurrenceList({ occurrences, onMarked }: { occurrences: TimelineOccurrence[]; onMarked?: (occurrenceId: string) => void }) {
  const [marked, setMarked] = useState<ReadonlySet<string>>(new Set());
  const [asking, setAsking] = useState<TimelineOccurrence | null>(null);
  if (occurrences.length === 0) return null;
  return (
    <>
      <ul data-slot="occurrences" className="flex min-w-0 flex-1 flex-col gap-2">
        {occurrences.map((occurrence) => {
          const done = occurrence.marked_wrong || marked.has(occurrence.occurrence_id);
          const title = ruleTitleOf(occurrence);
          return (
            <li key={occurrence.occurrence_id} className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
              <span className="min-w-0 flex-1 wrap-anywhere"><span className="font-medium">{title}</span> <span className="text-xs text-muted-foreground">· {didOf(occurrence)}</span></span>
              {done
                ? <Badge>Marked wrong</Badge>
                : <Button variant="secondary" size="sm" aria-label={`This is wrong: ${title}`} onClick={() => setAsking(occurrence)}>This is wrong</Button>}
            </li>
          );
        })}
      </ul>
      {asking && <MarkWrongDialog key={asking.occurrence_id} occurrence={asking} onClose={() => setAsking(null)}
        onMarked={() => { setMarked((shown) => new Set(shown).add(asking.occurrence_id)); onMarked?.(asking.occurrence_id); }} />}
    </>
  );
}
