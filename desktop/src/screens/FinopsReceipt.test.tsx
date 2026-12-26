// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { readFileSync } from 'node:fs';
import FinopsReceipt from './FinopsReceipt';
import { createBridge } from '../cli/bridge';
import { checkedBridge } from '../testing/allow-list';
import { ShellContext, type ShellApi } from '../ui/window';

const fixture = (kind: string) => JSON.parse(readFileSync(`src/cli/testdata/finops-${kind}.json`, 'utf8'));
let services: ReturnType<typeof createBridge>;
const platform = { track: vi.fn(), strings: { device: 'Mac' } };
vi.mock('../app-context', () => ({ useApp: () => ({ ...services, platform, storage: localStorage }), useDevice: () => 'Mac' }));
afterEach(cleanup);

const B = 1_000_000_000;
const tokens = { input: 2_100_000, output: 186_000, cache_read: 90_000_000, cache_write: 6_000_000, reasoning: null, total: 98_286_000 };
const totals = (nanos: number, over: Record<string, unknown> = {}) => ({ units: 40, tokens, unknown_units: 0, priced_units: 40, unpriced_units: 0, estimated_usd_nanos: nanos, estimated_cache_read_usd_nanos: 0, split_recorded_usd_nanos: nanos, split_unrecorded_units: 0, reported: {}, ...over });
const group = (key: string, nanos: number) => ({ key, totals: totals(nanos) });

function docs(over: { effort?: unknown; baseline?: unknown; rereadNanos?: number; commits?: unknown[] } = {}) {
 const items = fixture('items');
 const item = items.data.items[0];
 Object.assign(item, {
  id: 'work', title: 'Fix session timeline reads', type: 'bugfix', status: 'in_progress', sessions: 3,
  created_at: '2026-11-15T09:00:00Z', last_activity: '2026-11-17T18:00:00Z',
  whole_item_totals: totals(54_850_000_000, { estimated_cache_read_usd_nanos: over.rereadNanos ?? 44_430_000_000 }),
  effort: over.effort ?? { by_activity: [group('investigate', 12 * B), group('implement', 20 * B), group('rework', 5 * B), group('unlabelled', 17.85 * B)], labelled_usd_nanos: 37 * B, unlabelled_usd_nanos: 17.85 * B, rework_share_bp: 1351, unlabelled_share_bp: 3254, partial: false },
 });
 if (over.baseline !== null) item.baseline = over.baseline ?? { work_type: 'bugfix', median_usd_nanos: 30_470_000_000, tasks: 12 };
 const receipt = fixture('receipt');
 receipt.data.summary.uncertain.units = 520;
 receipt.data.units = [{ ...receipt.data.units[0], estimate: { currency: 'USD', nanos: 4000, source: 'https://www.llm-prices.com/historical-v1.json', rate_version: 'llm-prices-20261117-25b6fec1897d' } }];
 const commits = over.commits ?? [
  { sha: 'a'.repeat(40), subject: 'fix(readindex): scope timeline reads to one session', author_time: '2026-11-17T10:00:00Z', lines_added: 400, lines_removed: 80, checkout: '/work/repo' },
  { sha: 'b'.repeat(40), subject: 'test(readindex): cover a store above the caps', author_time: '2026-11-16T10:00:00Z', lines_added: 12, lines_removed: 8, checkout: '/work/repo' },
 ];
 const outcome = { schema_version: 1, finops_version: 1, kind: 'outcome', data: { version: 1, epoch: 1, revision: 1, sequence: 1, work_item_id: 'work', commits, linked: commits.length, totals: { lines_added: 412, lines_removed: 88 }, note: 'Only commits made in a governed session carry the Catalyst-Session trailer; unstamped commits are not counted.', scan_limit: 2000, bound_reached: false, checkouts: [{ path: '/work/repo', scanned: 40, bound_reached: false }], unavailable_checkouts: [], sessions_without_checkout: [{ provider: 'codex', session_id: 'native' }], detail_expired: false } };
 return { items, receipt, outcome } as Record<string, unknown>;
}

