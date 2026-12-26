import { useEffect, useRef, useState, type ReactNode } from 'react';
import { cn } from 'cn';
import { useApp } from '../app-context';
import { TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { finopsOutcome, finopsRequest } from '../cli/finops-client';
import type { FinopsOutcome, ItemSummary } from '../cli/finops-types';
import { Callout } from '../ui/callout';
import { Button, RowMenu } from '../ui/controls';
import { Icon } from '../ui/icons';
import { CardBody, DataTable, FIT_CELL, KeyValue, Note, Stack } from '../ui/layout';
import { Card, ErrorNote, Loading } from '../ui/parts';
import { useShell } from '../ui/window';
import { TeamSuggestion } from '../ui/TeamSuggestion';
import { NOT_PRICED, RenameTask, TaskBadges, agentNames, taskActions } from './FinopsTaskRow';
import { FIGURE, FINOPS_CAPTION, FINOPS_TABLE, dollars, workTypeLabel } from './FinopsUsage';
import { comparison, effortSegments, percent, priceListDate, pricingOf, rereading, rework, tip, tokenLine } from './finops-roi';
import { renameTask, setTaskStatus, type TaskStatus } from './finops-status';
import { DiffLines, comparedTone } from './finops-tone';

/** The task, and from a few of its records: one of its sessions on this Mac, the price list's date and what was left out. */
interface Loaded { item: ItemSummary; duplicates: number; priceDate?: string; session?: { ref: string; id: string } }

const day = (iso: string) => new Date(iso).toLocaleDateString('en-US', { month: 'short', day: 'numeric' });
function dateRange(from: string, to: string | undefined): string {
 const [start, end] = [day(from), day(to ?? from)];
 if (start === end) return start;
 const [m1, m2] = [start.split(' ')[0], end.split(' ')[0]];
 return m1 === m2 ? `${start}–${end.split(' ')[1]}` : `${start} – ${end}`;
}
const plural = (n: number, word: string) => `${n.toLocaleString('en-US')} ${word}${n === 1 ? '' : 's'}`;

/** Each activity's data colour, for the effort bar and its legend; registered in theme.css. */
const ACTIVITY_COLOUR: Record<string, string> = {
 investigate: 'bg-activity-investigate',
 implement: 'bg-activity-implement',
 test: 'bg-activity-test',
 document: 'bg-activity-document',
 review: 'bg-activity-review',
 rework: 'bg-activity-rework',
 unlabelled: 'bg-activity-unlabelled',
};
/** US spelling for the one activity name the app's activity labels spell otherwise. */
const activityLabel = (label: string) => label.replace(/^Unlabelled/, 'Unlabeled');

function Answer({ title, children }: { title: string; children: ReactNode }) {
 return <Card title={title} label={title} className="h-full"><CardBody className="flex flex-col gap-1">{children}</CardBody></Card>;
}

function Produced({ outcome, failed }: { outcome: FinopsOutcome | null; failed: boolean }) {
 if (failed) return <Note>Commits could not be checked.</Note>;
 if (!outcome) return <Loading label="Checking commits…" lines={2}/>;
 if (outcome.linked === 0) return <><p className={FIGURE}>No linked commits</p><Note>Commits appear here once the work is committed from a chat Catalyst checked.</Note></>;
 return <><p className={FIGURE}>{plural(outcome.linked, 'commit')}</p><p className="tabular-nums"><DiffLines text={`+${outcome.totals.lines_added.toLocaleString('en-US')} −${outcome.totals.lines_removed.toLocaleString('en-US')} lines`}/></p></>;
}

/** In the commits table the subject takes the spare width; the commit, its date and its line counts
 *  keep their own width on one line. Line counts are right-aligned so they compare down the column. */
const LINES_CELL = cn(FIT_CELL, 'text-right');

function Commits({ outcome }: { outcome: FinopsOutcome }) {
 const unchecked = outcome.sessions_without_checkout.length;
 const missingBases = [...new Set(outcome.checkouts.flatMap(c => c.missing_bases ?? []))];
 return <Card title="Commits">
  <DataTable scrollLabel="Commits credited to this task" className={FINOPS_TABLE}><TableCaption className={FINOPS_CAPTION}>Commits credited to this task</TableCaption>
   <TableHeader><TableRow><TableHead>Commit</TableHead><TableHead>Subject</TableHead><TableHead>Date</TableHead><TableHead className="text-right">Lines</TableHead></TableRow></TableHeader>
   <TableBody>{outcome.commits.map(c => <TableRow key={c.sha}><TableCell className={FIT_CELL}><code className="font-mono text-xs">{c.sha.slice(0, 7)}</code></TableCell><TableCell className="min-w-40 wrap-anywhere"><span data-user-content>{c.subject}</span></TableCell><TableCell className={FIT_CELL}><time dateTime={c.author_time}>{day(c.author_time)}</time></TableCell><TableCell className={LINES_CELL}><DiffLines text={`+${c.lines_added.toLocaleString('en-US')} −${c.lines_removed.toLocaleString('en-US')}`}/></TableCell></TableRow>)}</TableBody>
  </DataTable>
  {(unchecked > 0 || outcome.unavailable_checkouts.length > 0 || outcome.bound_reached || missingBases.length > 0) && <CardBody><Stack gap="sm">
   {unchecked > 0 && <Note>Commits weren’t checked for {plural(unchecked, 'chat')} with no recorded checkout.</Note>}
   {outcome.unavailable_checkouts.length > 0 && <Note>{plural(outcome.unavailable_checkouts.length, 'checkout')} could not be read, so {outcome.unavailable_checkouts.length === 1 ? 'its' : 'their'} commits are missing.</Note>}
   {outcome.bound_reached && <Note>Only the latest {outcome.scan_limit.toLocaleString('en-US')} commits in each checkout were checked.</Note>}
   {missingBases.length > 0 && <Note>Catalyst can’t find your main branch ({missingBases.join(', ')}), so it can’t tell whether this work was merged. (Technical details: <code className="font-mono text-xs">openbox.finopsBase</code>.)</Note>}
  </Stack></CardBody>}
 </Card>;
}

/**
 * One task's return on its cost: what it cost, what it produced, how efficient it was, and how it
 * compares. From Costs it is a panel on the page (`panel`): "Task" and its name, a ⋯ menu that changes
 * its status or renames it, and Close; Open chat and Open timeline under it. In a session's Work Receipts it sits under a back link to the session's tasks.
 * `onChanged` hears every status or name saved here, so the list it came from can read it again.
 */
export default function FinopsReceipt({ workItemId, query, onBack, sessionRef, onOpenTimeline, panel, onChanged }: {
 workItemId: string; query: Record<string, unknown>; onBack: () => void; sessionRef?: string; onOpenTimeline?: () => void;
 panel?: boolean; onChanged?: () => void;
}) {
 const shell = useShell();
 const { runCli, platform } = useApp();
 const viewed = useRef<string | null>(null);
 const [loaded, setLoaded] = useState<Loaded | null>(null);
 const [outcome, setOutcome] = useState<FinopsOutcome | null>(null);
 const [outcomeFailed, setOutcomeFailed] = useState(false);
 const [error, setError] = useState<string | null>(null);
 const [actionError, setActionError] = useState<string | null>(null);
 const [renaming, setRenaming] = useState(false);
 const snapshot = query.snapshot_sequence;
 useEffect(() => {
  let live = true;
  (async () => {
   const listed = await finopsRequest(runCli, 'items', { work_item_id: workItemId, snapshot_sequence: snapshot, limit: 1 });
   const item = listed.items.find(i => i.id === workItemId);
   if (!item) throw new Error('This task is no longer available.');
   // A few records are enough to date the price list, count what was left out and find a session.
   const receipt = await finopsRequest(runCli, 'receipt', { work_item_id: workItemId, snapshot_sequence: snapshot, limit: 20 });
   const priced = receipt.units.find(u => u.estimate?.rate_version);
   const inSession = receipt.units.find(u => u.session_ref && u.session_id);
   if (!live) return;
   setLoaded({ item, duplicates: receipt.summary.uncertain.units, priceDate: priceListDate(priced?.estimate?.rate_version), session: inSession?.session_ref ? { ref: inSession.session_ref, id: inSession.session_id } : undefined });
   if (viewed.current !== workItemId) {
    viewed.current = workItemId;
    platform.track("finops_receipt_opened");
   }
  })().catch(e => { if (live) setError(e instanceof Error ? e.message : 'Task unavailable.'); });
  // Commits come from git and can take a moment; the rest of the page does not wait for them.
  finopsOutcome(runCli, workItemId).then(o => { if (live) setOutcome(o); }, () => { if (live) setOutcomeFailed(true); });
  return () => { live = false; };
 }, [runCli, platform, workItemId, snapshot]);

 // The page reads a fixed snapshot, so a new status is shown here and its suggestion read again. The
 // status is saved once setTaskStatus returns: an outcome that then fails to load only drops the stale
 // suggestion.
 const changeStatus = async (next: TaskStatus) => {
  await setTaskStatus(runCli, workItemId, next);
  setLoaded(l => l && { ...l, item: { ...l.item, status: next } });
  setOutcome(o => o && { ...o, suggestion: undefined });
  onChanged?.();
  finopsOutcome(runCli, workItemId).then(setOutcome, () => undefined);
 };
 const rename = async (title: string) => {
  await renameTask(runCli, workItemId, title);
  // The CLI saves a rename as the developer's own name, so the task reads "Named by you" from here on.
  setLoaded(l => l && { ...l, item: { ...l.item, title, provenance: 'developer', title_source: undefined } });
  onChanged?.();
 };
 const item = loaded?.item;
 const whole = item?.whole_item_totals;
 const rr = whole && rereading(whole);
 const rw = rework(item?.effort);
 const compared = whole && comparison(whole.estimated_usd_nanos, item?.baseline, pricingOf(whole));
 const segments = item?.effort ? effortSegments(item.effort) : [];
 const advice = tip(rr, rw);
 const title = <span data-user-content>{item?.title ?? 'Task'}</span>;

 const body = <>
  <ErrorNote message={error ?? actionError}/>
  {!loaded && !error && <Loading label="Loading task…"/>}
  {item && whole && <>
   <TaskBadges item={item} outcome={outcome ?? undefined} onStatus={changeStatus}/>
   <div className="@container" data-tour="receipt-answers"><div className={cn('grid gap-4 @lg:grid-cols-2', !panel && '@4xl:grid-cols-4')}>
    <Answer title="What it cost">
     <p className={FIGURE}>{whole.priced_units ? dollars(whole.estimated_usd_nanos) : NOT_PRICED}</p>
     <p>{plural(item.sessions, 'chat')} · {dateRange(item.created_at, item.last_activity)}</p>
     {item.providers.length > 0 && <p>Agents: {agentNames(item)}</p>}
     <Note>{tokenLine(whole.tokens)}</Note>
     <Note>{`Estimated with public prices${loaded.priceDate ? ` from ${loaded.priceDate}` : ''}. Not your bill.`}</Note>
     {whole.priced_units > 0 && whole.unpriced_units > 0 && <Note>Priced so far: some usage has no price yet.</Note>}
    </Answer>
    <Answer title="What it produced"><Produced outcome={outcome} failed={outcomeFailed}/></Answer>
    <Answer title="How efficient">
     <KeyValue variant="plain" className="tabular-nums" items={[
      { label: 'Re-reading', value: rr ? `${dollars(rr.nanos)} · ${percent(rr.bp)}` : 'Not recorded' },
      { label: 'Rework', value: rw ? `${dollars(rw.nanos)} · ${percent(rw.bp)}` : 'No labeled work yet' },
     ]}/>
     {rr?.partial && <Note>Re-reading is based on the replies where Catalyst could measure it.</Note>}
     {rw && rw.unlabelledBp > 0 && <Note>Rework is a share of labeled cost. {percent(rw.unlabelledBp)} of this task’s cost has no label.</Note>}
    </Answer>
    <Answer title="Compared with your typical">
     {compared ? <><p className={cn(FIGURE, comparedTone(compared))}>{compared.ratio}</p><p>{compared.detail}</p></> : <><p>Not enough history yet</p><Note>Comparisons start after a few similar tasks.</Note></>}
    </Answer>
   </div></div>
   {advice && <div role="note"><Callout tone="brand">{advice}</Callout></div>}
   {segments.length > 0 && <Card title="Where the effort went" tour="receipt-effort"><CardBody><Stack>
    <div data-slot="effort-bar" aria-hidden="true" className="flex h-3 gap-0.5 overflow-hidden rounded-full bg-muted">{segments.map(s => <span key={s.key} data-activity={s.key} className={`min-w-0.5 basis-0 ${ACTIVITY_COLOUR[s.key] ?? 'bg-activity-unlabelled'}`} style={{ flexGrow: s.bp }}/>)}</div>
    <div className="@container"><ul aria-label="Where the effort went" className="grid gap-x-4 gap-y-2 text-sm tabular-nums @md:grid-cols-2 @3xl:grid-cols-4">{segments.map(s => <li key={s.key} data-activity={s.key} className="flex items-center gap-2">
     <span aria-hidden="true" className={`size-3 flex-none rounded-xs ${ACTIVITY_COLOUR[s.key] ?? 'bg-activity-unlabelled'}`}/>
     <span className="min-w-0 flex-1 text-secondary-foreground">{activityLabel(s.label)}</span><span className="text-foreground">{dollars(s.nanos)}</span><span className="text-muted-foreground">{percent(s.bp)}</span>
    </li>)}</ul></div>
    {item.effort?.partial && <Note>Some usage has no price, so it is not in this bar.</Note>}
   </Stack></CardBody></Card>}
   {outcome && outcome.commits.length > 0 && <Commits outcome={outcome}/>}
   <TeamSuggestion topic="spend" when={whole.priced_units > 0 && !error && !actionError && !renaming}/>
   {loaded.duplicates > 0 && <Note>{`${plural(loaded.duplicates, 'duplicate record')} ${loaded.duplicates === 1 ? 'is' : 'are'} not counted.`}</Note>}
  </>}
  {renaming && item && <RenameTask title={item.title} onRename={rename} onClose={() => setRenaming(false)}/>}
 </>;

 if (panel) {
  const act = (status: TaskStatus) => { setActionError(null); changeStatus(status).catch(e => setActionError(e instanceof Error ? e.message : 'The status could not be changed.')); };
  const session = loaded?.session;
  return <section data-finops-private="true" aria-label="Task" data-tour="finops-task" className="flex min-w-0 flex-col gap-4 rounded-xl border bg-card p-6 shadow-xs">
   <div className="flex min-w-0 items-start gap-3">
    <div className="min-w-0 flex-1">
     <span className="text-sm text-muted-foreground">Task</span>
     <h2 className="font-heading text-base font-semibold wrap-anywhere text-foreground">{title}</h2>
     {item && <span className="text-sm text-muted-foreground">{workTypeLabel(item.type)} · {plural(item.sessions, 'chat')}</span>}
    </div>
    {item && <RowMenu outline label="Task actions" items={taskActions(item, (_, s) => act(s), () => setRenaming(true))}/>}
    <Button variant="tertiary" onClick={onBack}>Close</Button>
   </div>
   {body}
   {session && <div className="flex flex-wrap gap-4">
    <Button variant="link" size="sm" className="px-0" onClick={() => shell.openSession(session.ref)}>Open chat</Button>
    <Button variant="link" size="sm" className="px-0" onClick={() => shell.openSession(session.ref, 'timeline')}>Open timeline</Button>
   </div>}
  </section>;
 }
 return <div data-finops-private="true" className="flex min-w-0 flex-col gap-4">
  <div className="flex min-w-0 items-center gap-2">
   <Button variant="tertiary" size="sm" className="-ml-2 text-muted-foreground" onClick={onBack}><Icon name="prev" size={16}/>Tasks</Button>
   <span aria-hidden="true" className="text-muted-foreground">/</span>
   <h2 className="min-w-0 truncate font-heading text-base font-semibold text-foreground">{title}</h2>
   {sessionRef && onOpenTimeline && <Button variant="link" size="sm" className="ml-auto" onClick={onOpenTimeline}>Open timeline</Button>}
  </div>
  {body}
 </div>;
}
