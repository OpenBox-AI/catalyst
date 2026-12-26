// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, renderHook, screen, waitFor, within } from '@testing-library/react';
import { checkedBridge } from '../testing/allow-list';
import type { ItemSummary, Totals } from '../cli/finops-types';
import { DEFAULT_COLUMNS, OPTIONAL_COLUMNS, RenameTask, TaskBadges, TaskTable, provenanceLabel, roiFacts, useOutcomes } from './FinopsTaskRow';

afterEach(cleanup);
const B = 1_000_000_000;
const totals = (nanos: number, over: Partial<Totals> = {}): Totals => ({ units: 3, tokens: { input: 1_200_000, output: 84_000, cache_read: 30_000_000, cache_write: 1_000_000, reasoning: null, total: 32_284_000 }, unknown_units: 0, priced_units: 3, unpriced_units: 0, estimated_usd_nanos: nanos, estimated_cache_read_usd_nanos: nanos * 0.81, split_recorded_usd_nanos: nanos, split_unrecorded_units: 0, reported: {}, ...over });
const item = (over: Partial<ItemSummary> = {}): ItemSummary => ({ id: 'w', project: 'p', title: 'Fix session timeline reads', type: 'bugfix', status: 'completed', provenance: 'provisional', revision: 1, created_at: '2026-11-15T00:00:00Z', updated_at: '2026-11-17T00:00:00Z', partial: false, sessions: 3, providers: ['claude-code'], totals: totals(12.4 * B), whole_item_totals: totals(54.85 * B), analysis: totals(0), effort: { by_activity: [], labelled_usd_nanos: 40 * B, unlabelled_usd_nanos: 0, rework_share_bp: 1300, unlabelled_share_bp: 0, partial: false }, baseline: { work_type: 'bugfix', median_usd_nanos: 30.47 * B, tasks: 12 }, ...over });
const outcome = { linked: 6, totals: { lines_added: 412, lines_removed: 88 } };

it('answers the ROI question on one row', () => {
 expect(roiFacts(item(), outcome, 'whole')).toEqual({ cost: '$54.85', sessions: '3 chats', tokens: '1.2M in · 84K out · 31M cache', produced: '6 commits · +412 −88', rereading: '81%', rework: '13%', compared: '1.8× your typical bug fix' });
});

it('keeps the period cost in the list, and the whole task for efficiency and comparison', () => {
 const facts = roiFacts(item(), undefined, 'filtered');
 expect(facts.cost).toBe('$12.40');
 expect(facts.compared).toBe('1.8× your typical bug fix');
 expect(facts.produced).toBe('Checking commits…');
});

it('shows nothing weak: no comparison below five tasks, no shares without data', () => {
 const facts = roiFacts(item({ baseline: undefined, effort: undefined, whole_item_totals: totals(4 * B, { split_recorded_usd_nanos: 0 }) }), 'failed', 'whole');
 expect(facts.compared).toBe('Not enough history yet');
 expect(facts.rework).toBe('—');
 expect(facts.rereading).toBe('—');
 expect(facts.produced).toBe('Commits unavailable');
});

it('compares nothing for a task with no priced cost', () => {
 const facts = roiFacts(item({ whole_item_totals: totals(0, { priced_units: 0, unpriced_units: 3, split_recorded_usd_nanos: 0, estimated_cache_read_usd_nanos: 0 }) }), outcome, 'whole');
 expect(facts.cost).toBe('Not priced: no rate for this model yet');
 expect(facts.compared).toBe('—');
});

const cells = (row: HTMLElement) => [...row.querySelectorAll('th, td')].map(c => c.textContent);
function table(items: ItemSummary[], over: Partial<Parameters<typeof TaskTable>[0]> = {}) {
 const h = { onOpen: vi.fn(), onStatus: vi.fn(), onRename: vi.fn() };
 render(<TaskTable items={items} outcomes={{ w: outcome }} costLabel="Estimated Cost" columns={DEFAULT_COLUMNS} empty="No tasks in this period" {...h} {...over}/>);
 return h;
}