function setup(d = docs(), props: Partial<Parameters<typeof FinopsReceipt>[0]> = {}, over: Partial<ShellApi> = {}) {
 platform.track.mockClear();
 const calls: { kind: string; args: string[]; input: Record<string, unknown> }[] = [];
 services = checkedBridge({ run: async (args, input, line) => {
  const kind = args[1]!; calls.push({ kind, args, input: JSON.parse(input ?? '{}') });
  line(JSON.stringify(d[kind])); return { code: 0, stderr: '' };
 } });
 const back = vi.fn();
 const openSession = vi.fn();
 const shell: ShellApi = { section: 'finops', navigate: vi.fn(), openSession, openSettings: vi.fn(), openRule: vi.fn(), sidebarHidden: false, toggleSidebar: vi.fn(), guardLeave: vi.fn(), ...over };
 render(<ShellContext.Provider value={shell}><FinopsReceipt workItemId="work" query={{ snapshot_sequence: 4 }} onBack={back} {...props}/></ShellContext.Provider>);
 return { calls, back, openSession };
}
const answer = (name: string) => within(screen.getByRole('region', { name }));
/** An answer card, once the task has loaded. */
const answer2 = (name: string) => ({ findByText: async (text: string) => within(await screen.findByRole('region', { name })).findByText(text) });

it('leads with what the task cost, produced, how efficient it was and how it compares', async () => {
 setup();
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect(platform.track).toHaveBeenCalledExactlyOnceWith('finops_receipt_opened');
 expect(screen.getByText('Bug fix')).toBeTruthy();
 expect(screen.getByText('In progress')).toBeTruthy();
 expect(answer('What it cost').getByText('$54.85')).toBeTruthy();
 expect(answer('What it cost').getByText(/^3 chats · /)).toBeTruthy();
 expect(answer('What it cost').getByText('2.1M in · 186K out · 96M cache')).toBeTruthy();
 expect(await answer('What it produced').findByText('2 commits')).toBeTruthy();
 // The line counts are coloured spans inside one line, so the line is matched by its whole text.
 const lines = answer('What it produced').getByText((_, el) => el?.tagName === 'P' && el.textContent === '+412 −88 lines');
 expect(lines.querySelector('.text-badge-success-fg')?.textContent).toBe('+412');
 expect(lines.querySelector('.text-badge-error-fg')?.textContent).toBe('−88');
 expect(answer('How efficient').getByText('$44.43 · 81%')).toBeTruthy();
 expect(answer('How efficient').getByText('$5.00 · 14%')).toBeTruthy();
 expect(answer('How efficient').getByText("Rework is a share of labeled cost. 33% of this task’s cost has no label.")).toBeTruthy();
 // 1.8× is above typical but within twice it: the figure keeps the text colour.
 expect(answer('Compared with your typical').getByText('1.8×').className).not.toMatch(/badge-(success|warning|error)-fg/);
 expect(answer('Compared with your typical').getByText('your typical bug fix: $30.47 (the median of 12 similar tasks)')).toBeTruthy();
});

it('lays the four answers in one row once the page is wide enough for four readable cards', async () => {
 setup();
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 const grid = screen.getByRole('region', { name: 'What it cost' }).parentElement!;
 const names = ['What it cost', 'What it produced', 'How efficient', 'Compared with your typical'];
 expect(names.every(name => screen.getByRole('region', { name }).parentElement === grid)).toBe(true);
 // @4xl is 896px: four 212px cards. @5xl (1024px) is wider than the page's content at a 1280px window.
 expect(grid.className.split(/\s+/)).toEqual(expect.arrayContaining(['grid', '@lg:grid-cols-2', '@4xl:grid-cols-4']));
});

it('gives the re-reading tip when re-reading is over half the cost, and no tip otherwise', async () => {
 setup();
 expect(await screen.findByText('Start a new chat when you switch tasks.')).toBeTruthy();
 cleanup();
 setup(docs({ rereadNanos: 10 * B }));
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect(screen.queryByText('Start a new chat when you switch tasks.')).toBeNull();
 expect(screen.queryByText(/redoing work/)).toBeNull();
});

