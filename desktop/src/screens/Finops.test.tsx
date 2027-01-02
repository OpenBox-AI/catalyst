// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { readFileSync } from 'node:fs';
import Finops from './Finops';
import type { FinopsSummary } from '../cli/finops-types';
import { createBridge } from '../cli/bridge';
import { checkedBridge } from '../testing/allow-list';
import { MenuHubContext, createMenuHub, type MenuStatePart } from '../ui/menu';

const fixtures = Object.fromEntries(['status', 'summary', 'items', 'receipt', 'outcome'].map(kind => [kind, JSON.parse(readFileSync(`src/cli/testdata/finops-${kind}.json`, 'utf8'))]));
let services: { runCli: ReturnType<typeof createBridge>['runCli'] };
// The window's session: this Mac's localStorage is its storage.
const platform = { track: vi.fn() };
vi.mock('../app-context', () => ({ useApp: () => ({ ...services, storage: localStorage, platform }) }));
beforeEach(() => localStorage.clear());
afterEach(cleanup);

const B = 1_000_000_000;
type Call = { args: string[]; input: Record<string, unknown> };
/** Priced coding totals of `nanos`. */
const priced = (doc: { coding: Record<string, unknown> }, nanos: number) => ({ ...doc.coding, units: 1, priced_units: 1, unpriced_units: 0, estimated_usd_nanos: nanos });

/** A CLI answering from the fixtures; `edit` changes a document before it is sent. */
function setup(edit?: (kind: string, doc: any, input: Record<string, unknown>) => void) {
 const calls: Call[] = [];
 const run = vi.fn(async (args: string[], input: string | undefined, line: (s: string) => void) => {
  const parsed = JSON.parse(input ?? '{}') as Record<string, unknown>;
  calls.push({ args, input: parsed });
  const doc = structuredClone(fixtures[args[1]!] ?? {});
  if (args[1] === 'summary') {
   doc.data.coding = priced(doc.data, 10 * B);
   doc.data.groups = parsed.group_by === 'activity' ? [{ key: 'implement', totals: priced(doc.data, 7 * B) }, { key: 'mixed', totals: priced(doc.data, 3 * B) }]
    : parsed.group_by === 'provider' ? [{ key: 'codex', totals: priced(doc.data, 10 * B) }]
    : [{ key: 'feature', totals: priced(doc.data, 6 * B) }, { key: 'bugfix', totals: priced(doc.data, 4 * B) }];
  }
  edit?.(args[1]!, doc, parsed);
  // The CLI keeps the tasks whose title contains `text`, ignoring case, and counts only those.
  if (!edit && args[1] === 'items' && typeof parsed.text === 'string') {
   const text = parsed.text.toLowerCase();
   doc.data.items = doc.data.items.filter((i: { title: string }) => i.title.toLowerCase().includes(text));
   doc.data.total = doc.data.items.length;
  }
  line(JSON.stringify(doc));
  return { code: 0, stderr: '' };
 });
 services = checkedBridge({ run });
 const menu: MenuStatePart[] = [];
 const hub = createMenuHub(part => menu.push(part));
 render(<MenuHubContext.Provider value={hub}><Finops/></MenuHubContext.Provider>);
 return { calls, run, hub, menu };
}
const summaries = (calls: Call[]) => calls.filter(c => c.args[1] === 'summary').map(c => c.input);
const press = (el: HTMLElement) => fireEvent.pointerDown(el, { button: 0, ctrlKey: false, pointerType: 'mouse' });
/** Chooses `option` in the pop-up named `label`. */
function choose(label: string, option: string) {
 press(screen.getByRole('combobox', { name: label }));
 fireEvent.click(within(screen.getByRole('listbox')).getByRole('option', { name: option }));
}
/** Chooses `option` in the segmented switch named `label` (Period, Group by). */
function pick(label: string, option: string) {
 fireEvent.click(within(screen.getByRole('radiogroup', { name: label })).getByRole('radio', { name: option }));
}
const chosen = (label: string) => within(screen.getByRole('radiogroup', { name: label })).getAllByRole('radio').find(r => r.getAttribute('aria-checked') === 'true')?.textContent;
/** The period's three tiles, each as "value label". */
const tiles = () => [...document.querySelectorAll('[data-tour="finops-metrics"] > div')].map(t => `${t.querySelector('b')!.textContent} ${t.querySelector('span:last-child')!.textContent}`);
const figure = () => document.querySelector('[data-tour="finops-metrics"] b')!.textContent;
/** The Tasks list's rows, by task name. */
const taskRow = (name: string) => screen.getByText(name).closest('[data-slot="setting-row"]') as HTMLElement;
const breakdown = () => screen.getByRole('region', { name: /^Cost by / });

