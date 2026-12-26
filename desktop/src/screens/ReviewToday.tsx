import { useState } from "react";
import { cn } from "cn";
import { useDocument, useScanController, type ScanController } from "../app-context";
import { asOfNow } from "../cli/as-of";
import { isToday, type PageInfo, type TodayDoc, type TodayEntry } from "../cli/types";
import { AlignmentReview } from "../ui/alignment-review";
import { Button } from "../ui/controls";
import { TechnicalDetails } from "../ui/disclosure";
import { USEFUL_BLOCK_LABEL, actionDetailsText, actionOf, headlineOf, verdictOf } from "../ui/findings";
import { KeyValue, Note, OPENS, SettingRow, opens } from "../ui/layout";
import { Paged, Pager } from "../ui/Pager";
import { Badge, Card, Drawer, IconTile, Loading, PanelError, Verdict, clock, humanize, type Tone } from "../ui/parts";
import { EmptyCard, EventRow, ListCard, RowButton } from "./activity-row";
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

/** The Security Check's last result: what its line says and its status. */
function scanState(scan: ScanController): { caption: string; label: string; tone: Tone } {
  if (scan.status === "running") return { caption: "Checking…", label: "Checking", tone: "brand" };
  const summary = scan.summary;
  if (!summary) return scan.status === "error" ? { caption: "The last check didn’t finish.", label: "Not checked", tone: "gray" } : { caption: "Not checked yet.", label: "Not checked", tone: "gray" };
  const found = summary.counts.findings;
  const partial = summary.outcome === "partial" ? " Some items could not be checked." : "";
  if (found === 0) return { caption: `No issues flagged in the items checked.${partial}`, label: "Checked", tone: "ok" };
  return { caption: `${found.toLocaleString()} ${found === 1 ? "issue" : "issues"} flagged in the items checked.${partial}`, label: `${found.toLocaleString()} flagged`, tone: "warn" };
}

/** The Security Check of this {device}'s agent settings, instructions and connected tools, from its last run. */
function SecurityCheck({ onOpen }: { onOpen?: () => void }) {
  const scan = useScanController();
  const state = scanState(scan);
  return (
    <ListCard title="Security Check" label="Security Check">
      <EventRow
        title="Agent settings, instructions and connected tools"
        meta={state.caption}
        status={<Badge tone={state.tone}>{state.label}</Badge>}
        action={onOpen && <Button variant="link" size="sm" onClick={onOpen}>See results</Button>}
      />
    </ListCard>
  );
}

/** One flagged action: what matched, then what the action was, what was kept of it and when, its
 *  verdict, and Decide (it waits for your answer) or View (it opens the finding). */
function FindingRow({ entry, onOpen, onDecide, tour }: { entry: TodayEntry; onOpen: (entry: TodayEntry) => void; onDecide?: () => void; tour?: string }) {
  const waiting = entry.outcome === "needs_answer" && onDecide;
  const headline = headlineOf(entry);
  return (
    <EventRow
      tour={tour}
      onOpen={() => onOpen(entry)}
      mark={<IconTile icon="shield" tone={verdictOf(entry) === "BLOCK" ? "danger" : "brand"} />}
      title={<span className="block truncate">{headline}</span>}
      meta={
        <span className="block truncate">
          {[actionOf(entry), actionDetailsText(entry)].join(" · ")} · <time dateTime={entry.ts} className="tabular-nums">{clock(entry.ts)}</time>
          {entry.report === "useful_block" && ` · ${USEFUL_BLOCK_LABEL}`}
        </span>
      }
      status={<Verdict verdict={verdictOf(entry)} />}
      action={waiting ? <RowButton label={`Decide ${headline}`} onClick={onDecide}>Decide</RowButton> : <RowButton label={`View ${headline}`} onClick={() => onOpen(entry)}>View</RowButton>}
    />
  );
}

