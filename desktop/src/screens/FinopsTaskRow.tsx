import { useEffect, useState } from 'react';
import { cn } from 'cn';
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu';
import { Input } from '@/components/ui/input';
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { RunCli } from '../app-context';
import { finopsOutcome } from '../cli/finops-client';
import type { FinopsOutcome, ItemSummary } from '../cli/finops-types';
import type { PageInfo } from '../cli/types';
import { Button, RowMenu, type RowAction } from '../ui/controls';
import { PagerBar, usePaged } from '../ui/Pager';
import { CLICKABLE_ROW, DataTable, FIT_CELL, Row, Sub } from '../ui/layout';
import { Badge, EmptyState, ErrorNote, Modal, Spinner, ToolLogo, toolName } from '../ui/parts';
import { EventRow, RowButton } from './activity-row';
import { workCost, workTypeLabel } from './FinopsUsage';
import { comparison, percent, pricingOf, producedLine, rereading, rework, statusLabel, tokenLine } from './finops-roi';
import { STATUS_ACTIONS, statusChoices, titleProblem, type TaskStatus, suggestionView } from './finops-status';

/** A task's linked commits and status suggestion: the outcome, 'failed' when git could not be read, absent while loading. */
/** A task with no price, and why, said where the price would be. */
export const NOT_PRICED = 'Not priced: no rate for this model yet';

export type RowOutcome = Pick<FinopsOutcome, 'linked' | 'totals' | 'suggestion'> | 'failed' | undefined;

/**
 * What one task row says. 'filtered' costs the usage inside the screen's filter (a period, or one
 * session); efficiency and the comparison always describe the whole task.
 */
export function roiFacts(item: ItemSummary, outcome: RowOutcome, scope: 'whole' | 'filtered') {
 const whole = item.whole_item_totals;
 const rr = rereading(whole);
 const rw = rework(item.effort);
 const compared = wholeComparison(item);
 return {
  cost: workCost(scope === 'whole' ? whole : item.totals) || NOT_PRICED,
  sessions: `${item.sessions} chat${item.sessions === 1 ? '' : 's'}`,
  tokens: tokenLine((scope === 'whole' ? whole : item.totals).tokens) || 'Not reported',
  produced: outcome === undefined ? 'Checking commits…' : outcome === 'failed' ? 'Commits unavailable' : producedLine(outcome),
  rereading: rr ? percent(rr.bp) : '—',
  rework: rw ? percent(rw.bp) : '—',
  compared: !whole.priced_units ? '—' : compared?.text ?? 'Not enough history yet',
 };
}

/** The whole task against the developer's typical task of its type; none when nothing in it is priced. */
function wholeComparison(item: ItemSummary) {
 const whole = item.whole_item_totals;
 return whole.priced_units ? comparison(whole.estimated_usd_nanos, item.baseline, pricingOf(whole)) : undefined;
}

/**
 * Who named a task. The CLI clears `title_source` and marks the task `developer` when the developer
 * renames it (or creates it); OpenBox's own names keep their source ("model", "prompt" or "date"). A
 * task the developer only re-linked or re-typed is `developer` but keeps OpenBox's name, so both
 * fields are read. A provisional task with no source was named by OpenBox before sources were recorded.
 */
export function namedByYou(item: Pick<ItemSummary, 'provenance' | 'title_source'>): boolean {
 return item.provenance !== 'provisional' && !item.title_source;
}
export const provenanceLabel = (item: Pick<ItemSummary, 'provenance' | 'title_source'>) => (namedByYou(item) ? 'Named by you' : 'Automatic');

/** The coding agents that worked on a task, by name; '—' when none is recorded. */
export const agentNames = (item: Pick<ItemSummary, 'providers'>) => item.providers.map(toolName).join(', ') || '—';

/**
 * A task's type, who named it and its status. With `onStatus` the status can be changed from a menu, and the task's
 * suggestion, when its outcome has one, offers the statuses it proposes; nothing changes until the
 * developer picks one.
 */
