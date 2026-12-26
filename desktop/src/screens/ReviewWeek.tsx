import { useState, type ReactNode } from "react";
import { useCli, useDocument } from "../app-context";
import { asOfNow } from "../cli/as-of";
import { isReview, type ReviewRule } from "../cli/types";
import { AlignmentReview } from "../ui/alignment-review";
import { Button } from "../ui/controls";
import { Note, Page, Stack } from "../ui/layout";
import { Pager } from "../ui/Pager";
import { Badge, ErrorNote, Loading, PanelError, clock, humanize, type Tone, when } from "../ui/parts";
import { useShell } from "../ui/window";
import { EmptyCard, EventRow, ListCard, RowButton } from "./activity-row";
import QualityCard from "./quality-card";

/**
 * The review's suggested fix (`openbox safety set <check> <mode>` or
 * `openbox safety preset <name>`) as a `config set` change, so the app never
 * edits files itself. Anything else is shown as text only.
 */
export function changeOf(fix: string): Record<string, string> | null {
  const t = fix.trim().split(/\s+/);
  if (t[0] !== "openbox" || t[1] !== "safety") return null;
  if (t[2] === "set" && t.length === 5 && t[3] && t[4]) return { [`safety.checks.${t[3]}`]: t[4] };
  if (t[2] === "preset" && t.length === 4 && t[3]) return { "safety.preset": t[3] };
  return null;
}

/** The button text for a suggested change. */
function changeLabel(change: Record<string, string>): string {
  const [key, value] = Object.entries(change)[0] ?? ["", ""];
  if (key === "safety.preset") return `Switch to ${humanize(value)}`;
  if (value === "monitor") return "Only watch this check";
  if (value === "off") return "Turn this check off";
  return `Set this check to ${value}`;
}

/** A page read that keeps the first page as the stable alignment summary. */
function useReviewPages(since: "7d" | "30d", snapshot: string) {
  const [state, setState] = useState<{ since: string; page: number }>({ since, page: 1 });
  const current = state.since === since ? state : { since, page: 1 };
  if (current !== state) setState(current);
  const baseArgs = ["review", "--since", since, "--as-of", snapshot];
  const laterArgs = current.page > 1 ? ["review", "--since", since, "--page", String(current.page), "--as-of", snapshot] : null;
  const base = useDocument(baseArgs, isReview);
  const later = useDocument(laterArgs, isReview);
  const document = current.page > 1 ? later.doc : base.doc;
  const sourceInfo = document?.page ?? (current.page > 1 ? base.doc?.page : undefined);
  const page = sourceInfo && current.page > 1 ? { ...sourceInfo, number: current.page } : sourceInfo;
  return {
    document,
    summary: base.doc,
    error: base.error ?? (current.page > 1 ? later.error : null),
    loading: base.loading || (current.page > 1 && later.loading),
    reload: base.reload,
    page,
    goTo: (number: number) => setState((previous) => ({ ...previous, page: number })),
  };
}

/** A record's word and tone: calm throughout, since nothing here is an alarm. */
const KIND: Record<string, [label: string, tone: Tone]> = {
  stopped: ["Blocked", "err"], asked: ["Asked", "brand"], noted: ["Warned", "warn"], marked_wrong: ["Marked wrong", "gray"],
  restored: ["Restored", "ok"], promoted: ["Moved to Block", "brand"], demoted: ["Moved back to Warn", "warn"],
};
/** The interruptions a developer can mark wrong. */
const WRONGABLE = new Set(["stopped", "asked", "noted"]);

/** A catalogue code such as "ATR-2026-00217" names nothing to a person. */
const CODE = /^[A-Z]{2,6}[-_ ]?\d{4}[-_ ]?\d{3,}$/;

function ruleTitle(rule: ReviewRule): string {
  const title = rule.title?.trim();
  if (title && !CODE.test(title)) return title;
  return rule.kind === "safety" ? "Built-in check" : "Blocked by a rule";
}

/** When the rule last acted, as a sentence: "Last blocked today at 15:15". */
function lastLine(rule: ReviewRule): string {
  const d = new Date(rule.last_at);
  const verb = rule.blocked > 0 ? "Last blocked" : "Last seen";
  if (Number.isNaN(d.getTime())) return `${verb} ${rule.last_at}`;
  const day = d.toDateString() === new Date().toDateString() ? "today" : d.toLocaleDateString([], { month: "short", day: "numeric" });
  return `${verb} ${day} at ${clock(rule.last_at)}`;
}

/** A rule's blocks, then what you did about them, only what happened: "2 blocked · 1 retry allowed · 3 always allowed". */
function reportsOf(rule: ReviewRule): string {
  const wrong = rule.wrong + rule.false_alarm;
  return [
    `${rule.blocked.toLocaleString()} blocked`,
    rule.allowed_once > 0 && `${rule.allowed_once} ${rule.allowed_once === 1 ? "retry" : "retries"} allowed`,
    rule.allowed_always > 0 && `${rule.allowed_always} always allowed`,
    wrong > 0 && `${wrong} reported wrong`,
    rule.real_attack > 0 && `${rule.real_attack} reported as ${rule.real_attack === 1 ? "an attack" : "attacks"}`,
    (rule.useful_block ?? 0) > 0 && `${rule.useful_block} marked helpful`,
  ].filter(Boolean).join(" · ");
}