it('shows the task, its cost, commits and comparison by default, with the rest behind Columns', () => {
 expect(OPTIONAL_COLUMNS).toEqual(['Commits', 'vs typical', 'Tokens', 'Re-reading', 'Rework', 'Agents']);
 expect(DEFAULT_COLUMNS).toEqual(['Commits', 'vs typical']);
 table([item(), item({ id: 'v', title: 'Add export', status: 'in_progress' })]);
 const rows = within(screen.getByRole('table')).getAllByRole('row');
 expect(cells(rows[0]!)).toEqual(['Task', 'Estimated Cost', 'Commits', 'vs typical', 'Actions']);
 expect(cells(rows[1]!).slice(0, 4)).toEqual(['Fix session timeline readsDoneBug fix · Automatic', '$12.40', '6', '1.8×']);
 // A task in progress is the default, so it carries no badge; commits still being read show a spinner.
 expect(cells(rows[2]!).slice(0, 3)).toEqual(['Add exportBug fix · Automatic', '$12.40', 'Checking commits…']);
 expect(rows[1]!.querySelectorAll('td')[2]!.getAttribute('title')).toBe('6 commits · +412 −88');
});

it('says in the Commits cell whether there are commits, none, a read in progress or no answer', () => {
 const states: Record<string, Parameters<typeof TaskTable>[0]['outcomes'][string]> = {
  none: { linked: 0, totals: { lines_added: 0, lines_removed: 0 } },
  reading: undefined,
  failed: 'failed',
  three: { linked: 3, totals: { lines_added: 5, lines_removed: 1 } },
 };
 const ids = Object.keys(states);
 table(ids.map(id => item({ id, title: id })), { outcomes: states });
 const commits = within(screen.getByRole('table')).getAllByRole('row').slice(1).map(r => r.querySelectorAll('td')[2]!);
 expect(commits.map(c => c.textContent)).toEqual(['0', 'Checking commits…', 'Unavailable', '3']);
 expect(commits.map(c => c.getAttribute('title'))).toEqual(['No commits', 'Checking commits…', 'Commits unavailable', '3 commits · +5 −1']);
 // Only the read in progress shows the spinner; its words are there for a screen reader.
 expect(commits.map(c => c.querySelector('svg') !== null)).toEqual([false, true, false, false]);
 expect(commits[1]!.querySelector('.sr-only')?.textContent).toBe('Checking commits…');
});

it('adds the optional columns chosen, each header explaining its term', () => {
 table([item()], { columns: OPTIONAL_COLUMNS });
 const head = within(screen.getByRole('table')).getAllByRole('row')[0]!;
 expect(cells(head)).toEqual(['Task', 'Estimated Cost', 'Commits', 'vs typical', 'Tokens', 'Re-reading', 'Rework', 'Agents', 'Actions']);
 for (const name of ['Estimated Cost', 'Commits', 'vs typical', 'Tokens', 'Re-reading', 'Rework', 'Agents']) {
  expect(within(head).getByText(name).closest('th')!.getAttribute('title')).toBeTruthy();
 }
 expect(within(head).getByText('Estimated Cost').closest('th')!.getAttribute('title')).toBe('What this would cost at pay-as-you-go prices. Not your bill.');
 const row = within(screen.getByRole('table')).getAllByRole('row')[1]!;
 expect(cells(row).slice(4, 8)).toEqual(['1.2M in · 84K out · 31M cache', '81%', '13%', 'Claude Code']);
});

it('names every agent that worked on a task in the Agents column, and a dash when none is recorded', () => {
 table([item({ providers: ['claude-code', 'codex', 'muse'] }), item({ id: 'v', title: 'Add export', providers: [] })], { columns: ['Agents'] });
 const rows = within(screen.getByRole('table')).getAllByRole('row');
 expect(cells(rows[0]!)).toEqual(['Task', 'Estimated Cost', 'Agents', 'Actions']);
 expect(cells(rows[1]!)[2]).toBe('Claude Code, Codex, Muse Code');
 expect(cells(rows[2]!)[2]).toBe('—');
});

it('says whether Catalyst or the developer named each task', () => {
 expect(provenanceLabel({ provenance: 'provisional', title_source: 'model' })).toBe('Automatic');
 // Named before sources were recorded: still OpenBox's name.
 expect(provenanceLabel({ provenance: 'provisional' })).toBe('Automatic');
 // A rename (or a task the developer created) clears the source and marks it the developer's.
 expect(provenanceLabel({ provenance: 'developer' })).toBe('Named by you');
 // Re-linked or re-typed by the developer, but the name is still OpenBox's.
 expect(provenanceLabel({ provenance: 'developer', title_source: 'prompt' })).toBe('Automatic');
 table([item(), item({ id: 'v', title: 'Invoice export', provenance: 'developer' })]);
 const rows = within(screen.getByRole('table')).getAllByRole('row');
 expect(within(rows[1]!).getByText('Bug fix · Automatic')).toBeTruthy();
 expect(within(rows[2]!).getByText('Bug fix · Named by you')).toBeTruthy();
});