export function TaskBadges({ item, outcome, onStatus }: { item: ItemSummary; outcome?: RowOutcome; onStatus?: (status: TaskStatus) => Promise<void> }) {
 const [busy, setBusy] = useState(false);
 const [error, setError] = useState<string | null>(null);
 const suggestion = onStatus && outcome && outcome !== 'failed' && outcome.suggestion ? suggestionView(outcome.suggestion, item.status) : null;
 const choose = (status: TaskStatus) => {
  if (!onStatus) return;
  setBusy(true); setError(null);
  onStatus(status).catch(e => setError(e instanceof Error ? e.message : 'The status could not be changed.')).finally(() => setBusy(false));
 };
 return <div className="flex flex-col items-start gap-2">
  <Row wrap className="gap-2">
   <Badge>{workTypeLabel(item.type)}</Badge><Badge>{provenanceLabel(item)}</Badge><Badge tone={item.status === 'completed' ? 'ok' : 'gray'}>{statusLabel(item.status)}</Badge>
   {onStatus && <DropdownMenu>
    <DropdownMenuTrigger asChild><Button variant="tertiary" size="sm" disabled={busy} aria-label={`Change status of ${item.title}`}>{busy && <Spinner/>}Change status</Button></DropdownMenuTrigger>
    <DropdownMenuContent align="start">{statusChoices(item.status).map(s => <DropdownMenuItem key={s} onSelect={() => choose(s)}>{STATUS_ACTIONS[s]}</DropdownMenuItem>)}</DropdownMenuContent>
   </DropdownMenu>}
  </Row>
  {suggestion && <div role="group" className="flex flex-col items-start gap-2" aria-label={`Suggestion for ${item.title}`}>
   <Badge tone={suggestion.tone} dot>{suggestion.text}</Badge>
   <Row wrap className="gap-2">{suggestion.actions.map((a, n) => <Button key={a.label} variant={n === 0 ? 'secondary' : 'tertiary'} size="sm" disabled={busy} onClick={() => choose(a.status)}>{a.label}</Button>)}</Row>
  </div>}
  <ErrorNote message={error}/>
 </div>;
}

/* ---------- the task table Costs and a session's Work Receipts share ---------- */

/** The columns after Task and its cost; the first two are shown until the developer chooses otherwise. */
export const OPTIONAL_COLUMNS = ['Commits', 'vs typical', 'Tokens', 'Re-reading', 'Rework', 'Agents'] as const;
export type TaskColumn = typeof OPTIONAL_COLUMNS[number];
export const DEFAULT_COLUMNS: readonly TaskColumn[] = ['Commits', 'vs typical'];

/** What each column header means, as its tooltip. */
const COLUMN_TIPS: Record<TaskColumn | 'cost', string> = {
 cost: 'What this would cost at pay-as-you-go prices. Not your bill.',
 Commits: 'Commits made from this task’s chats.',
 'vs typical': 'Against your typical task of the same type.',
 Tokens: 'How much text the AI read and wrote.',
 'Re-reading': 'Share of cost spent re-reading context the model had already seen.',
 Rework: 'Share of cost spent redoing earlier work.',
 Agents: 'The coding agents that worked on this task.',
};

/** Below 900px the Commits column gives its width to the task name; the Commits metric keeps the total. */
const NARROW_HIDDEN = '@max-window-narrow:hidden';
const FIGURE = cn(FIT_CELL, 'text-right tabular-nums text-muted-foreground');

/** A badge only for a status that is not the default (in progress). */
const STATUS_BADGE: Record<string, string> = { completed: 'Done', abandoned: 'Abandoned', reopened: 'Reopened' };

/** A task's ⋯ actions: the statuses the CLI accepts from where it is, then Rename…. */
export function taskActions(item: ItemSummary, onStatus: (item: ItemSummary, status: TaskStatus) => void, onRename: (item: ItemSummary) => void): RowAction[] {
 return [...statusChoices(item.status).map(s => ({ label: STATUS_ACTIONS[s], onSelect: () => onStatus(item, s) })), '-', { label: 'Rename…', onSelect: () => onRename(item) }];
}

/**
 * A task's Commits cell, in words rather than one dash for every state: the count (0 included), a
 * spinner while git is read, or "Unavailable" when it could not be. The cell's title has the sentence.
 */
function CommitsCount({ outcome }: { outcome: RowOutcome }) {
 if (outcome === undefined) return <span className="inline-flex"><Spinner/><span className="sr-only">Checking commits…</span></span>;
 if (outcome === 'failed') return <>Unavailable</>;
 return <>{outcome.linked.toLocaleString('en-US')}</>;
}

/** A page the caller read itself (the CLI's own page): `items` are its rows, and the pager moves it. */
export interface TaskPage { info: PageInfo; onPage: (n: number) => void; onSize: (size: number) => void }

/**
 * Tasks a page at a time, ten by default: paged here, or with `page`, the page the caller read. A row
 * opens its receipt on a click or Return; its ⋯ menu opens it too, changes its status or renames it.
 * `columns` are the optional columns shown.
 */
