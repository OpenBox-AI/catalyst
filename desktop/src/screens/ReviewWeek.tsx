import { useState, type ReactNode } from "react";
import { cn } from "cn";
import { useCli, useDocument } from "../app-context";
import { asOfNow } from "../cli/as-of";
import { isReview, type ReviewRule } from "../cli/types";
import { AlignmentReview } from "../ui/alignment-review";
import { Button } from "../ui/controls";
import { OPENS, Page, SettingRow, Stack, opens } from "../ui/layout";
import { Pager } from "../ui/Pager";
import { Badge, Card, EmptyState, ErrorNote, Loading, PanelError, humanize } from "../ui/parts";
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

function ruleTitle(rule: ReviewRule): string {
  if (rule.title?.trim()) return rule.title.trim();
  return rule.kind === "safety" ? "Safety check" : "Rule block";
}

/** What you did about the rule's blocks, only what happened: "1 allowed once · 3 allowed always". */
function reportsOf(rule: ReviewRule): string {
  const wrong = rule.wrong + rule.false_alarm;
  return [
    rule.allowed_once > 0 && `${rule.allowed_once} allowed once`,
    rule.allowed_always > 0 && `${rule.allowed_always} allowed always`,
    wrong > 0 && `${wrong} reported wrong`,
    rule.real_attack > 0 && `${rule.real_attack} reported as attack`,
    (rule.useful_block ?? 0) > 0 && `${rule.useful_block} marked helpful`,
  ].filter(Boolean).join(" · ");
}

/** A review panel's column: inset as a page on its own, flush inside the Activity tab that embeds it. */
export function ReviewShell({ embedded, children }: { embedded: boolean; children: ReactNode }) {
  return embedded ? <Stack className="min-w-0">{children}</Stack> : <Page>{children}</Page>;
}

/**
 * How each rule and safety check behaved (`review --since <window>`), latest first, ten a page as the
 * CLI pages them: its blocks, and what you did about them only when you did something, under the window's
 * quality card. A suggested change applies through `config set`; a row opens the rule (`onOpen`).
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

  async function apply(rule: string, changes: Record<string, string>) {
    const out = await save.run(["config", "set"], { changes });
    if (out && out.kind === "result" && out.ok) setApplied((current) => new Set(current).add(rule));
  }

  return (
    <ReviewShell embedded={embedded}>
      <PanelError title="Couldn't load rule activity" message={review.error} onRetry={review.reload} />
      <ErrorNote message={save.error} />
      {!review.document && !review.error && review.loading && <Loading label="Loading rule activity…" className="py-5" />}
      {showAlignment && review.summary?.alignment && <AlignmentReview summary={review.summary.alignment} />}
      {/* The quality card reads the first page's document, so paging the rules below never changes it. */}
      {review.summary && <QualityCard quality={review.summary.quality} since={since} />}
      {review.document && (
        <Card>
          {rules.length === 0 && <EmptyState title={`No rule activity in the last ${since === "7d" ? "7" : "30"} days`} />}
          {rules.map((rule) => {
            const change = rule.fix ? changeOf(rule.fix) : null;
            const reports = reportsOf(rule);
            return (
              <SettingRow
                key={`${rule.kind}-${rule.rule}`}
                {...(onOpen ? opens(() => onOpen(rule)) : {})}
                className={cn("items-center", onOpen && OPENS)}
                title={<span className="block truncate font-normal">{ruleTitle(rule)}</span>}
                description={reports || undefined}
                control={
                  <>
                    {rule.noisy && <Badge tone="warn">Noisy</Badge>}
                    {change && !applied.has(rule.rule) && (
                      // The change is its own action: pressing it never also opens the rule.
                      <Button variant="secondary" size="sm" onClick={(event) => { event.stopPropagation(); void apply(rule.rule, change); }} onKeyDown={(event) => event.stopPropagation()} disabled={save.busy}>
                        {changeLabel(change)}
                      </Button>
                    )}
                    {applied.has(rule.rule) && <Badge>Applied</Badge>}
                    <span className="text-xs whitespace-nowrap text-muted-foreground tabular-nums">{rule.blocked.toLocaleString()} blocked</span>
                  </>
                }
              />
            );
          })}
          {review.page && review.page.pages > 1 && (
            <div className="border-t px-6">
              <Pager page={review.page} onPage={review.goTo} summary={false} />
            </div>
          )}
        </Card>
      )}
    </ReviewShell>
  );
}