it('shows who named a task among its badges', () => {
 const { rerender } = render(<TaskBadges item={item()}/>);
 expect(screen.getByText('Automatic')).toBeTruthy();
 rerender(<TaskBadges item={item({ provenance: 'developer' })}/>);
 expect(screen.getByText('Named by you')).toBeTruthy();
});

it('gives the Commits column’s width to the task name in a narrow window', () => {
 table([item()]);
 const head = within(screen.getByRole('table')).getByText('Commits').closest('th')!;
 expect(head.className.split(/\s+/)).toContain('@max-window-narrow:hidden');
 expect(screen.getAllByRole('row')[1]!.querySelectorAll('td')[2]!.className.split(/\s+/)).toContain('@max-window-narrow:hidden');
});

it('marks the task name as the developer’s own words', () => {
 table([item()]);
 expect(screen.getByText('Fix session timeline reads').closest('[data-user-content]')).not.toBeNull();
});

it('opens a task’s receipt from its row, by a click or Return', () => {
 const h = table([item()]);
 const row = screen.getAllByRole('row')[1]!;
 fireEvent.click(row);
 fireEvent.keyDown(row, { key: 'Enter' });
 expect(h.onOpen.mock.calls).toEqual([['w'], ['w']]);
});

it('holds Open details, the statuses the CLI accepts and Rename in each row’s menu', async () => {
 const h = table([item()]);
 fireEvent.pointerDown(screen.getByRole('button', { name: 'Task actions' }), { button: 0, pointerType: 'mouse' });
 const menu = await screen.findByRole('menu');
 expect(within(menu).getAllByRole('menuitem').map(i => i.textContent)).toEqual(['Open details↩', 'Mark in progress', 'Mark abandoned', 'Reopen', 'Rename…']);
 fireEvent.click(within(menu).getByRole('menuitem', { name: 'Reopen' }));
 expect(h.onStatus).toHaveBeenCalledWith(expect.objectContaining({ id: 'w' }), 'reopened');
 expect(h.onOpen).not.toHaveBeenCalled();
});

it('pages ten tasks at a time', () => {
 table(Array.from({ length: 12 }, (_, n) => item({ id: `t${n}`, title: `Task ${n}` })));
 expect(within(screen.getByRole('table')).getAllByRole('row')).toHaveLength(11);
 expect(screen.getByRole('navigation', { name: 'Pages' })).toBeTruthy();
});

it('says why the table is empty', () => {
 table([]);
 expect(screen.getByText('No tasks in this period')).toBeTruthy();
});

it('renames a task to a name the CLI accepts, and keeps the dialog open on a failure', async () => {
 const rename = vi.fn<(title: string) => Promise<void>>().mockRejectedValueOnce(new Error('Usage records changed while you chose.')).mockResolvedValue(undefined);
 const close = vi.fn();
 render(<RenameTask title="Invoice export" onRename={rename} onClose={close}/>);
 const field = screen.getByRole('textbox', { name: 'Task name' });
 const save = screen.getByRole('button', { name: 'Rename' }) as HTMLButtonElement;
 fireEvent.change(field, { target: { value: '   ' } });
 expect(save.disabled).toBe(true);
 fireEvent.change(field, { target: { value: ' Invoice export v2 ' } });
 fireEvent.click(save);
 expect(await screen.findByText('Usage records changed while you chose.')).toBeTruthy();
 expect(close).not.toHaveBeenCalled();
 fireEvent.click(save);
 await waitFor(() => expect(close).toHaveBeenCalled());
 expect(rename).toHaveBeenLastCalledWith('Invoice export v2');
});

it('reads commits again when the screen refreshes, even for the same tasks', async () => {
 const asked: string[] = [];
 const { runCli } = checkedBridge({ run: async (args, _input, line) => {
  asked.push(args[3]!);
  line(JSON.stringify({ schema_version: 1, finops_version: 1, kind: 'outcome', data: { version: 1, epoch: 1, revision: 1, sequence: 1, work_item_id: args[3], commits: [], linked: 0, totals: { lines_added: 0, lines_removed: 0 }, note: '', scan_limit: 2000, bound_reached: false, checkouts: [], unavailable_checkouts: [], sessions_without_checkout: [], detail_expired: false } }));
  return { code: 0, stderr: '' };
 } });
 const { result, rerender } = renderHook(({ refresh }) => useOutcomes(runCli, ['a', 'b'], refresh), { initialProps: { refresh: 1 } });
 await waitFor(() => expect(Object.keys(result.current).sort()).toEqual(['a', 'b']));
 rerender({ refresh: 1 });
 rerender({ refresh: 2 });
 await waitFor(() => expect(asked).toHaveLength(4));
});