it('says when there is not enough history to compare', async () => {
 setup(docs({ baseline: null }));
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect(answer('Compared with your typical').getByText('Not enough history yet')).toBeTruthy();
});

it('colours the comparison by how far the cost is from typical: within it green, over twice amber', async () => {
 setup(docs({ baseline: { work_type: 'bugfix', median_usd_nanos: 10 * B, tasks: 12 } }));
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect((await answer('Compared with your typical').findByText('5.5×')).className).toContain('text-badge-warning-fg');
 cleanup();
 setup(docs({ baseline: { work_type: 'bugfix', median_usd_nanos: 60 * B, tasks: 12 } }));
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect((await answer('Compared with your typical').findByText('0.9×')).className).toContain('text-badge-success-fg');
});

it('colours each commit\'s added lines green and removed lines red', async () => {
 setup();
 const table = await screen.findByRole('table', { name: 'Commits credited to this task' });
 const lines = within(table).getAllByRole('row')[1]!.querySelectorAll('td')[3]!;
 expect(lines.textContent).toBe('+400 −80');
 expect(lines.querySelector('.text-badge-success-fg')?.textContent).toBe('+400');
 expect(lines.querySelector('.text-badge-error-fg')?.textContent).toBe('−80');
});

it('shows where the effort went, with an unlabelled part, summing to the priced cost', async () => {
 setup();
 const bar = await screen.findByRole('list', { name: 'Where the effort went' });
 const legend = within(bar).getAllByRole('listitem').map(li => li.textContent);
 expect(legend).toEqual(['Investigating$12.0022%', 'Building$20.0036%', 'Reworking$5.009%', 'Unlabeled$17.8533%']);
 // Each activity keeps one data colour in the bar and its legend swatch; none is a verdict colour.
 const colours = (els: Element[]) => els.map(el => [...el.classList].find(c => c.startsWith('bg-activity-')));
 const expected = ['bg-activity-investigate', 'bg-activity-implement', 'bg-activity-rework', 'bg-activity-unlabelled'];
 expect(colours(within(bar).getAllByRole('listitem').map(li => li.querySelector('[aria-hidden="true"]')!))).toEqual(expected);
 expect(colours([...document.querySelectorAll('[data-slot="effort-bar"] > *')])).toEqual(expected);
 expect(document.body.innerHTML).not.toMatch(/verdict-/);
});

it('lists linked commits with an honest coverage note and sessions it could not check', async () => {
 setup();
 const table = await screen.findByRole('table', { name: 'Commits credited to this task' });
 const rows = within(table).getAllByRole('row').slice(1).map(r => r.textContent);
 expect(rows[0]).toContain('aaaaaaa');
 expect(rows[0]).toContain('fix(readindex): scope timeline reads to one session');
 expect(rows[0]).toContain('+400 −80');
 expect(screen.getByRole('heading', { name: 'Commits' })).toBeTruthy();
 // The card explains nothing the table already shows: the CLI's note is not a subtitle.
 expect(screen.queryByText(/unstamped commits are not counted/)).toBeNull();
 expect(screen.getByText('Commits weren’t checked for 1 chat with no recorded checkout.')).toBeTruthy();
});

it('shows no Commits card for a task with no linked commits', async () => {
 setup(docs({ commits: [] }));
 expect(await screen.findByText('No linked commits')).toBeTruthy();
 expect(screen.queryByRole('table', { name: 'Commits credited to this task' })).toBeNull();
});

