import { Fragment, useEffect, useEffectEvent, useLayoutEffect, useMemo, useRef, useState } from "react";
import { cn } from "cn";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { useApp } from "../app-context";
import { timelineFilterNames, type TimelineDoc, type TimelineFilters, type TimelineFreshDoc, type TimelineListDoc, type TimelineRawDoc } from "../cli/types";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { DataTable, FIT_CELL, Note, Stack, Sub } from "../ui/layout";
import { Card, EmptyState, Loading, when } from "../ui/parts";
import SessionActivityDetail, { EvidenceDetail, EvidenceRecord, TimelineFailure, TimelineReadError, readTimeline, timelineError } from "./SessionActivityDetail";
import SessionActivityList, { type ActionReason, askedTo, countsOf, heldAction, type TimelineSelection } from "./SessionActivityList";
import { useShell } from "../ui/window";
import { SegmentedControl } from "../ui/controls";
import { agentOf, commandNotice } from "./timeline-actions";
import { DecisionSummary, type DecisionView, isDecisionView } from "./decision-summary";
import { prependOlder } from "./timeline-pages";
import type { TransferReview } from "../cli/types";
import { TransferReviewNotice } from "./transfer-review";

/** What the timeline shows: every action, only what needs a look, what was blocked, what failed, the files
 *  the agent changed, the records behind one number of the decision summary, or the raw trace. */
export type TimelineView = "all" | "attention" | "blocked" | "failed" | "changes" | DecisionView | "raw";
/** The views the filter above the log offers, in its order; the raw trace is a link beside it, and the
 *  decision summary's numbers open theirs. */
const CHIPS: { value: Exclude<TimelineView, DecisionView | "raw">; label: string }[] = [
  { value: "all", label: "All" }, { value: "attention", label: "Needs a look" }, { value: "blocked", label: "Blocked" }, { value: "failed", label: "Failed" }, { value: "changes", label: "Changed files" },
];

type Mode = "list" | "raw" | "raw_fresh";
/** `cursors` pages the frozen raw trace; the conversation reads older pages from its own document. */
type Request = { mode: Mode; query: string; attention: boolean; view: TimelineView; filters: TimelineFilters; cursors: string[]; freshPage: number; revision: number };
type Page = TimelineListDoc | TimelineRawDoc | TimelineFreshDoc;
/**
 * `view`, `query` and `filters` come from the session toolbar (its Show pop-up, search field and
 * Filters). `onClearFilters` lets an empty filtered view offer to clear them.
 */
type Props = { sessionRef: string; transferReview?: TransferReview; initialActivity?: TimelineSelection; onInitialActivityOpened?: () => void; provider?: string; projectRoot?: string; onOpenGoal?: () => void; view?: TimelineView; onViewChange?: (view: TimelineView) => void; query?: string; filters?: TimelineFilters; onClearFilters?: () => void };
type Older = "idle" | "loading" | "failed";
/** How far above the conversation's top an older page starts loading, so it is usually there before the reader is. */
const OLDER_MARGIN = "400px 0px 0px 0px";
/** The longest search the CLI reads, in UTF-8 bytes. */
const MAX_QUERY_BYTES = 256;

/** What a view with nothing in it says. */
const EMPTY: Partial<Record<TimelineView, string>> = { blocked: "No confirmed Catalyst blocks in the activity loaded so far.", failed: "Nothing failed in the activity loaded so far.", changes: "The agent changed no files in the activity loaded so far.", asked: "No question to you is recorded here.", corrected: "No corrected problem is recorded here.", stopped: "No stopped action is recorded here." };

const modeOf = (view: TimelineView): Mode => (view === "raw" ? "raw" : "list");
const NO_FILTERS: TimelineFilters = {};
/** The filters a view reads with: Changed Files reads tool calls (the edits come from them), Blocked and
 *  Failed the CLI's own decision and result filters, and the decision summary's numbers only their own
 *  records. The others take the toolbar's. */