/** A review panel's column: inset as a page on its own, flush inside the Activity tab that embeds it. */
export function ReviewShell({ embedded, children }: { embedded: boolean; children: ReactNode }) {
  return embedded ? <Stack className="min-w-0">{children}</Stack> : <Page>{children}</Page>;
}

/**
 * How each rule and safety check behaved (`review --since <window>`), latest first, ten a page as the
 * CLI pages them: a card per rule with its blocks and what you did about them, then the window's records
 * for that rule, each with Wrong? (`checks wrong`) or Marked wrong; the window's quality card follows.
 * A suggested change applies through `config set`; the rule's name opens the rule (`onOpen`).
 */
export default function ReviewWeek({
  since,
  onOpen,
  showAlignment = true,
  embedded = false,
}: {
  since: "7d" | "30d";
  onOpen?: (rule: ReviewRule) => void;
  showAlignment?: boolean;
  embedded?: boolean;
}) {
  const [snapshot] = useState(asOfNow);
  const review = useReviewPages(since, snapshot);
  const save = useCli();
  const rules = review.document?.rules ?? [];
  const [applied, setApplied] = useState<Set<string>>(new Set());
  const shell = useShell();
  const mark = useCli();
  const [marked, setMarked] = useState<ReadonlySet<string>>(new Set());
  // The window's recent records, newest first, from the first page so paging never changes them.
  const records = review.summary?.quality?.items ?? [];
  const wrongIds = new Set(records.filter((item) => item.kind === "marked_wrong" && item.occurrence_id).map((item) => item.occurrence_id!));
  const itemsOf = (rule: ReviewRule) => records.filter((item) => item.kind !== "marked_wrong" && (item.rule === rule.rule || (!item.rule && item.check === rule.rule)));

  /** Marks one interruption wrong (`checks wrong`); it counts toward reviewing the rule. */
  async function markWrong(occurrence: string) {
    const out = await mark.run(["checks", "wrong", occurrence]);
    if (out && out.kind === "result" && out.ok) setMarked((current) => new Set(current).add(occurrence));
  }

  async function apply(rule: string, changes: Record<string, string>) {
    const out = await save.run(["config", "set"], { changes });
    if (out && out.kind === "result" && out.ok) setApplied((current) => new Set(current).add(rule));
  }

  return (
    <ReviewShell embedded={embedded}>
      <PanelError title="Couldn’t load rule activity" message={review.error} onRetry={review.reload} />
      <ErrorNote message={save.error ?? mark.error} />
      {!review.document && !review.error && review.loading && <Loading label="Loading rule activity…" className="py-5" />}
      {showAlignment && review.summary?.alignment && <AlignmentReview summary={review.summary.alignment} />}
      {review.document && rules.length === 0 && (
        <EmptyCard title="No rule activity">When a rule warns, asks or blocks, you’ll see which one and how often.</EmptyCard>
      )}
      {rules.map((rule) => {
        const change = rule.fix ? changeOf(rule.fix) : null;
        const title = ruleTitle(rule);
        const items = itemsOf(rule);
        return (
          <ListCard
            key={`${rule.kind}-${rule.rule}`}
            label={title}
            title={onOpen ? <Button variant="link" className="h-auto p-0 text-left font-heading text-base font-semibold whitespace-normal text-foreground" onClick={() => onOpen(rule)}>{title}</Button> : title}
            summary={
              <span className="flex flex-wrap items-center justify-end gap-2">
                {rule.noisy && <Badge tone="warn">Fires often</Badge>}
                {change && !applied.has(rule.rule) && (
                  <Button variant="secondary" size="sm" onClick={() => void apply(rule.rule, change)} disabled={save.busy}>{changeLabel(change)}</Button>
                )}
                {applied.has(rule.rule) && <Badge>Applied</Badge>}
                <span className="tabular-nums">{reportsOf(rule)}</span>
              </span>
            }
          >
            {items.map((item, index) => {
              const id = item.occurrence_id;
              const wrong = (id && (wrongIds.has(id) || marked.has(id))) || item.kind === "marked_wrong";
              const [label, tone] = KIND[item.kind] ?? [humanize(item.kind), "gray" as Tone];
              return (
                <EventRow
                  key={`${item.kind}-${item.at}-${id ?? index}`}
                  onOpen={item.session_ref ? () => shell.openSession(item.session_ref!, "timeline") : undefined}
                  title={<span className="block truncate">{item.text ?? humanize(item.check ?? item.rule ?? rule.rule)}</span>}
                  meta={<time dateTime={item.at} className="tabular-nums">{when(item.at)}</time>}
                  status={<Badge tone={tone}>{label}</Badge>}
                  action={wrong
                    ? item.kind !== "marked_wrong" && <Badge>Marked wrong</Badge>
                    : id && WRONGABLE.has(item.kind) && <RowButton label={`Wrong? ${title}`} disabled={mark.busy} onClick={() => void markWrong(id)}>Wrong?</RowButton>}
                />
              );
            })}
            {items.length === 0 && <div className="px-6 py-3"><Note>{lastLine(rule)}</Note></div>}
          </ListCard>
        );
      })}
      {review.page && review.page.pages > 1 && <Pager page={review.page} onPage={review.goTo} summary={false} />}
      {/* The quality card reads the first page's document, so paging the rules above never changes it. */}
      {review.summary && <QualityCard quality={review.summary.quality} since={since} />}
    </ReviewShell>
  );
}
