import { useState } from "react";
import { cn } from "cn";
import { useDocument } from "../app-context";
import { asOfNow } from "../cli/as-of";
import { isToday, type PageInfo, type TodayDoc, type TodayEntry } from "../cli/types";
import { AlignmentReview } from "../ui/alignment-review";
import { Button } from "../ui/controls";
import { TechnicalDetails } from "../ui/disclosure";
import { FindingRows } from "../ui/findings";
import { KeyValue, Note, OPENS, SettingRow, metricRow, opens } from "../ui/layout";
import { Paged, Pager } from "../ui/Pager";
import { Badge, Card, Drawer, EmptyState, Loading, Metric, PanelError, clock, humanize } from "../ui/parts";
import { ReviewShell } from "./ReviewWeek";

type Section = "blocked" | "allowed";

const PAGE = { blocked: "blocked_page", allowed: "allowed_page" } as const;

/**
 * One of today's paged lists. Every read carries the panel's snapshot; later pages reuse it so
 * AppProvider's bare `today` refresh cannot shift the view.
 */
function useSection(section: Section, base: TodayDoc | null, snapshot: string) {
  const [page, setPage] = useState(1);
  const laterArgs = page > 1 ? ["today", "--section", section, "--page", String(page), "--as-of", snapshot] : null;
  const later = useDocument(laterArgs, isToday);
  const shown = page > 1 ? later.doc : base;
  const sourceInfo: PageInfo | null = shown?.[PAGE[section]] ?? (page > 1 ? base?.[PAGE[section]] ?? null : null);
  const info: PageInfo | null = sourceInfo && page > 1 ? { ...sourceInfo, number: page } : sourceInfo;
  return {
    entries: shown?.[section] ?? [],
    info,
    error: page > 1 ? later.error : null,
    loading: page > 1 ? later.loading : false,
    goTo: setPage,
  };
}

/** A paged group of findings in its own card: Blocked, or Allowed by You. */
function FindingGroup({ title, verdict, list, onOpen, tour }: { title: string; verdict: string; list: ReturnType<typeof useSection>; onOpen: (entry: TodayEntry) => void; /** The product tour's name for its first row. */ tour?: string }) {
  return (
    <Card title={title}>
      {list.loading ? <Loading label={`Loading ${title.toLowerCase()}…`} className="px-6 py-4" /> : !list.error && <FindingRows entries={list.entries} verdict={verdict} onOpen={onOpen} tour={tour} />}
      {list.info && list.info.pages > 1 && (
        <div className="border-t px-6">
          <Pager page={list.info} onPage={list.goTo} summary={false} />
        </div>
      )}
    </Card>
  );
}

/**
 * Today's findings (`today`): the day in four figures, then each group that has anything in it.
 * Blocked and Allowed by You are paged by the CLI, ten a page, and a row opens the finding; a
 * Watched Today row opens a drawer that leads to Safety Checks. The scanner's state sits under
 * Technical details. Refresh is the window's (⌘R), which reads the day again.
 */
export default function ReviewToday({
  onOpen,
  onOpenSafety,
  showAlignment = true,
  embedded = false,
}: {
  onOpen: (entry: TodayEntry) => void;
  /** Opens Settings → Safety Checks, where a watched check can be set to block. */
  onOpenSafety?: () => void;
  showAlignment?: boolean;
  embedded?: boolean;
}) {
  const [snapshot] = useState(asOfNow);
  const today = useDocument(["today", "--as-of", snapshot], isToday);
  const [watching, setWatching] = useState<{ category: string; count: number } | null>(null);
  const d = today.doc;
  const blocked = useSection("blocked", d, snapshot);
  const allowed = useSection("allowed", d, snapshot);
  const blockedTotal = blocked.info?.total ?? 0;
  const allowedTotal = allowed.info?.total ?? 0;
  const watchedTotal = d?.watched.reduce((n, w) => n + w.count, 0) ?? 0;
  const quiet = d && blockedTotal === 0 && allowedTotal === 0 && d.watched.length === 0 && d.acknowledged.length === 0;

  return (
    <ReviewShell embedded={embedded}>
      <PanelError title="Couldn't load findings" message={today.error ?? blocked.error ?? allowed.error} onRetry={today.reload} />
      {!d && !today.error && <Loading label="Loading today's findings…" className="py-5" />}
      {showAlignment && d?.alignment && <AlignmentReview summary={d.alignment} />}
      {d && (
        <div className={metricRow(4)}>
          <Metric label="Blocked" value={blockedTotal.toLocaleString()} />
          <Metric label="Allowed by you" value={allowedTotal.toLocaleString()} />
          <Metric label="Watched" value={watchedTotal.toLocaleString()} />
          <Metric label="Acknowledged" value={d.acknowledged.length.toLocaleString()} />
        </div>
      )}
      {quiet && <Card><EmptyState title="Nothing blocked today" /></Card>}
      {blockedTotal > 0 && <FindingGroup title="Blocked" verdict="BLOCK" list={blocked} onOpen={onOpen} tour="activity-finding" />}
      {allowedTotal > 0 && <FindingGroup title="Allowed by You" verdict="ALLOW" list={allowed} onOpen={onOpen} />}
      {d && d.watched.length > 0 && (
        <Card title="Watched Today">
          <Paged rows={d.watched}>
            {(rows) => rows.map((w) => (
              <SettingRow
                key={w.category}
                {...opens(() => setWatching(w))}
                className={cn("items-center", OPENS)}
                title={<span className="font-normal">{humanize(w.category)}</span>}
                control={<span className="text-sm text-muted-foreground tabular-nums">{w.count.toLocaleString()}</span>}
              />
            ))}
          </Paged>
        </Card>
      )}
      {d && d.acknowledged.length > 0 && (
        <Card title="Acknowledged">
          <Paged rows={d.acknowledged}>
            {(rows) => rows.map((a) => (
              <SettingRow
                key={`${a.at}-${a.rule}`}
                title={<span data-user-content="" className="block font-normal wrap-anywhere">{a.reason}</span>}
                description={a.type === "wrong" ? "Wrong flag" : humanize(a.type)}
                control={<time dateTime={a.at} className="w-16 text-right text-xs text-muted-foreground tabular-nums">{clock(a.at)}</time>}
              >
                <TechnicalDetails items={[{ label: "Rule key", value: a.rule, mono: true }]} />
              </SettingRow>
            ))}
          </Paged>
        </Card>
      )}
      {d && (
        <TechnicalDetails items={[
          { label: "Scanner", value: d.scanner, mono: true },
          ...(d.rules ? [{ label: "Rules", value: `${humanize(d.rules.state)} · ${d.rules.rules}` }] : []),
        ]} />
      )}
      {watching && (
        <Drawer
          label={humanize(watching.category)}
          onClose={() => setWatching(null)}
          head={<h2 className="font-heading text-lg font-semibold text-foreground">{humanize(watching.category)}</h2>}
          foot={onOpenSafety && <Button variant="secondary" onClick={() => { setWatching(null); onOpenSafety(); }}>Open Safety Checks</Button>}
        >
          <KeyValue variant="plain" items={[{ label: "Seen today", value: watching.count.toLocaleString() }, { label: "Outcome", value: <Badge>Watched, not blocked</Badge> }]} />
          <Note className="mt-4">To block this kind of action, set its check to Block in Safety Checks.</Note>
        </Drawer>
      )}
    </ReviewShell>
  );
}
