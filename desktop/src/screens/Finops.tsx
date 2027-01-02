import { type ReactNode, useEffect, useId, useRef, useState } from 'react';
import { Button as ShadButton } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { useApp } from '../app-context';
import { finopsRange, finopsRequest } from '../cli/finops-client';
import { WORK_TYPES, type FinopsSummary, type ItemSummary } from '../cli/finops-types';
import { Button, Field, PopUp, SearchField } from '../ui/controls';
import { Icon } from '../ui/icons';
import { Note, Page } from '../ui/layout';
import { useMenuCommand } from '../ui/menu';
import { PAGE_SIZES } from '../ui/Pager';
import { Badge, Drawer, ErrorNote, Loading, Modal, PanelError, Spinner, toolName } from '../ui/parts';
import { Toolbar, Window } from '../ui/window';
import { EmptyCard, type FilterOption, ListCard, Segmented } from './activity-row';
import { CostBreakdown, GROUP_BY, costGroups, type GroupBy } from './FinopsCharts';
import FinopsReceipt from './FinopsReceipt';
import { RenameTask, TaskList, useOutcomes } from './FinopsTaskRow';
import { count, workCost, workTypeLabel } from './FinopsUsage';
import { renameTask, setTaskStatus, type TaskStatus } from './finops-status';

const PERIODS = [{ value: 'today', label: 'Today' }, { value: 'week', label: 'This week' }, { value: 'month', label: 'This month' }];
/** Group by's four groupings, in the order the switch shows them. */
const GROUPINGS: FilterOption<GroupBy>[] = GROUP_BY.filter(g => g.value !== 'activity').map(g => ({ value: g.value, label: g.label }));
/** The footnote under every Costs figure. */
export const ESTIMATE_NOTE = 'Estimates use recorded usage and available model rates. Your provider’s bill may differ.';
/** "All" in a filter pop-up; the CLI reads an empty value as no filter. */
const ALL = 'all';
const AGENTS = [{ value: ALL, label: 'All agents' }, { value: 'claude-code', label: 'Claude Code' }, { value: 'codex', label: 'Codex' }, { value: 'muse', label: 'Muse Code' }];
/** Every work type the CLI accepts, each under its own name. */
const TYPES = [{ value: ALL, label: 'All types' }, ...WORK_TYPES.map(t => ({ value: t, label: t === 'bugfix' ? 'Bug fix' : t.charAt(0).toUpperCase() + t.slice(1) }))];

type Filters = { agent: string; type: string; project: string; model: string };
const NO_FILTERS: Filters = { agent: ALL, type: ALL, project: ALL, model: '' };
const filterValue = (v: string) => (v === ALL ? '' : v);