/** One of today's paged lists inside Flagged in sessions, with its own pager when it runs past a page. */
function FindingList({ list, onOpen, onDecide, tour }: { list: ReturnType<typeof useSection>; onOpen: (entry: TodayEntry) => void; onDecide?: () => void; tour?: string }) {
  return (
    <>
      {list.loading ? <Loading label="Loading findings…" className="px-6 py-4" /> : !list.error && list.entries.map((entry, index) => (
        <FindingRow key={`${entry.finding_id}-${entry.ts}`} entry={entry} onOpen={onOpen} onDecide={onDecide} tour={index === 0 ? tour : undefined} />
      ))}
      {list.info && list.info.pages > 1 && (
        <div className="border-t px-6">
          <Pager page={list.info} onPage={list.goTo} summary={false} />
        </div>
      )}
    </>
  );
}

/**
 * Findings: the Security Check's last result, then what was flagged in sessions today (`today`):
 * blocked actions first, then the ones you allowed, each paged by the CLI ten a page. A row opens the
 * finding; one waiting for your answer offers Decide. Watched and acknowledged checks follow when
 * there are any; a Watched row opens a drawer that leads to Built-in checks. The scanner's state sits
 * under Technical details. Refresh is the window's (⌘R), which reads the day again.
 */
export default function ReviewToday({
  onOpen,
  onOpenSafety,
  onOpenScan,
  onDecide,
  showAlignment = true,
  embedded = false,
}: {
  onOpen: (entry: TodayEntry) => void;
  /** Opens Settings → Safety Checks, where a watched check can be set to block. */
  onOpenSafety?: () => void;
  /** Opens the Security Check's own results. */
  onOpenScan?: () => void;
  /** Opens Decisions, where a finding waiting for your answer is answered. */
  onDecide?: () => void;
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
  const flagged = blockedTotal + allowedTotal;
  const summary = [`${flagged.toLocaleString()} flagged`, blockedTotal > 0 && `${blockedTotal.toLocaleString()} blocked`, allowedTotal > 0 && `${allowedTotal.toLocaleString()} allowed by you`].filter(Boolean).join(" · ");

  return (
    <ReviewShell embedded={embedded}>
      <SecurityCheck onOpen={onOpenScan} />
      <PanelError title="Couldn’t load findings" message={today.error ?? blocked.error ?? allowed.error} onRetry={today.reload} />
      {!d && !today.error && <Loading label="Loading today’s findings…" className="py-5" />}
      {showAlignment && d?.alignment && <AlignmentReview summary={d.alignment} />}
      {d && flagged === 0 && <EmptyCard title="No findings">Warnings about private data and risky commands appear here.</EmptyCard>}
      {d && flagged > 0 && (
        <ListCard title="Flagged in sessions" label="Flagged in sessions" summary={summary}>
          {blockedTotal > 0 && <FindingList list={blocked} onOpen={onOpen} onDecide={onDecide} tour="activity-finding" />}
          {allowedTotal > 0 && <FindingList list={allowed} onOpen={onOpen} onDecide={onDecide} tour={blockedTotal > 0 ? undefined : "activity-finding"} />}
        </ListCard>
      )}
      {d && d.watched.length > 0 && (
        <Card title="Seen today">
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
                description={a.type === "wrong" ? "Marked wrong" : humanize(a.type)}
                control={<time dateTime={a.at} className="w-16 text-right text-xs text-muted-foreground tabular-nums">{clock(a.at)}</time>}
              >
                <TechnicalDetails items={[{ label: "Rule ID", value: a.rule, mono: true }]} />
              </SettingRow>
            ))}
          </Paged>
        </Card>
      )}
      {d && (
        <TechnicalDetails items={[
          { label: "Found by", value: d.scanner, mono: true },
          ...(d.rules ? [{ label: "Rules", value: `${humanize(d.rules.state)} · ${d.rules.rules}` }] : []),
        ]} />
      )}
      {watching && (
        <Drawer
          label={humanize(watching.category)}
          onClose={() => setWatching(null)}
          head={<h2 className="font-heading text-lg font-semibold text-foreground">{humanize(watching.category)}</h2>}
          foot={onOpenSafety && <Button variant="secondary" onClick={() => { setWatching(null); onOpenSafety(); }}>Open built-in checks</Button>}
        >
          <KeyValue variant="plain" items={[{ label: "Seen today", value: watching.count.toLocaleString() }, { label: "Outcome", value: <Badge>Warned only — Catalyst didn’t stop it</Badge> }]} />
          <Note className="mt-4">To stop this kind of action, add a rule on the Rules page.</Note>
        </Drawer>
      )}
    </ReviewShell>
  );
}