const VIEW_FILTERS: Partial<Record<TimelineView, TimelineFilters>> = { raw: {}, changes: { kind: "tool" }, blocked: { verdict: "block" }, failed: { result: "failed" }, asked: {}, corrected: {}, stopped: {} };

/** The flags for the filters that are set, in the order the CLI is sent them. */
const filterFlags = (filters: TimelineFilters): string[] =>
  timelineFilterNames.flatMap((name) => { const value = filters[name]; return value ? [`--${name}`, value] : []; });
const sameFilters = (a: TimelineFilters, b: TimelineFilters) => filterFlags(a).join(" ") === filterFlags(b).join(" ");

/** The conversation's filters, the same on its newest read and every older one. */
function listFilters(request: Request): string[] {
  return [...(request.attention ? ["--attention"] : []), ...(isDecisionView(request.view) ? ["--outcome", request.view] : []), ...filterFlags(request.filters), ...(request.query ? ["--query-stdin"] : [])];
}

export default function SessionTimeline(props: Props) {
  return <Timeline key={props.sessionRef} {...props} />;
}
function Timeline({ sessionRef, transferReview, initialActivity, onInitialActivityOpened, provider, projectRoot, onOpenGoal, view = "all", onViewChange, query = "", filters: given = NO_FILTERS, onClearFilters }: Props) {
  const { runCli } = useApp();
  // The raw trace takes no filters, whatever the toolbar still holds for the conversation.
  const filters = VIEW_FILTERS[view] ?? given;
  const [request, setRequest] = useState<Request>(() => ({ mode: modeOf(view), query, attention: view === "attention", view, filters, cursors: [""], freshPage: 1, revision: 0 }));
  const [data, setData] = useState<Page | null>(null);
  const [error, setError] = useState<TimelineReadError | null>(null);
  const [busy, setBusy] = useState(true);
  const [older, setOlder] = useState<Older>("idle");
  const [announcement, setAnnouncement] = useState("");
  const [newActivity, setNewActivity] = useState(false);
  const [selected, setSelected] = useState<TimelineSelection | null>(null);
  const [rawSelected, setRawSelected] = useState<string | null>(null);
  // What a row that needs a look has read of its action: the recorded reason and full input, by activity.
  const [reasons, setReasons] = useState<ReadonlyMap<string, ActionReason>>(new Map());
  const asked = useRef(new Set<string>());
  const shell = useShell();
  const snapshot = useRef<string | undefined>(undefined);
  const polling = useRef(false);
  const selectionButton = useRef<HTMLElement | null>(null);
  const timelineSection = useRef<HTMLElement | null>(null);
  const olderEdge = useRef<HTMLDivElement | null>(null);
  // The one part of the timeline that scrolls: the toolbar above it stays in place.
  const scroller = useRef<HTMLDivElement | null>(null);
  // A read's generation: an older page arriving after a new search, filter or refresh is dropped.
  const generation = useRef(0);
  // Where the reader was before an older page went in above them, or a request to show the newest turn.
  const anchor = useRef<{ height: number; top: number } | null>(null);
  const showNewest = useRef(false);
  const displayedSnapshot = data && "snapshot" in data ? data.snapshot : undefined;
  const agent = agentOf(provider);

  // The toolbar's view, search and filters: a change starts a new read from the newest activity.
  useEffect(() => {
    if (new TextEncoder().encode(query).length > MAX_QUERY_BYTES) {
      setError(new TimelineReadError("invalid_query"));
      return;
    }
    setSelected(null);
    setRawSelected(null);
    setRequest((r) => {
      const mode = modeOf(view);
      const attention = view === "attention";
      // Fresh diagnostics stay open until a different view is chosen.
      if ((r.mode === mode || (r.mode === "raw_fresh" && mode === "list")) && r.attention === attention && r.view === view && r.query === query && sameFilters(r.filters, filters)) return r;
      return { ...r, mode, attention, view, query, filters, cursors: [""], freshPage: 1 };
    });
  }, [view, query, filters]);

  useEffect(() => {
    let live = true;
    generation.current++;
    setBusy(true); setError(null); setOlder("idle");
    const read = async (): Promise<TimelineDoc> => {
      const base = ["timeline", "--session-ref", sessionRef];
      if (request.mode === "raw_fresh") return readTimeline(runCli, [...base, "--raw-fresh", "--page", String(request.freshPage), "--bodies"], "raw_fresh", sessionRef);
      let boundary = snapshot.current;
      // The raw trace is a frozen view: with none yet (a first read, or right after a refresh), the
      // newest conversation is read for one first, so raw never reads against an older boundary.
      if (request.mode === "raw" && !boundary) {
        const head = await readTimeline(runCli, [...base, "--from-end"], "list", sessionRef);
        if (!live || head.mode !== "list") return head;
        boundary = snapshot.current = head.snapshot;
      }
      const args = [...base, ...(boundary ? ["--snapshot", boundary] : [])];
      if (request.mode === "raw") {
        const cursor = request.cursors.at(-1);
        return readTimeline(runCli, [...args, "--raw", ...(cursor ? ["--cursor", cursor] : [])], "raw", sessionRef, boundary);
      }
      return readTimeline(runCli, [...args, "--from-end", ...listFilters(request)], "list", sessionRef, boundary, request.query ? { query: request.query } : undefined);
    };
    const boundary = snapshot.current;
    void read().then((doc) => {
      if (!live || doc.mode !== request.mode) return;
      if (doc.mode !== "list" && doc.mode !== "raw" && doc.mode !== "raw_fresh") return;
      if ("snapshot" in doc) snapshot.current = doc.snapshot;
      // The conversation opens on its newest turn; Changes reads top down.
      showNewest.current = doc.mode === "list";
      setData(doc);
    }).catch((e: unknown) => {
      if (!live) return;
      const failure = timelineError(e);
      // An older CLI's list is unreadable here, but its snapshot still opens the raw trace.
      if (failure.snapshot && !boundary) snapshot.current = failure.snapshot;
      setError(failure);
    }).finally(() => { if (live) setBusy(false); });
    return () => { live = false; };
  }, [runCli, sessionRef, request]);

  useEffect(() => {
    if (!displayedSnapshot || request.mode === "raw_fresh") return;
    let live = true;
    const check = async () => {
      if (document.visibilityState !== "visible" || polling.current) return;
      polling.current = true;
      try {
        const doc = await readTimeline(runCli, ["timeline", "--session-ref", sessionRef, "--check-snapshot", displayedSnapshot], "snapshot", sessionRef, displayedSnapshot);
        if (!live || snapshot.current !== displayedSnapshot || doc.mode !== "snapshot") return;
        if (doc.expired) setError(new TimelineReadError("snapshot_expired"));
        else if (doc.has_new_evidence) setNewActivity(true);
      } catch (e) {
        if (live && snapshot.current === displayedSnapshot) setError(timelineError(e));
      } finally { polling.current = false; }
    };
    const focused = () => { void check(); };
    const timer = window.setInterval(focused, 15000);
    window.addEventListener("focus", focused);
    document.addEventListener("visibilitychange", focused);
    return () => { live = false; clearInterval(timer); window.removeEventListener("focus", focused); document.removeEventListener("visibilitychange", focused); };
  }, [runCli, sessionRef, displayedSnapshot, request.mode]);

  // Before paint: a fresh read opens on its newest turn (or its first, when asked to), and an older page keeps
  // the reader where they were.
  useLayoutEffect(() => {
    const kept = anchor.current;
    const region = scroller.current;
    anchor.current = null;
    if (!region) return;
    if (kept) { region.scrollTop = kept.top + (region.scrollHeight - kept.height); return; }
    if (!showNewest.current) return;
    showNewest.current = false;
    region.scrollTop = region.scrollHeight;
  }, [data]);

  const current = data?.mode === request.mode ? data : null;
  const olderCursor = current?.mode === "list" ? current.page.previous_cursor : undefined;
  useEffect(() => {
    if (current?.mode !== "list" || !initialActivity) return;
    setSelected(initialActivity);
    onInitialActivityOpened?.();
  }, [current, initialActivity, onInitialActivityOpened]);

  function loadOlder() {
    if (current?.mode !== "list" || !olderCursor || older === "loading") return;
    const read = generation.current;
    setOlder("loading");
    void readTimeline(runCli, ["timeline", "--session-ref", sessionRef, "--snapshot", current.snapshot, "--cursor", olderCursor, ...listFilters(request)], "list", sessionRef, current.snapshot, request.query ? { query: request.query } : undefined).then((doc) => {
      if (read !== generation.current || doc.mode !== "list") return;
      const region = scroller.current;
      if (region) anchor.current = { height: region.scrollHeight, top: region.scrollTop };
      setData((shown) => shown?.mode === "list" ? prependOlder(doc, shown) : shown);
      setOlder("idle");
      setAnnouncement("Loaded earlier activity");
    }).catch(() => { if (read === generation.current) setOlder("failed"); });
  }
  const onOlderEdgeSeen = useEffectEvent(loadOlder);

  // Reaching the top of what is loaded reads the page before it. Observing reports the edge's position
  // straight away, so a page too short to push the edge out of view reads the next one too.
  useEffect(() => {
    const edge = olderEdge.current;
    if (!edge || !olderCursor || older !== "idle" || busy) return;
    const observer = new IntersectionObserver(([entry]) => { if (entry?.isIntersecting) onOlderEdgeSeen(); }, { root: scroller.current, rootMargin: OLDER_MARGIN });
    observer.observe(edge);
    return () => observer.disconnect();
  }, [olderCursor, older, busy]);

  /** Reads the recorded reason and full input of an action that needs a look, once, at the log's snapshot. */
  const wantReason = (id: string) => {
    const at = current?.mode === "list" ? current.snapshot : undefined;
    if (!at || snapshot.current !== at || asked.current.has(id)) return;
    asked.current.add(id);
    setReasons((shown) => new Map(shown).set(id, "loading"));
    const captured = (field: { state: string; value?: string } | undefined) => (field?.state === "captured" ? field.value : undefined);
    void readTimeline(runCli, ["timeline", "--session-ref", sessionRef, "--snapshot", at, "--activity-id", id], "activity", sessionRef, at).then((doc) => {
      if (snapshot.current !== at) return;
      if (doc.mode !== "activity" || doc.activity.activity_id !== id) throw new TimelineReadError("activity_not_found");
      const read: ActionReason = {
        reason: captured(doc.content.reason) || doc.activity.check_reason,
        input: captured(doc.activity.kind === "tool" ? doc.content.input : doc.content.input ?? doc.content.prompt),
        commandNotice: commandNotice(doc.activity, doc.content.input),
        occurrences: doc.occurrences,
        holdOutcome: doc.activity.hold_outcome,
      };
      setReasons((shown) => new Map(shown).set(id, read));
    }).catch(() => {
      if (snapshot.current !== at) return;
      asked.current.delete(id);
      setReasons((shown) => new Map(shown).set(id, "failed"));
    });
  };

  /** Keeps an answer the developer gave on a row, so the row still says it once it is closed and opened again. */
  const markedWrong = (id: string, occurrenceId: string) => setReasons((shown) => {
    const row = shown.get(id);
    if (typeof row !== "object" || !row.occurrences) return shown;
    return new Map(shown).set(id, { ...row, occurrences: row.occurrences.map((o) => (o.occurrence_id === occurrenceId ? { ...o, marked_wrong: true } : o)) });
  });

  /** Reads the newest activity again, in the view the toolbar shows. */
  function refresh() {
    snapshot.current = undefined; setNewActivity(false); setRawSelected(null);
    asked.current.clear();
    setReasons(new Map());
    setRequest((r) => ({ ...r, mode: modeOf(view), cursors: [""], freshPage: 1, revision: r.revision + 1 }));
  }
  function openFreshDiagnostics() {
    setSelected(null); setRawSelected(null);
    setRequest((r) => ({ ...r, mode: "raw_fresh", cursors: [""], freshPage: 1 }));
  }
  function closeDetail() {
    setSelected(null);
    (selectionButton.current?.isConnected ? selectionButton.current : timelineSection.current)?.focus({ preventScroll: true });
  }
  const filtered = filterFlags(request.filters).length > 0;
  // Filters win over Needs Attention and search: the CLI sends only the turns, rows and markers that
  // every flag matched, so the list shows each of them as sent, with each turn's prompt, rather than
  // re-deciding them (Needs Attention would drop a matched marker that needs no attention, search a
  // turn picked for a record with no row). The agent's prose stays out, since the list cannot tell
  // which of it the filters matched.
  const filter = request.view === "changes" ? "changes" : isDecisionView(request.view) ? "decisions" : filtered ? "filtered" : request.attention ? "attention" : request.query ? "search" : null;
  // The filter's counts come from the full, unnarrowed log, kept while another view is shown.
  const plain = current?.mode === "list" && request.view === "all" && !filtered && !request.query ? current : null;
  const fresh = useMemo(() => (plain ? countsOf(plain, agentOf(provider), projectRoot) : null), [plain, provider, projectRoot]);
  const lastCounts = useRef<ReturnType<typeof countsOf> | null>(null);
  if (fresh) lastCounts.current = fresh;
  const counts = fresh ?? lastCounts.current;
  // The numbers cover the whole session in every list, so they stay while the technical log is shown.
  const lastDecisions = useRef<TimelineListDoc["session"]["decisions"]>(undefined);
  if (current?.mode === "list") lastDecisions.current = current.session.decisions;
  const decisions = lastDecisions.current;
  const held = current?.mode === "list" && (request.view === "all" || request.view === "attention") ? heldAction(current, agent, projectRoot) : null;
  const select = (selection: TimelineSelection, trigger: HTMLElement) => { selectionButton.current = trigger; setSelected(selection); };
  const retry = () => setRequest((r) => ({ ...r, revision: r.revision + 1 }));
  // The section spans the window edge to edge, so each part sets its own gutter and the scrollbar
  // sits at the window's edge.
  return <section ref={timelineSection} tabIndex={-1} aria-label="Session activity timeline" className="@container flex min-h-0 min-w-0 flex-1 flex-col wrap-break-word">
    {newActivity && <div className="flex justify-center border-b px-(--page-gutter) py-2"><Button variant="primary" size="sm" onClick={refresh} disabled={busy}>Show new activity</Button></div>}
    {/* What to show, with how many of each, above the log; the raw trace, for diagnosis, beside it. */}
    {onViewChange && <div data-slot="timeline-filter" className="px-(--page-gutter) pt-4"><div className="mx-auto flex w-full min-w-0 flex-wrap items-center gap-3">
      <SegmentedControl label="Show" tour="timeline-show" value={view === "raw" || isDecisionView(view) ? null : view} onChange={onViewChange}
        options={CHIPS.map((chip) => ({ value: chip.value, label: chip.label, ...(counts && { count: counts[chip.value] }) }))} />
      <span className="flex-1" />
      <Button variant="tertiary" size="sm" aria-pressed={view === "raw"} onClick={() => onViewChange(view === "raw" ? "all" : "raw")}>{view === "raw" ? "Back to timeline" : "Technical log"}</Button>
    </div></div>}
    {decisions && onViewChange && <DecisionSummary decisions={decisions} view={view} onViewChange={onViewChange} />}
    {/* The newest action, held for the developer's approval: pinned above the log, since it may still be waiting. */}
    {transferReview && <div className="px-(--page-gutter) pt-3"><TransferReviewNotice review={transferReview} onOpenGoal={onOpenGoal} /></div>}
    {held && <div className="px-(--page-gutter) pt-3"><div data-slot="timeline-held" role="status" className="mx-auto flex w-full min-w-0 items-center gap-3 rounded-xl border border-badge-warning-border bg-badge-warning-bg px-4 py-2.5">
      <span className="shrink-0 rounded-full bg-background/60 px-2 py-0.5 text-xs font-semibold text-badge-warning-fg">WAITING FOR YOU</span>
      <span className="min-w-0 flex-1 text-sm">{agent.product === "the agent" ? "The agent" : agent.product} asked to {askedTo(held)} <span className="font-mono text-xs">{held.target}</span>, and Catalyst held it for your approval at {when(held.at)}.</span>
      <Button variant="primary" size="sm" onClick={(event) => select(held, event.currentTarget)}>Review</Button>
    </div></div>}
    {/* A short window keeps a usable height here and lets the page scroll instead. Relative, so the
        visually hidden labels inside are placed in here and do not stretch the page's own scroll. */}
    <div ref={scroller} data-slot="timeline-scroll" data-tour="session-timeline" className="relative min-h-64 flex-1 overflow-y-auto px-(--page-gutter) pt-6 pb-10"><div className="flex min-w-0 flex-col gap-4">
    <TimelineFailure error={error} onRetry={retry} onRefresh={refresh} />
    {error?.code === "index_unavailable" && request.mode !== "raw_fresh" && <div><Button variant="secondary" onClick={openFreshDiagnostics}>Show technical log</Button></div>}
    {busy && <Loading label="Loading timeline…" lines={current ? 1 : 3} />}
    {current && <>
      {current.mode === "list" ? <>
        <div data-slot="timeline-panels" className="min-w-0">
          <Stack gap="lg" className="mx-auto w-full min-w-0">
            <div ref={olderEdge} data-slot="timeline-older" className="flex min-w-0 flex-col">
              {olderCursor
                ? older === "loading" ? <Loading label="Loading earlier activity…" lines={2} />
                  : older === "failed" ? <Callout tone="warn" label="Earlier activity" action={<Button variant="secondary" size="sm" onClick={loadOlder}>Retry</Button>}>Couldn't load earlier activity.</Callout>
                  : <Button variant="tertiary" size="sm" className="self-center" onClick={loadOlder}>Load earlier activity</Button>
                : current.groups.length > 0 && <div role="separator" className="flex min-w-0 items-center gap-3 text-xs text-muted-foreground">
                  <span className="h-px flex-1 bg-border" aria-hidden="true" />Start of session<span className="h-px flex-1 bg-border" aria-hidden="true" />
                </div>}
            </div>
            <p role="status" className="sr-only">{announcement}</p>
            <SessionActivityList document={current} agent={agent} projectRoot={projectRoot} filter={filter} filters={request.filters} query={request.query}
              selected={selected?.id ?? null} onSelect={select} reasons={reasons} onReasonWanted={wantReason} onMarkedWrong={markedWrong} onOpenGoal={onOpenGoal} onOpenSafety={() => shell.openSettings("safety")}
              empty={<EmptyState title={EMPTY[request.view] ?? (request.attention && !filtered ? "Nothing in this view needs attention." : request.query && !filtered ? "No activities match this search." : filtered ? "No activities match these filters." : "Nothing new yet.")}>
                {!filter && "Only actions Catalyst recorded appear here. An empty list doesn’t mean the agent did nothing."}
                {filtered && !VIEW_FILTERS[request.view] && onClearFilters && <Button variant="secondary" size="sm" className="mt-2" onClick={onClearFilters}>Clear filters</Button>}
              </EmptyState>} />
          </Stack>
          {selected && <SessionActivityDetail sessionRef={sessionRef} snapshot={current.snapshot} selection={selected} agent={agent} onRefresh={refresh} onMarkedWrong={markedWrong} onOpenGoal={onOpenGoal} onClose={closeDetail} />}
        </div>
      </> : <>
        <Callout tone="neutral" label="Recorded"><div className="flex flex-wrap gap-x-4 gap-y-1">
          {current.mode === "raw_fresh" ? <><p className="text-sm">Technical log · {when(current.read_at)}</p><Note>Shows exactly what Catalyst recorded.</Note></> : <Note>Snapshot</Note>}
          <Note>Recorded{current.coverage.retained_from && ` from ${when(current.coverage.retained_from)}`}{current.coverage.retained_until && ` to ${when(current.coverage.retained_until)}`} · {current.coverage.completeness}</Note>
          {current.coverage.gaps.map((gap) => <Note key={gap}>{gap.replaceAll("_", " ")}</Note>)}
        </div></Callout>
        {current.rows.length === 0 && <EmptyState title="Nothing recorded here." />}
        {current.rows.length > 0 && <Card><DataTable aria-label="Technical log">
          <TableHeader><TableRow><TableHead>Stage</TableHead><TableHead>Time</TableHead><TableHead><span className="sr-only">Evidence</span></TableHead></TableRow></TableHeader>
          <TableBody>{current.rows.map((row, i) => {
            const open = rawSelected === row.evidence_id;
            // An open record takes a full-width row under its own, ruled and tinted as one with it.
            return <Fragment key={row.evidence_id}>
              <TableRow className={cn(open && "border-b-0")}>
                <TableCell className="min-w-40">{row.record.stage}<Sub>{row.record.provider ?? "Provider unreported"}</Sub></TableCell>
                <TableCell className={cn(FIT_CELL, "text-xs text-muted-foreground tabular-nums")}>{when(row.record.ts)}</TableCell>
                <TableCell className={cn(FIT_CELL, "text-right")}><Button variant="secondary" size="sm" aria-expanded={open} onClick={() => setRawSelected(open ? null : row.evidence_id)}>Inspect evidence {i + 1}</Button></TableCell>
              </TableRow>
              {open && <TableRow className="bg-muted/50 hover:bg-muted/50"><TableCell colSpan={3}>{current.mode === "raw_fresh" ? <EvidenceRecord evidence={row} /> : <EvidenceDetail key={`${current.snapshot}:${row.evidence_id}`} sessionRef={sessionRef} snapshot={current.snapshot} evidenceId={row.evidence_id} onRefresh={refresh} />}</TableCell></TableRow>}
            </Fragment>;
          })}</TableBody>
        </DataTable></Card>}
      </>}
      {current.mode === "raw_fresh"
        ? <nav aria-label="Timeline pages" className="flex flex-wrap items-center justify-center gap-3 border-t pt-4"><Note>Fresh page {request.freshPage}</Note><Button variant="secondary" size="sm" disabled={busy || !current.page.has_more} onClick={() => { setRawSelected(null); setRequest((r) => ({ ...r, freshPage: r.freshPage + 1 })); }}>Next page</Button></nav>
        : current.mode === "raw" && <nav aria-label="Timeline pages" className="flex flex-wrap items-center justify-center gap-3 border-t pt-4">
          <Button variant="secondary" size="sm" disabled={busy || request.cursors.length < 2} onClick={() => { setRawSelected(null); setRequest((r) => ({ ...r, cursors: r.cursors.slice(0, -1) })); }}>Previous page</Button>
          <span className="text-xs text-muted-foreground">Page {request.cursors.length} · {current.page.total} records</span>
          <Button variant="secondary" size="sm" disabled={busy || !current.page.next_cursor} onClick={() => { setRawSelected(null); setRequest((r) => ({ ...r, cursors: [...r.cursors, current.page.next_cursor] })); }}>Next page</Button>
        </nav>}
    </>}
    </div></div>
  </section>;
}