it('as a Costs panel, heads it "Task" with the name, its work type and sessions, its actions and Close, then Open session and Open timeline', async () => {
 const d = docs();
 const ref = `sref1_${'c'.repeat(64)}`;
 (d.receipt as { data: { units: Record<string, unknown>[] } }).data.units[0]!.session_ref = ref;
 const { back, openSession: open } = setup(d, { panel: true });
 const panel = await screen.findByRole('region', { name: 'Task' });
 expect(panel.getAttribute('data-finops-private')).toBe('true');
 expect(within(panel).getByText('Task')).toBeTruthy();
 expect(await within(panel).findByRole('heading', { name: 'Fix session timeline reads' })).toBeTruthy();
 expect(within(panel).getByText('Bug fix · 3 chats')).toBeTruthy();
 fireEvent.click(await within(panel).findByRole('button', { name: 'Open chat' }));
 expect(open).toHaveBeenLastCalledWith(ref);
 fireEvent.click(within(panel).getByRole('button', { name: 'Open timeline' }));
 expect(open).toHaveBeenLastCalledWith(ref, 'timeline');
 fireEvent.pointerDown(within(panel).getByRole('button', { name: 'Task actions' }), { button: 0, pointerType: 'mouse' });
 const menu = await screen.findByRole('menu');
 expect(within(menu).getAllByRole('menuitem').map(i => i.textContent)).toEqual(['Mark completed', 'Mark abandoned', 'Rename…']);
 fireEvent.keyDown(menu, { key: 'Escape' });
 fireEvent.click(within(panel).getByRole('button', { name: 'Close' }));
 expect(back).toHaveBeenCalled();
 expect(screen.queryByRole('banner')).toBeNull();
});

it('names the agents that worked on the task', async () => {
 const d = docs();
 Object.assign((d.items as { data: { items: Record<string, unknown>[] } }).data.items[0]!, { providers: ['claude-code', 'codex'] });
 setup(d);
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect(answer('What it cost').getByText('Agents: Claude Code, Codex')).toBeTruthy();
});