export function TaskTable({ items, outcomes, costLabel, columns, empty, resetKey, page, onOpen, onStatus, onRename, tour }: {
 items: ItemSummary[]; outcomes: Record<string, RowOutcome>; costLabel: string; columns: readonly TaskColumn[]; empty: string; resetKey?: unknown; page?: TaskPage;
 /** The product tour's name for the first task's row (`data-tour`). */ tour?: string;
 onOpen: (id: string) => void; onStatus: (item: ItemSummary, status: TaskStatus) => void; onRename: (item: ItemSummary) => void;
}) {
 const local = usePaged(page ? [] : items, resetKey);
 const shown = page ? items : local.shown;
 const footer = page ? <PagerBar page={page.info} onPage={page.onPage} onSize={page.onSize}/> : local.footer;
 const col = (c: TaskColumn) => columns.includes(c);
 return <>
  <DataTable scrollLabel="Tasks">
   <TableHeader><TableRow>
    <TableHead>Task</TableHead>
    <TableHead className={cn(FIT_CELL, 'text-right')} title={COLUMN_TIPS.cost}>{costLabel}</TableHead>
    {col('Commits') && <TableHead className={cn(FIT_CELL, NARROW_HIDDEN)} title={COLUMN_TIPS.Commits}>Commits</TableHead>}
    {col('vs typical') && <TableHead className={cn(FIT_CELL, 'text-right')} title={COLUMN_TIPS['vs typical']}>vs typical</TableHead>}
    {col('Tokens') && <TableHead title={COLUMN_TIPS.Tokens}>Tokens</TableHead>}
    {col('Re-reading') && <TableHead className={cn(FIT_CELL, 'text-right')} title={COLUMN_TIPS['Re-reading']}>Re-reading</TableHead>}
    {col('Rework') && <TableHead className={cn(FIT_CELL, 'text-right')} title={COLUMN_TIPS.Rework}>Rework</TableHead>}
    {col('Agents') && <TableHead title={COLUMN_TIPS.Agents}>Agents</TableHead>}
    <TableHead className={FIT_CELL}><span className="sr-only">Actions</span></TableHead>
   </TableRow></TableHeader>
   <TableBody>
    {items.length === 0 && <TableRow><TableCell colSpan={3 + columns.length}><EmptyState title={empty}/></TableCell></TableRow>}
    {shown.map((item, index) => {
     const f = roiFacts(item, outcomes[item.id], 'filtered');
     const status = STATUS_BADGE[item.status];
     return <TableRow key={item.id} data-tour={index === 0 ? tour : undefined} tabIndex={0} className={CLICKABLE_ROW} onClick={() => onOpen(item.id)} onKeyDown={e => { if (e.key === 'Enter' && e.target === e.currentTarget) onOpen(item.id); }}>
      <TableCell>
       <span className="flex items-center gap-2 text-foreground"><span data-user-content>{item.title}</span>{status && <Badge>{status}</Badge>}</span>
       <Sub>{workTypeLabel(item.type)} · {provenanceLabel(item)}</Sub>
      </TableCell>
      <TableCell className={cn(FIT_CELL, 'text-right tabular-nums text-foreground')}>{workCost(item.totals) || '—'}</TableCell>
      {col('Commits') && <TableCell className={cn(FIT_CELL, NARROW_HIDDEN, 'text-muted-foreground')} title={f.produced}><CommitsCount outcome={outcomes[item.id]}/></TableCell>}
      {col('vs typical') && <TableCell className={FIGURE} title={f.compared}>{/^[\d.]+×/.exec(f.compared)?.[0] ?? '—'}</TableCell>}
      {col('Tokens') && <TableCell className="text-xs text-muted-foreground">{f.tokens}</TableCell>}
      {col('Re-reading') && <TableCell className={FIGURE}>{f.rereading}</TableCell>}
      {col('Rework') && <TableCell className={FIGURE}>{f.rework}</TableCell>}
      {col('Agents') && <TableCell className="text-muted-foreground">{agentNames(item)}</TableCell>}
      <TableCell className={FIT_CELL}>
       <RowMenu label="Task actions" items={[{ label: 'Open details', shortcut: '↩', onSelect: () => onOpen(item.id) }, '-', ...taskActions(item, onStatus, onRename)]}/>
      </TableCell>
     </TableRow>;
    })}
   </TableBody>
  </DataTable>
  {footer}
 </>;
}