/** A local calendar day as the date field writes it (YYYY-MM-DD). */
function isoDay(d: Date) {
 return `${d.getFullYear()}-${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
}
const shortDay = (day: string) => new Date(`${day}T00:00`).toLocaleDateString('en-US', { month: 'short', day: 'numeric' });

/** What a custom range needs before it can be applied, or null. */
function rangeProblem(r: { from: string; to: string }): string | null {
 if (!r.from || !r.to) return 'Choose both dates.';
 if (r.from > r.to) return 'Choose an end date on or after the start.';
 try { finopsRange('custom', new Date(), r.from, r.to); return null; } catch (e) { return e instanceof Error ? e.message : 'Choose valid dates.'; }
}

/** When a partly recorded period's records start: "Nov 18, 6:29 PM". */
// A chat's file, or one line of it, that Catalyst could not read.
const missingUsage = (s: FinopsSummary) => !!(s.coverage.reasons.source_unreadable || s.coverage.reasons.source_line_too_long);
const recordsStart = (iso: string) => new Date(iso).toLocaleString('en-US', { month: 'short', day: 'numeric', hour: 'numeric', minute: '2-digit' });

/**
 * What the screen shows: the period's totals grouped by work type and the query that pins their
 * snapshot (from the read `summaryId`, kept while only the page changes), then one page of its tasks
 * read at `sequence`. `tasks` counts the period's tasks; `total` the tasks being paged (the search's
 * matches while searching, which the CLI finds). `all` is the period's whole task list, known only
 * while it fits on one page.
 */
interface Loaded {
 summaryKey: string; summaryId: number; summary: FinopsSummary; query: Record<string, unknown>;
 items: ItemSummary[]; total: number; tasks: number; sequence: number; all: ItemSummary[] | null;
}
type Groups = FinopsSummary['groups'] | 'failed';

/** One of the period's three figures: the value, and under it what it counts. */
function Tile({ label, value }: { label: string; value: ReactNode }) {
 return <div className="flex flex-col gap-1 rounded-xl border bg-card px-4 py-3.5">
  <b className="font-heading text-2xl font-semibold text-foreground tabular-nums">{value}</b>
  <span className="text-sm text-muted-foreground">{label}</span>
 </div>;
}

/**
 * Costs, what AI work cost: the period's estimated cost, commits and tasks, the cost grouped by
 * project, agent, work type or model, then the tasks. A task's Details opens its panel on the page,
 * above the list. The toolbar holds the period, the filters (agent, work type, project, model) and
 * search. Every figure is an estimate, and the page says so under it.
 */
export default function Finops() {
 const { runCli } = useApp();
 const uid = useId();
 const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
 const [period, setPeriod] = useState('week');
 const [range, setRange] = useState(() => ({ from: isoDay(new Date(Date.now() - 6 * 864e5)), to: isoDay(new Date()) }));
 const [picking, setPicking] = useState<{ from: string; to: string } | null>(null);
 const [filters, setFilters] = useState<Filters>(NO_FILTERS);
 const [filtering, setFiltering] = useState(false);
 // The model is typed, so it applies once typing pauses, not on every key.
 const [model, setModel] = useState('');
 useEffect(() => { const timer = window.setTimeout(() => setModel(filters.model.trim()), 400); return () => window.clearTimeout(timer); }, [filters.model]);
 const [groupBy, setGroupBy] = useState<GroupBy>('project');
 const [query, setQuery] = useState('');
 const [loaded, setLoaded] = useState<Loaded | null>(null);
 const [groups, setGroups] = useState<{ id: number; by: Partial<Record<GroupBy, Groups>> }>({ id: 0, by: {} });
 const [error, setError] = useState<string | null>(null);
 const [actionError, setActionError] = useState<string | null>(null);
 const [busy, setBusy] = useState(false);
 // View → Refresh reads the whole period again; a change to one task reads only its page again.
 const [refreshes, setRefreshes] = useState(0);
 const [pageReads, setPageReads] = useState(0);
 const [page, setPage] = useState(1);
 const [size, setSize] = useState<number>(PAGE_SIZES[0]);
 const [receiptId, setReceiptId] = useState<string | null>(null);
 const [renaming, setRenaming] = useState<ItemSummary | null>(null);
 const changedInReceipt = useRef(false);
 // Where focus goes when Clear filters takes its own button away.
 const filtersButton = useRef<HTMLButtonElement>(null);
 const latest = useRef(0);
 // The load on screen, which a new page or search builds on, and whether the next page read must
 // move past its snapshot because a task changed.
 const shown = useRef<Loaded | null>(null);
 const repin = useRef(false);
 const reread = () => { repin.current = true; setPageReads(n => n + 1); };

 useMenuCommand('finops-filters', () => setFiltering(true));
 // View → Refresh and a failed load's Try Again read the whole period again.
 const refresh = () => setRefreshes(n => n + 1);
 useMenuCommand('refresh', refresh);

 const q = query.trim().toLowerCase();
 const filterKey = JSON.stringify([period, period === 'custom' ? range : null, filters.agent, filters.type, filters.project, model]);
 // A new filter or search starts again at page 1; a task changed here, a receipt or Refresh keeps the page.
 const resetKey = JSON.stringify([filterKey, q]);
 const [seen, setSeen] = useState(resetKey);
 if (seen !== resetKey) { setSeen(resetKey); setPage(1); }

 // Filters apply as they change, so reads can overlap: only the latest may update the screen. The
 // period's summary is read again only for new filters or Refresh; the tasks are the CLI's own page.
 const summaryKey = JSON.stringify([filterKey, refreshes]);
 useEffect(() => {
  const request = ++latest.current;
  const stale = () => request !== latest.current;
  setBusy(true); setError(null);
  (async () => {
   const before = shown.current?.summaryKey === summaryKey ? shown.current : null;
   let head: Pick<Loaded, 'summaryId' | 'summary' | 'query'>;
   if (before) head = before;
   else {
    const base = { ...finopsRange(period, new Date(), range.from, range.to), timezone, provider: filterValue(filters.agent), work_type: filterValue(filters.type), project: filterValue(filters.project), model, group_by: 'work_type', sort: 'cost' };
    const summary = await finopsRequest(runCli, 'summary', base);
    if (stale()) return;
    head = { summaryId: request, summary, query: { ...base, snapshot_sequence: summary.sequence } };
   }
   // Pages keep one snapshot so rows do not shift; after a task changed, the page is read at the
   // newest one (no snapshot_sequence) so the change shows, and later pages keep that one.
   const fresh = before !== null && repin.current;
   const sequence: number | undefined = fresh ? undefined : before?.sequence ?? head.summary.sequence;
   const offset = (page - 1) * size;
   let next: Loaded;
   const part = await finopsRequest(runCli, 'items', { ...head.query, snapshot_sequence: sequence, limit: size, offset, ...(q ? { text: q } : {}) });
   if (stale()) return;
   if (q) {
    // The period's own task count, kept from the read before unless a task changed since.
    const kept = before && !fresh ? before : null;
    const tasks = kept ? kept.tasks : (await finopsRequest(runCli, 'items', { ...head.query, snapshot_sequence: part.sequence, limit: 1 })).total;
    if (stale()) return;
    next = { ...head, summaryKey, items: part.items, total: part.total, tasks, sequence: part.sequence, all: kept?.all ?? null };
   } else {
    next = { ...head, summaryKey, items: part.items, total: part.total, tasks: part.total, sequence: part.sequence, all: part.items.length >= part.total ? part.items : null };
   }
   if (fresh) repin.current = false;
   shown.current = next;
   setLoaded(next);
  })().catch(e => { if (!stale()) setError(e instanceof Error ? e.message : 'Couldn’t load costs.'); })
   .finally(() => { if (!stale()) setBusy(false); });
 }, [runCli, summaryKey, q, page, size, pageReads]);

 // The chosen grouping, read once per summary from its snapshot; by work type it is the summary's own.
 const summaryId = loaded?.summaryId;
 useEffect(() => {
  if (!loaded) return;
  let live = true;
  const by = groupBy;
  if (by === 'work_type' || (groups.id === loaded.summaryId && groups.by[by])) return;
  finopsRequest(runCli, 'summary', { ...loaded.query, group_by: by }).then(
   s => s.groups,
   (): Groups => 'failed',
  ).then(result => { if (live) setGroups(g => ({ id: loaded.summaryId, by: { ...(g.id === loaded.summaryId ? g.by : {}), [by]: result } })); });
  return () => { live = false; };
 }, [runCli, summaryId, groupBy]);

 // Commits are read from git per task, so only for the rows on screen, and again on Refresh.
 const outcomes = useOutcomes(runCli, loaded?.items.map(i => i.id) ?? [], refreshes);

 const changeStatus = async (item: ItemSummary, status: TaskStatus) => {
  setActionError(null);
  try { await setTaskStatus(runCli, item.id, status); }
  catch (e) { setActionError(e instanceof Error ? e.message : 'The status could not be changed.'); }
  finally { reread(); }
 };

 const summary = loaded?.summary;
 const periodName = period === 'custom' ? `${shortDay(range.from)} – ${shortDay(range.to)}` : PERIODS.find(p => p.value === period)?.label ?? '';
 const items = loaded?.items ?? [];
 // Usage counts before it is linked to a task, so the tasks can't say whether there is any.
 const used = !!summary && summary.coding.units > 0;
 const priced = !!summary && summary.coding.priced_units > 0;
 const cost = summary ? workCost(summary.coding) : '';
 // No read totals a period's commits; the sum is the period's only while all of its tasks are on screen.
 const wholePeriod = loaded !== null && !q && items.length >= loaded.tasks;
 const commitsKnown = items.every(i => outcomes[i.id] !== undefined);
 const commits = items.reduce((n, i) => { const o = outcomes[i.id]; return n + (o && o !== 'failed' ? o.linked : 0); }, 0);
 // The period's tasks, when they are all known here, so the chart can say how many fall in a group.
 const periodTasks = loaded?.all ?? null;
 const activeFilters = [filters.agent, filters.type, filters.project].filter(v => v !== ALL).length + (filters.model.trim() ? 1 : 0);
 const projects = Object.entries(summary?.projects ?? {}).sort((a, b) => a[1].localeCompare(b[1]));
 const grouped: Groups | undefined = groupBy === 'work_type' ? summary?.groups : groups.id === summaryId ? groups.by[groupBy] : undefined;
 const groupLabel = GROUP_BY.find(g => g.value === groupBy)!.label;
 /** How many of the period's tasks fall in a group, where a task belongs to groups the list can tell. */
 const tasksIn = (name: string): number | undefined => {
  if (!periodTasks) return undefined;
  if (groupBy === 'work_type') return periodTasks.filter(i => workTypeLabel(i.type) === name).length;
  if (groupBy === 'project') return periodTasks.filter(i => (summary?.projects[i.project] ?? i.project) === name).length;
  if (groupBy === 'provider') return periodTasks.filter(i => i.providers.some(p => toolName(p) === name)).length;
  return undefined;
 };

 const periodItems: FilterOption<string>[] = [...PERIODS, { value: 'custom', label: period === 'custom' ? periodName : 'Custom…' }];
 const choosePeriod = (next: string) => { if (next === 'custom') setPicking(range); else setPeriod(next); };
 const costLabel = cost.includes('priced so far') ? 'Estimated cost · priced so far' : 'Estimated cost';

 return <Window toolbar={
  <Toolbar title="Costs" page="finops" compactBelow={980}>
   <Segmented label="Period" value={period} onChange={choosePeriod} options={periodItems} again={period === 'custom' ? 'Change dates…' : undefined}/>
   <ShadButton ref={filtersButton} variant="outline" size="sm" onClick={() => setFiltering(true)}><Icon name="sliders" size={16}/>Filters{activeFilters > 0 && <Badge tone="brand">{activeFilters}</Badge>}</ShadButton>
   <SearchField fold value={query} onChange={setQuery}/>
  </Toolbar>
 }>
  <Page gap="lg" data-finops-private="true" aria-busy={busy}>
   {error ? <PanelError message={error} onRetry={refresh}/> : <ErrorNote message={actionError}/>}
   {!loaded && !error && <Loading label="Loading costs…"/>}
   {loaded && summary && <>
    {/* The period in three figures: what it cost (marked partial while some usage isn't priced), its commits and its tasks. */}
    <div data-tour="finops-metrics" role="region" aria-label={periodName} className="grid grid-cols-3 gap-3 @max-window-narrow:grid-cols-1">
     <Tile label={costLabel} value={cost.replace(/\s*priced so far/, '') || '—'}/>
     <Tile label="Commits" value={!wholePeriod ? '—' : commitsKnown ? commits.toLocaleString('en-US') : <Spinner/>}/>
     <Tile label="Tasks" value={loaded.tasks.toLocaleString('en-US')}/>
    </div>
    <div className="flex flex-col gap-1">
     {cost.includes('priced so far') && <Note>Priced so far · some usage isn’t priced yet.</Note>}
     <Note>If you pay for a monthly plan with your agent, this isn’t an extra bill.</Note>
     {!wholePeriod && <Note>Commit totals show when all the period’s tasks fit on one page.</Note>}
     {summary.partial && summary.earliest_available && <Note>Records start {recordsStart(summary.earliest_available)}.</Note>}
     {missingUsage(summary) && <Note>Some usage is missing: Catalyst couldn’t read all of a chat’s file.</Note>}
     {summary.unassigned.units > 0 && <Note>{summary.unassigned.tokens.total == null ? 'Some usage isn’t' : `${count(summary.unassigned.tokens.total)} tokens aren’t`} linked to a task yet. Catalyst groups prompts sent a few minutes apart.</Note>}
    </div>
    <ListCard label={`Cost by ${groupLabel.toLowerCase()}`} title={`Cost by ${groupLabel.toLowerCase()}`} tour="finops-cost-by"
     summary={<Segmented label="Group by" value={groupBy} onChange={setGroupBy} options={GROUPINGS}/>}>
     <CostBreakdown rows={priced && Array.isArray(grouped) ? costGroups({ groups: grouped, projects: summary.projects }, groupBy) : []} count={tasksIn}
      empty={used ? 'This usage isn’t priced yet.' : activeFilters > 0
       ? <span className="flex flex-wrap items-center gap-x-2">No usage matches these filters.<Button variant="link" size="sm" className="px-0" onClick={() => { setFilters(NO_FILTERS); filtersButton.current?.focus(); }}>Clear filters</Button></span>
       : 'No usage recorded yet.'}
      status={!priced ? undefined : grouped === undefined ? <Loading label="Loading…" lines={3}/> : grouped === 'failed' ? <ErrorNote message={`Cost by ${groupLabel.toLowerCase()} is unavailable.`}/> : undefined}/>
    </ListCard>
    {receiptId && <FinopsReceipt key={receiptId} panel workItemId={receiptId} query={{ ...loaded.query, snapshot_sequence: loaded.sequence }}
     onChanged={() => { changedInReceipt.current = true; }}
     onBack={() => { setReceiptId(null); if (changedInReceipt.current) { changedInReceipt.current = false; reread(); } }}/>}
    {items.length > 0 && <ListCard title="Tasks" label="Tasks">
     <TaskList tour="finops-tasks" items={items} projects={summary.projects}
      page={{ info: { number: page, size, total: loaded.total, pages: Math.max(1, Math.ceil(loaded.total / size)), as_of: '' }, onPage: setPage, onSize: n => { setSize(n); setPage(1); } }}
      onOpen={setReceiptId} onStatus={(item, s) => void changeStatus(item, s)} onRename={setRenaming}/>
    </ListCard>}
    {items.length === 0 && q && <EmptyCard title={`No tasks match “${query.trim()}”`}>Try another word, or clear the search.</EmptyCard>}
    <Note>{ESTIMATE_NOTE}</Note>
   </>}
  </Page>
  {picking && <Modal label="Custom range" title="Custom range" actions={<>
   <Button variant="secondary" onClick={() => setPicking(null)}>Cancel</Button>
   <Button variant="primary" disabled={rangeProblem(picking) !== null} onClick={() => { setRange(picking); setPeriod('custom'); setPicking(null); }}>Apply</Button>
  </>}>
   <div className="grid grid-cols-2 gap-4">
    <Field label="From" htmlFor={`${uid}-from`}><Input id={`${uid}-from`} type="date" value={picking.from} max={picking.to} onChange={e => setPicking({ ...picking, from: e.target.value })}/></Field>
    <Field label="To" htmlFor={`${uid}-to`}><Input id={`${uid}-to`} type="date" value={picking.to} min={picking.from} onChange={e => setPicking({ ...picking, to: e.target.value })}/></Field>
   </div>
   {picking.from && picking.to && rangeProblem(picking) && <Note>{rangeProblem(picking)}</Note>}
  </Modal>}
  {filtering && <Drawer label="Filters" onClose={() => setFiltering(false)} head={<h2 className="font-heading text-lg font-semibold text-foreground">Filters</h2>} foot={<>
   <Button variant="secondary" disabled={!activeFilters} onClick={() => setFilters(NO_FILTERS)}>Clear</Button>
   <Button variant="primary" className="ml-auto" onClick={() => setFiltering(false)}>Done</Button>
  </>}>
   <div className="flex flex-col gap-4">
    <Field label="Agent"><PopUp label="Agent" value={filters.agent} onChange={agent => setFilters(f => ({ ...f, agent }))} items={AGENTS}/></Field>
    <Field label="Work type"><PopUp label="Work type" value={filters.type} onChange={type => setFilters(f => ({ ...f, type }))} items={TYPES}/></Field>
    <Field label="Project"><PopUp label="Project" value={filters.project} onChange={project => setFilters(f => ({ ...f, project }))} items={[{ value: ALL, label: 'All projects' }, ...projects.map(([id, name]) => ({ value: id, label: name }))]}/></Field>
    <Field label="Model" htmlFor={`${uid}-model`}><Input id={`${uid}-model`} value={filters.model} onChange={e => { const value = e.target.value; setFilters(f => ({ ...f, model: value })); }} placeholder="For example: opus"/></Field>
   </div>
  </Drawer>}
  {renaming && <RenameTask title={renaming.title} onClose={() => setRenaming(null)} onRename={title => renameTask(runCli, renaming.id, title).then(reread)}/>}
 </Window>;
}