describe('Costs', () => {
 it('has the section’s title in the toolbar and no page subtitle', async () => {
  setup();
  await screen.findByText('Invoice export');
  const toolbar = screen.getByRole('banner');
  expect(within(toolbar).getByRole('heading', { name: 'Costs' })).toBeTruthy();
  expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
  expect(document.body.textContent).not.toMatch(/Records stay on this Mac|Times in|Weeks start/);
 });

 it('loads This Week by default, every filter the CLI accepts, and the tasks by cost', async () => {
  const { calls } = setup();
  await screen.findByText('Invoice export');
  expect(within(screen.getByRole('radiogroup', { name: 'Period' })).getAllByRole('radio').map(r => r.textContent)).toEqual(['Today', 'This week', 'This month', 'Custom…']);
  expect(chosen('Period')).toBe('This week');
  const [first] = summaries(calls);
  expect(Object.keys(first!)).toEqual(['start', 'end', 'timezone', 'provider', 'work_type', 'project', 'model', 'group_by', 'sort']);
  const start = new Date(first!.start as string);
  expect(start.getDay()).toBe(1);
  expect(first!.group_by).toBe('work_type');
  expect(calls.find(c => c.args[1] === 'items')?.input).toMatchObject({ sort: 'cost', limit: 10, offset: 0, snapshot_sequence: 4 });
 });

 it('shows the estimated cost, commits and tasks as three tiles, the cost by project, and the footnote', async () => {
  const { calls } = setup((kind, doc, input) => { if (kind === 'summary' && input.group_by === 'project') doc.data.groups = [{ key: 'test-project', totals: priced(doc.data, 10 * B) }]; });
  await screen.findByText('Invoice export');
  await waitFor(() => expect(tiles()).toEqual(['$10.00 Estimated cost', '0 Commits', '1 Tasks']));
  expect(screen.getByText('If you pay for a monthly plan with your agent, this isn’t an extra bill.')).toBeTruthy();
  expect(chosen('Group by')).toBe('Project');
  expect(within(screen.getByRole('radiogroup', { name: 'Group by' })).getAllByRole('radio').map(r => r.textContent)).toEqual(['Project', 'Agent', 'Work type', 'Model']);
  expect(within(breakdown()).getByRole('heading', { name: 'Cost by project' })).toBeTruthy();
  expect(await within(breakdown()).findByText('$10.00')).toBeTruthy();
  expect(summaries(calls).some(s => s.group_by === 'project' && s.snapshot_sequence === 4)).toBe(true);
  expect(screen.getByText('Estimates use recorded usage and available model rates. Your provider’s bill may differ.')).toBeTruthy();
  // Each task: what was asked, "project · agent · type", its cost and Details.
  const row = taskRow('Invoice export');
  expect(within(row).getByRole('button', { name: 'Details for Invoice export' })).toBeTruthy();
  expect(row.textContent).toMatch(/ · Feature/);
  // The period's effort bar is not on the page; a task's own panel shows where its effort went.
  expect(screen.queryByText(/Where the effort went/i)).toBeNull();
 });

 it('says when a partly recorded period’s records start, in one muted line', async () => {
  setup((kind, doc) => { if (kind === 'summary') Object.assign(doc.data, { partial: true, earliest_available: '2026-11-18T18:29:00' }); });
  const note = await screen.findByText('Records start Nov 18, 6:29 PM.');
  expect(note.getAttribute('data-slot')).toBe('note');
  expect(document.querySelector('[data-slot="alert"]')).toBeNull();
  expect(screen.queryByText(/only partly recorded/)).toBeNull();
 });

 it('says that usage is missing when a chat’s file could not be read', async () => {
  const note = 'Some usage is missing: Catalyst couldn’t read all of a chat’s file.';
  const withReasons = (reasons: Record<string, number>) => setup((kind, doc) => { if (kind === 'summary') Object.assign((doc.data as never as FinopsSummary).coverage, { reasons }); });
  for (const reason of ['source_unreadable', 'source_line_too_long']) {
   withReasons({ [reason]: 1 });
   expect(await screen.findByText(note)).toBeTruthy();
   cleanup();
  }
  // Other gaps, such as a chat without a file yet, say nothing here.
  withReasons({ source_unavailable: 1 });
  await screen.findByText('Invoice export');
  expect(screen.queryByText(note)).toBeNull();
 });

 it('shows a gap instead of a whole: the priced part, and that some usage is not priced yet', async () => {
  setup((kind, doc) => { if (kind === 'summary') Object.assign(doc.data, { coding: { ...priced(doc.data as never, 1_800_000_000), units: 3, unpriced_units: 2 } }); });
  await waitFor(() => expect(figure()).toBe('$1.80'));
  expect(tiles()[0]).toBe('$1.80 Estimated cost · priced so far');
  expect(screen.getByText('Priced so far · some usage isn’t priced yet.')).toBeTruthy();
 });

 it('says nothing about records when the period is fully recorded', async () => {
  setup((kind, doc) => { if (kind === 'summary') Object.assign(doc.data, { partial: false, earliest_available: '2026-11-18T18:29:00' }); });
  await screen.findByText('Invoice export');
  expect(screen.queryByText(/Records start/)).toBeNull();
 });

 it('draws Filters with the app’s icon, and has no Columns', async () => {
  const { menu } = setup();
  await screen.findByText('Invoice export');
  const toolbar = screen.getByRole('banner');
  expect(within(toolbar).getByRole('button', { name: 'Filters' }).querySelector('svg.lucide-sliders-horizontal')).toBeTruthy();
  expect(within(toolbar).queryByRole('button', { name: 'Columns' })).toBeNull();
  expect(menu.some(part => part.finopsColumns !== undefined)).toBe(false);
 });

 it('groups the cost by the dimension chosen in Group by', async () => {
  const { calls } = setup();
  await screen.findByRole('heading', { name: 'Cost by project' });
  pick('Group by', 'Agent');
  expect(await screen.findByRole('heading', { name: 'Cost by agent' })).toBeTruthy();
  expect(await within(breakdown()).findByText('Codex')).toBeTruthy();
  pick('Group by', 'Work type');
  expect(within(breakdown()).getByText('Feature')).toBeTruthy();
  expect(within(breakdown()).getByText('$6.00')).toBeTruthy();
  expect(summaries(calls).some(s => s.group_by === 'provider' && s.snapshot_sequence === 4)).toBe(true);
 });

 describe('cost breakdown without tasks', () => {
  /** A period with no tasks: `units` calls, of which `price` have a price. */
  const noTasks = (units: number, price: number) => setup((kind, doc) => {
   if (kind === 'items') { doc.data.items = []; doc.data.total = 0; }
   if (kind === 'summary') {
    Object.assign(doc.data.coding, { units, priced_units: price, unpriced_units: units - price, estimated_usd_nanos: price * B });
    doc.data.groups = units ? [{ key: '', totals: { ...doc.data.coding } }] : [];
   }
  });

  it('says no usage is recorded yet when there is none, and shows no Tasks list', async () => {
   noTasks(0, 0);
   expect(await screen.findByText('No usage recorded yet.')).toBeTruthy();
   expect(screen.queryByRole('region', { name: 'Tasks' })).toBeNull();
   expect(screen.queryByRole('list', { name: 'Cost breakdown' })).toBeNull();
  });

  it('lists the cost of usage that no task has, whatever the grouping', async () => {
   noTasks(3, 3);
   for (const by of ['Work type', 'Project', 'Agent', 'Model']) {
    const list = await screen.findByRole('list', { name: 'Cost breakdown' });
    expect(within(list).getAllByRole('listitem').map(li => li.textContent)).toEqual([expect.stringContaining('$3.00')]);
    expect(screen.queryByText('No usage recorded yet.')).toBeNull();
    const next = screen.queryByRole('radio', { name: by });
    if (next) fireEvent.click(next);
   }
  });

  it('says that usage without a price isn’t priced yet', async () => {
   noTasks(3, 0);
   expect(await screen.findByText('This usage isn’t priced yet.')).toBeTruthy();
   expect(screen.queryByText('No usage recorded yet.')).toBeNull();
  });

  it('says when no usage matches the filters, and clears them', async () => {
   const { calls } = noTasks(0, 0);
   await screen.findByText('No usage recorded yet.');
   fireEvent.click(screen.getByRole('button', { name: /^Filters/ }));
   await screen.findByRole('dialog', { name: 'Filters' });
   choose('Agent', 'Codex');
   fireEvent.click(screen.getByRole('button', { name: 'Done' }));
   expect(await screen.findByText(/No usage matches these filters/)).toBeTruthy();
   fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }));
   expect(await screen.findByText('No usage recorded yet.')).toBeTruthy();
   expect(summaries(calls).at(-1)!.provider).toBe('');
   expect(document.activeElement).toBe(screen.getByRole('button', { name: /^Filters/ }));
  });
 });

 it('filters by agent, work type, project and model in the Filters drawer, and counts the filters', async () => {
  const { calls } = setup();
  await screen.findByText('Invoice export');
  fireEvent.click(screen.getByRole('button', { name: /^Filters/ }));
  const drawer = await screen.findByRole('dialog', { name: 'Filters' });
  choose('Agent', 'Codex');
  await waitFor(() => expect(summaries(calls).some(s => s.provider === 'codex')).toBe(true));
  choose('Work type', 'Bug fix');
  await waitFor(() => expect(summaries(calls).some(s => s.provider === 'codex' && s.work_type === 'bugfix')).toBe(true));
  choose('Project', 'Project');
  await waitFor(() => expect(summaries(calls).some(s => s.project === 'test-project')).toBe(true));
  const model = within(drawer).getByRole('textbox', { name: 'Model' });
  fireEvent.change(model, { target: { value: 'op' } });
  fireEvent.change(model, { target: { value: 'opus' } });
  await waitFor(() => expect(summaries(calls).some(s => s.model === 'opus')).toBe(true));
  expect(summaries(calls).some(s => s.model === 'op')).toBe(false);
  expect(screen.getByRole('button', { name: /^Filters/ }).textContent).toBe('Filters4');
  fireEvent.click(within(drawer).getByRole('button', { name: 'Clear' }));
  await waitFor(() => expect(summaries(calls).at(-1)).toMatchObject({ provider: '', work_type: '', project: '', model: '' }));
  fireEvent.click(within(drawer).getByRole('button', { name: 'Done' }));
  await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Filters' })).toBeNull());
 });

 it('opens Filters from the View menu', async () => {
  const { hub } = setup();
  await screen.findByText('Invoice export');
  act(() => hub.dispatch('finops-filters'));
  expect(await screen.findByRole('dialog', { name: 'Filters' })).toBeTruthy();
 });

 it('asks for a custom range in a modal and shows it in the Period switch', async () => {
  const { calls } = setup();
  await screen.findByText('Invoice export');
  pick('Period', 'Custom…');
  const dialog = await screen.findByRole('dialog', { name: 'Custom range' });
  fireEvent.change(within(dialog).getByLabelText('From'), { target: { value: '2026-11-05' } });
  fireEvent.change(within(dialog).getByLabelText('To'), { target: { value: '2026-11-01' } });
  expect((within(dialog).getByRole('button', { name: 'Apply' }) as HTMLButtonElement).disabled).toBe(true);
  fireEvent.change(within(dialog).getByLabelText('To'), { target: { value: '2026-11-07' } });
  fireEvent.click(within(dialog).getByRole('button', { name: 'Apply' }));
  await waitFor(() => expect(chosen('Period')).toBe('Nov 5 – Nov 7'));
  await waitFor(() => expect(summaries(calls).some(s => new Date(s.start as string).getDate() === 5 && new Date(s.end as string).getDate() === 8)).toBe(true));
 });

 it('narrows the list as you search, leaving the period’s figures alone', async () => {
  setup();
  await screen.findByText('Invoice export');
  fireEvent.change(screen.getByRole('searchbox', { name: 'Search' }), { target: { value: 'zzz' } });
  expect(await screen.findByText('No tasks match “zzz”')).toBeTruthy();
  expect(tiles()[2]).toBe('1 Tasks');
  expect(figure()).toBe('$10.00');
 });

 it('names each task’s agents and project in its row', async () => {
  setup((kind, doc) => { if (kind === 'items') doc.data.items[0].providers = ['claude-code', 'codex']; });
  await screen.findByText('Invoice export');
  expect(taskRow('Invoice export').textContent).toContain('Claude Code, Codex · Feature');
 });

 it('offers Try Again on a failed load, reading the period again as View → Refresh does', async () => {
  let failing = true;
  const { calls } = setup((kind, doc) => { if (kind === 'summary' && failing) { doc.kind = 'nope'; } });
  const retry = await screen.findByRole('button', { name: 'Try again' });
  expect(screen.queryByText('Invoice export')).toBeNull();
  const before = summaries(calls).length;
  failing = false;
  fireEvent.click(retry);
  expect(await screen.findByText('Invoice export')).toBeTruthy();
  expect(summaries(calls).length).toBeGreaterThan(before);
  expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull();
 });

 it('opens a task’s panel from Details, above the list, and closes it', async () => {
  platform.track.mockClear();
  const { calls } = setup();
  fireEvent.click(within(taskRow(await screen.findByText('Invoice export').then(() => 'Invoice export'))).getByRole('button', { name: 'Details for Invoice export' }));
  const panel = await screen.findByRole('region', { name: 'Task' });
  expect(within(panel).getByText('Task')).toBeTruthy();
  expect(await within(panel).findByRole('heading', { name: 'Invoice export' })).toBeTruthy();
  expect(await within(panel).findByText('What it cost')).toBeTruthy();
  for (const title of ['What it produced', 'How efficient', 'Compared with your typical']) expect(within(panel).getByText(title)).toBeTruthy();
  expect(platform.track).toHaveBeenCalledExactlyOnceWith('finops_receipt_opened');
  await waitFor(() => expect(calls.some(c => c.args[1] === 'receipt' && c.input.work_item_id === 'work-99170048d1df1c6ac629a26c')).toBe(true));
  // The page stays Costs: the panel sits between the breakdown and the tasks.
  expect(screen.getByRole('heading', { name: 'Costs' })).toBeTruthy();
  expect(panel.compareDocumentPosition(screen.getByRole('region', { name: 'Tasks' })) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  fireEvent.click(within(panel).getByRole('button', { name: 'Close' }));
  await waitFor(() => expect(screen.queryByRole('region', { name: 'Task' })).toBeNull());
 });

 it('changes a task’s status from its row menu, then reads the list again', async () => {
  const { calls } = setup((kind, doc) => { if (kind === 'mutate') Object.assign(doc, { schema_version: 1, finops_version: 1, kind: 'mutate', data: { epoch: 1, revision: 2, work_item_id: 'w', duplicate: false } }); });
  await screen.findByText('Invoice export');
  const before = calls.filter(c => c.args[1] === 'items').length;
  press(screen.getByRole('button', { name: 'Task actions' }));
  fireEvent.click(within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Mark completed' }));
  await waitFor(() => expect(calls.find(c => c.args[1] === 'mutate')?.input).toMatchObject({ action: 'update', status: 'completed' }));
  await waitFor(() => expect(calls.filter(c => c.args[1] === 'items').length).toBeGreaterThan(before));
 });

 describe('a period with more tasks than one page', () => {
  const TOTAL = 120;
  /** The CLI's own pages of a 120-task period; a status changed by the developer shows from the next snapshot on. */
  function many() {
   const done = new Set<string>();
   const cli = setup((kind, doc, input) => {
    if (kind === 'mutate') { done.add(String(input.work_item_id)); Object.assign(doc, { schema_version: 1, finops_version: 1, kind: 'mutate', data: { epoch: 1, revision: 2, work_item_id: input.work_item_id, duplicate: false } }); }
    if (kind !== 'items') return;
    const offset = Number(input.offset ?? 0);
    const limit = Number(input.limit);
    const text = typeof input.text === 'string' ? input.text.toLowerCase() : '';
    const matching = Array.from({ length: TOTAL }, (_, n) => n).filter(n => `task ${n}`.includes(text));
    doc.data.total = matching.length;
    doc.data.sequence = input.snapshot_sequence ?? 5;
    doc.data.items = matching.slice(offset, offset + limit).map(n => {
     const id = `work-${n}`;
     return { ...doc.data.items[0], id, title: `Task ${n}`, status: done.has(id) && input.snapshot_sequence !== 4 ? 'completed' : 'in_progress' };
    });
   });
   const of = (kind: string) => cli.calls.filter(c => c.args[1] === kind);
   const outcomes = () => of('outcome').map(c => c.args.at(-1));
   return { ...cli, of, outcomes };
  }
  const rows = () => [...within(screen.getByRole('region', { name: 'Tasks' })).getAllByRole('button', { name: /^Details for / })].map(b => b.getAttribute('aria-label')!.replace('Details for ', ''));
  const ten = (from: number) => Array.from({ length: 10 }, (_, n) => `Task ${from + n}`);
  const pager = () => screen.getByRole('navigation', { name: 'Pages' });

  it('reads one page of tasks from the CLI, and commits only for the rows on screen', async () => {
   const { of, outcomes } = many();
   await screen.findByText('Task 0');
   expect(of('items').map(c => c.input)).toEqual([expect.objectContaining({ limit: 10, offset: 0, snapshot_sequence: 4 })]);
   expect(tiles()[2]).toBe('120 Tasks');
   expect(rows()).toEqual(ten(0));
   await waitFor(() => expect(outcomes()).toHaveLength(10));
   expect(new Set(outcomes())).toEqual(new Set(Array.from({ length: 10 }, (_, n) => `work-${n}`)));
   // Commits are counted per task, so the period's total is not known from one page of it, and the
   // page says so in visible text rather than a hover title.
   expect(tiles()[1]).toBe('— Commits');
   expect(screen.getByText('Commit totals show when all the period’s tasks fit on one page.')).toBeTruthy();
  });

  it('reads the next page from the CLI, at the same snapshot, and only its commits', async () => {
   const { of, outcomes } = many();
   await screen.findByText('Task 0');
   await waitFor(() => expect(outcomes()).toHaveLength(10));
   fireEvent.click(within(pager()).getByRole('button', { name: '2' }));
   await waitFor(() => expect(rows()).toEqual(ten(10)));
   expect(of('items').at(-1)?.input).toMatchObject({ limit: 10, offset: 10, snapshot_sequence: 4 });
   await waitFor(() => expect(outcomes()).toHaveLength(20));
   expect(outcomes().slice(10)).toEqual(expect.arrayContaining(['work-10', 'work-19']));
   expect(of('summary').filter(c => c.input.group_by === 'work_type')).toHaveLength(1);
   fireEvent.click(within(pager()).getByRole('button', { name: '12' }));
   await waitFor(() => expect(rows()).toEqual(ten(110)));
  });

  it('reads only the page again after one status change, and stays on that page', async () => {
   const { of, outcomes } = many();
   await screen.findByText('Task 0');
   fireEvent.click(within(pager()).getByRole('button', { name: '3' }));
   await waitFor(() => expect(rows()).toEqual(ten(20)));
   await waitFor(() => expect(outcomes()).toHaveLength(20));
   const summaries = of('summary').length;
   const items = of('items').length;
   const row = taskRow('Task 21');
   press(within(row).getByRole('button', { name: 'Task actions' }));
   fireEvent.click(within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Mark completed' }));
   await waitFor(() => expect(within(taskRow('Task 21')).getByText('Done')).toBeTruthy());
   expect(of('items').length).toBe(items + 1);
   // Read at the newest snapshot, so the new status shows; the page and its place are kept.
   expect(of('items').at(-1)?.input).toMatchObject({ limit: 10, offset: 20 });
   expect(of('items').at(-1)?.input.snapshot_sequence).toBeUndefined();
   expect(rows()).toEqual(ten(20));
   await new Promise(r => setTimeout(r, 30));
   expect(of('summary').length).toBe(summaries);
   expect(outcomes()).toHaveLength(20);
   // Later pages keep the newer snapshot.
   fireEvent.click(within(pager()).getByRole('button', { name: '4' }));
   await waitFor(() => expect(rows()).toEqual(ten(30)));
   expect(of('items').at(-1)?.input).toMatchObject({ offset: 30, snapshot_sequence: 5 });
  });

  it('keeps the page a task panel was opened from, and closing it stays there', async () => {
   many();
   await screen.findByText('Task 0');
   fireEvent.click(within(pager()).getByRole('button', { name: '2' }));
   await waitFor(() => expect(rows()).toEqual(ten(10)));
   fireEvent.click(taskRow('Task 12'));
   const panel = await screen.findByRole('region', { name: 'Task' });
   fireEvent.click(within(panel).getByRole('button', { name: 'Close' }));
   await waitFor(() => expect(screen.queryByRole('region', { name: 'Task' })).toBeNull());
   expect(rows()).toEqual(ten(10));
   expect(within(pager()).getByRole('button', { name: '2' }).getAttribute('aria-current')).toBe('page');
  });

  it('searches every task of the period through the CLI, reading one page of matches', async () => {
   const { of } = many();
   await screen.findByText('Task 0');
   const before = of('items').length;
   fireEvent.change(screen.getByRole('searchbox', { name: 'Search' }), { target: { value: 'Task 115' } });
   await waitFor(() => expect(rows()).toEqual(['Task 115']));
   // One read of the matches, never the whole period: the CLI searches it.
   const reads = of('items').slice(before);
   expect(reads).toHaveLength(1);
   expect(reads[0]!.input).toMatchObject({ text: 'task 115', limit: 10, offset: 0, snapshot_sequence: 4 });
   expect(tiles()[2]).toBe('120 Tasks');
  });

  it('pages through the matches the CLI found', async () => {
   const { of } = many();
   await screen.findByText('Task 0');
   fireEvent.change(screen.getByRole('searchbox', { name: 'Search' }), { target: { value: 'task 1' } });
   // Task 1, 10–19 and 100–119: 31 matches, so 4 pages.
   await waitFor(() => expect(rows()).toEqual(['Task 1', ...ten(10).slice(0, 9)]));
   fireEvent.click(within(pager()).getByRole('button', { name: '4' }));
   await waitFor(() => expect(rows()).toEqual(['Task 119']));
   expect(of('items').at(-1)?.input).toMatchObject({ limit: 10, offset: 30 });
  });

  it('goes back to the first page when the filters or the search change', async () => {
   const { of } = many();
   await screen.findByText('Task 0');
   fireEvent.click(within(pager()).getByRole('button', { name: '2' }));
   await waitFor(() => expect(rows()).toEqual(ten(10)));
   pick('Period', 'This month');
   await waitFor(() => expect(of('items').at(-1)?.input).toMatchObject({ offset: 0 }));
   await waitFor(() => expect(rows()).toEqual(ten(0)));
  });
 });

 it('counts the period’s commits when all of its tasks are on screen', async () => {
  const commit = (n: number) => ({ sha: String(n).repeat(40), subject: `Commit ${n}`, author_time: '2026-11-18T10:00:00Z', checkout: '/r/api', lines_added: 1, lines_removed: 0 });
  setup((kind, doc) => { if (kind === 'outcome') Object.assign(doc.data, { commits: [1, 2, 3].map(commit), linked: 3 }); });
  await screen.findByText('Invoice export');
  await waitFor(() => expect(tiles()[1]).toBe('3 Commits'));
 });

 it('reads the period again on View → Refresh, keeping the page’s place', async () => {
  const { calls, hub } = setup();
  await screen.findByText('Invoice export');
  const before = summaries(calls).length;
  act(() => hub.dispatch('refresh'));
  await waitFor(() => expect(summaries(calls).length).toBeGreaterThan(before));
  expect(await screen.findByText('Invoice export')).toBeTruthy();
 });

 it('ignores a load that finishes after a newer one', async () => {
  let release: (() => void) | undefined;
  const run = vi.fn(async (args: string[], input: string | undefined, line: (s: string) => void) => {
   const doc = structuredClone(fixtures[args[1]!]);
   if (args[1] === 'items' && !input?.includes('"provider":"codex"') && release === undefined && run.mock.calls.filter(c => c[0][1] === 'items').length > 1) {
    await new Promise<void>(r => { release = r; });
    doc.data.items = doc.data.items.map((i: { title: string }) => ({ ...i, title: 'Stale task' }));
   }
   line(JSON.stringify(doc));
   return { code: 0, stderr: '' };
  });
  services = checkedBridge({ run });
  render(<Finops/>);
  await screen.findByText('Invoice export');
  pick('Period', 'This month');
  await waitFor(() => expect(release).toBeDefined());
  fireEvent.click(screen.getByRole('button', { name: /^Filters/ }));
  choose('Agent', 'Codex');
  await waitFor(() => expect(run.mock.calls.some(c => c[0][1] === 'items' && String(c[1]).includes('"provider":"codex"'))).toBe(true));
  release!();
  await new Promise(r => setTimeout(r, 50));
  expect(screen.queryByText('Stale task')).toBeNull();
 });
});