/**
 * Costs' tasks as a list: each task's agent, what was asked, "project · agent · type", its cost, and
 * Details, which opens its task panel (as a click or Return on the row does). Its ⋯ menu changes its
 * status or renames it. `page` is the page the caller read from the CLI.
 */
export function TaskList({ items, projects, page, onOpen, onStatus, onRename, tour }: {
 items: ItemSummary[]; projects: Record<string, string>; page: TaskPage;
 /** The product tour's name for the first task's row (`data-tour`). */ tour?: string;
 onOpen: (id: string) => void; onStatus: (item: ItemSummary, status: TaskStatus) => void; onRename: (item: ItemSummary) => void;
}) {
 return <>
  {items.map((item, index) => {
   const status = STATUS_BADGE[item.status];
   const provider = item.providers[0];
   return <EventRow key={item.id} tour={index === 0 ? tour : undefined} onOpen={() => onOpen(item.id)}
    mark={provider ? <ToolLogo provider={provider}/> : undefined}
    title={<span className="flex min-w-0 items-center gap-2"><span data-user-content className="truncate">{item.title}</span>{status && <Badge>{status}</Badge>}</span>}
    meta={<span className="block truncate"><span data-user-content>{projects[item.project] ?? (item.project || 'Unknown project')}</span> · {agentNames(item)} · {workTypeLabel(item.type)}</span>}
    status={<span className="font-heading text-sm text-foreground tabular-nums">{workCost(item.totals) || NOT_PRICED}</span>}
    action={<>
     <RowButton label={`Details for ${item.title}`} onClick={() => onOpen(item.id)}>Details</RowButton>
     <span onClick={e => e.stopPropagation()} onKeyDown={e => e.stopPropagation()}><RowMenu label="Task actions" items={taskActions(item, onStatus, onRename)}/></span>
    </>}/>;
  })}
  {page.info.pages > 1 && <div className="border-t px-6"><PagerBar page={page.info} onPage={page.onPage} onSize={page.onSize}/></div>}
 </>;
}

/** Rename Task: a name the CLI accepts (one line, not empty, at most 240 bytes). A failure keeps the dialog open with its reason. */
export function RenameTask({ title, onRename, onClose }: { title: string; onRename: (title: string) => Promise<void>; onClose: () => void }) {
 const [name, setName] = useState(title);
 const [busy, setBusy] = useState(false);
 const [error, setError] = useState<string | null>(null);
 const problem = titleProblem(name);
 const save = () => {
  if (problem || busy) return;
  setBusy(true); setError(null);
  onRename(name.trim()).then(onClose, e => setError(e instanceof Error ? e.message : 'The task could not be renamed.')).finally(() => setBusy(false));
 };
 return <Modal label="Rename task" title="Rename task" actions={<>
  <Button variant="secondary" disabled={busy} onClick={onClose}>Cancel</Button>
  <Button variant="primary" disabled={Boolean(problem) || busy} onClick={save}>{busy && <Spinner/>}Rename</Button>
 </>}>
  <Input value={name} onChange={e => setName(e.target.value)} onKeyDown={e => { if (e.key === 'Enter') save(); }} aria-label="Task name" aria-invalid={name.trim() !== '' && Boolean(problem)} autoFocus/>
  {name.trim() !== '' && problem && <p className="text-xs text-tint-error-foreground">{problem}</p>}
  <ErrorNote message={error}/>
 </Modal>;
}

/**
 * Each outcome reads git in the task's checkouts, so only a few run at once. `refresh` changes when
 * the screen reloads, so the same tasks are read again. Leaving stops the queue; at most the reads
 * already running finish.
 */
const OUTCOME_READS_AT_ONCE = 4;
export function useOutcomes(runCli: RunCli, ids: string[], refresh?: number): Record<string, RowOutcome> {
 const [outcomes, setOutcomes] = useState<Record<string, RowOutcome>>({});
 const key = ids.join('\n');
 useEffect(() => {
  let live = true;
  const queue = key ? key.split('\n') : [];
  setOutcomes({});
  const worker = async () => {
   for (let id = queue.shift(); id !== undefined && live; id = queue.shift()) {
    const done = id;
    await finopsOutcome(runCli, done).then(
     o => { if (live) setOutcomes(m => ({ ...m, [done]: o })); },
     () => { if (live) setOutcomes(m => ({ ...m, [done]: 'failed' })); });
   }
  };
  void Promise.all(Array.from({ length: Math.min(OUTCOME_READS_AT_ONCE, queue.length) }, worker));
  return () => { live = false; };
 }, [runCli, key, refresh]);
 return outcomes;
}