it('renames the task from its panel, then reads "Named by you", and tells the list it changed', async () => {
 const d = docs();
 Object.assign((d.items as { data: { items: Record<string, unknown>[] } }).data.items[0]!, { provenance: 'provisional', title_source: 'model' });
 d.status = fixture('status');
 d.mutate = { schema_version: 1, finops_version: 1, kind: 'mutate', data: { epoch: 1, revision: 2, work_item_id: 'work', duplicate: false } };
 const changed = vi.fn();
 const { calls } = setup(d, { panel: true, onChanged: changed });
 expect(await screen.findByText('Automatic')).toBeTruthy();
 expect(screen.queryByText('Named by you')).toBeNull();
 fireEvent.pointerDown(await screen.findByRole('button', { name: 'Task actions' }), { button: 0, pointerType: 'mouse' });
 fireEvent.click(within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Rename…' }));
 fireEvent.change(screen.getByRole('textbox', { name: 'Task name' }), { target: { value: 'Scope timeline reads' } });
 fireEvent.click(screen.getByRole('button', { name: 'Rename' }));
 await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
 expect(within(screen.getByRole('region', { name: 'Task' })).getByRole('heading', { name: 'Scope timeline reads' })).toBeTruthy();
 expect(calls.find(c => c.kind === 'mutate')?.input).toMatchObject({ action: 'update', work_item_id: 'work', title: 'Scope timeline reads' });
 expect(screen.getByText('Named by you')).toBeTruthy();
 expect(screen.queryByText('Automatic')).toBeNull();
 expect(changed).toHaveBeenCalled();
});

it('states the price source once and shows no per-call records, call counts, prices or exports', async () => {
 setup();
 // The price source sits under what it cost, once; what was left out has its own line.
 expect(await answer2('What it cost').findByText('Estimated with public prices from Nov 17. Not your bill.')).toBeTruthy();
 expect(screen.getAllByText(/Estimated with public prices/)).toHaveLength(1);
 expect(screen.getByText('520 duplicate records are not counted.')).toBeTruthy();
 const text = document.body.textContent ?? '';
 expect(text).not.toMatch(/model call|Audit records|Measured units|re-read context|Prompt details unavailable|Technical details/i);
 const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
 for (let node = walker.nextNode(); node; node = walker.nextNode()) expect(node.textContent).not.toMatch(/\$\d+\.\d{3,}/);
 expect(screen.queryByRole('button', { name: /export/i })).toBeNull();
 expect(screen.queryByRole('checkbox')).toBeNull();
});

it('asks only for one receipt record, for the price list date', async () => {
 const { calls } = setup();
 await screen.findByText(/Estimated with public prices/);
 const receipt = calls.find(c => c.kind === 'receipt');
 expect(receipt?.input).toMatchObject({ work_item_id: 'work', snapshot_sequence: 4 });
 expect(Number(receipt?.input.limit)).toBeLessThanOrEqual(20);
 expect(calls.find(c => c.kind === 'items')?.input).toMatchObject({ work_item_id: 'work' });
 expect(calls.find(c => c.kind === 'outcome')?.args).toEqual(['finops', 'outcome', '--work-item', 'work']);
});

it('in a session, goes back to its tasks and opens its timeline', async () => {
 const timeline = vi.fn();
 const { back } = setup(docs(), { sessionRef: `sref1_${'a'.repeat(64)}`, onOpenTimeline: timeline });
 fireEvent.click(await screen.findByRole('button', { name: 'Open timeline' }));
 expect(timeline).toHaveBeenCalled();
 fireEvent.click(screen.getByRole('button', { name: 'Tasks' }));
 expect(back).toHaveBeenCalled();
 expect(screen.queryByRole('banner')).toBeNull();
});

it('keeps a saved status when the outcome then fails to load, and drops the stale suggestion', async () => {
 const d = docs();
 (d.outcome as { data: Record<string, unknown> }).data.suggestion = { kind: 'idle', since: '2026-11-05T09:00:00Z' };
 d.status = fixture('status');
 d.mutate = { schema_version: 1, finops_version: 1, kind: 'mutate', data: { epoch: 1, revision: 2, work_item_id: 'work', duplicate: false } };
 const { calls } = setup(d);
 fireEvent.click(await screen.findByRole('button', { name: 'Mark completed' }));
 d.outcome = { schema_version: 1, event: 'error', code: 'store_unavailable', message: 'git timed out' };
 expect(await screen.findByText('Completed')).toBeTruthy();
 expect(calls.find(c => c.kind === 'mutate')?.input).toMatchObject({ action: 'update', work_item_id: 'work', status: 'completed' });
 expect(screen.queryByText(/Idle since/)).toBeNull();
 expect(screen.queryByRole('alert')).toBeNull();
});

it('says when a base branch names no commit', async () => {
 const d = docs();
 (d.outcome as { data: { checkouts: Record<string, unknown>[] } }).data.checkouts[0]!.missing_bases = ['origin/gone'];
 setup(d);
 expect(await screen.findByText(/Catalyst can’t find your main branch \(origin\/gone\)/)).toBeTruthy();
});

it('asks what the whole team spent under a priced receipt, without uploading or calling anything more', async () => {
 localStorage.clear();
 const { calls } = setup(docs(), {}, { teamSuggestions: true });
 const card = await screen.findByRole('region', { name: 'How much did the whole team spend?' });
 expect(card.textContent).toContain('Compare reported usage across agents and projects.');
 const before = calls.length;
 fireEvent.click(within(card).getByRole('button', { name: 'Explore team costs' }));
 fireEvent.click(within(screen.getByRole('dialog', { name: 'Upgrade to the Team plan' })).getByRole('button', { name: 'Stay on Personal' }));
 fireEvent.click(within(card).getByRole('button', { name: 'Dismiss' }));
 expect(screen.queryByRole('region', { name: 'How much did the whole team spend?' })).toBeNull();
 expect(calls.length).toBe(before);
});

it('shows no team suggestion where the window does not allow one', async () => {
 setup();
 await screen.findByRole('heading', { name: 'Fix session timeline reads' });
 expect(screen.queryByRole('region', { name: 'How much did the whole team spend?' })).toBeNull();
});
