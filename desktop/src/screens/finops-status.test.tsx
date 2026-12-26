// @vitest-environment jsdom
import { readFileSync } from 'node:fs';
import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { checkedBridge } from '../testing/allow-list';
import { isFinops, type ItemSummary, type StatusSuggestion, type Totals } from '../cli/finops-types';
import { TaskBadges } from './FinopsTaskRow';
import { renameTask, setTaskStatus, statusChoices, suggestionView, titleProblem } from './finops-status';

afterEach(cleanup);
// Paths are from the desktop root, where vitest runs: jsdom gives import.meta.url no file scheme.
const fixture = (kind: string) => JSON.parse(readFileSync(`src/cli/testdata/finops-${kind}.json`, 'utf8')) as { data: Record<string, unknown> };
const empty: Totals = { units: 0, tokens: { input: 0, output: 0, cache_read: 0, cache_write: 0, reasoning: null, total: 0 }, unknown_units: 0, priced_units: 0, unpriced_units: 0, estimated_usd_nanos: 0, reported: {} };
const item = (over: Partial<ItemSummary> = {}): ItemSummary => ({ id: 'w', project: 'p', title: 'Fix timeline reads', type: 'bugfix', status: 'in_progress', provenance: 'provisional', revision: 1, created_at: '2026-11-01T00:00:00Z', updated_at: '2026-11-01T00:00:00Z', partial: false, sessions: 1, providers: ['claude-code'], totals: empty, whole_item_totals: empty, analysis: empty, ...over });
const suggested = (s: StatusSuggestion) => ({ linked: 1, totals: { lines_added: 1, lines_removed: 0 }, suggestion: s });

/** A CLI that answers status and mutate, recording each request it was sent. */
function cli(mutate: () => unknown = () => ({ schema_version: 1, finops_version: 1, kind: 'mutate', data: { epoch: 3, revision: 10, work_item_id: 'w', duplicate: false } })) {
 const status = fixture('status');
 status.data = { ...status.data, epoch: 3, revision: 9 };
 const run = vi.fn(async (args: string[], _input: string | undefined, line: (s: string) => void) => {
  line(JSON.stringify(args[1] === 'status' ? status : mutate()));
  return { code: 0, stderr: '' };
 });
 return { run, ...checkedBridge({ run }) };
}

it('sends a status-only update at the store’s current revision', async () => {
 const { run, runCli } = cli();
 await setTaskStatus(runCli, 'w', 'completed');
 expect(run.mock.calls.map(c => c[0][1])).toEqual(['status', 'mutate']);
 const sent = JSON.parse(run.mock.calls[1]![1]!) as Record<string, unknown>;
 expect(typeof sent.operation_id).toBe('string');
 expect({ ...sent, operation_id: 'x' }).toStrictEqual({ operation_id: 'x', epoch: 3, expected_revision: 9, action: 'update', work_item_id: 'w', status: 'completed' });
});

it('renames a task with a title-only update, trimmed', async () => {
 const { run, runCli } = cli();
 await renameTask(runCli, 'w', '  Invoice export v2 ');
 const sent = JSON.parse(run.mock.calls[1]![1]!) as Record<string, unknown>;
 expect({ ...sent, operation_id: 'x' }).toStrictEqual({ operation_id: 'x', epoch: 3, expected_revision: 9, action: 'update', work_item_id: 'w', title: 'Invoice export v2' });
});

it('accepts only a name the CLI accepts: not empty, one line, at most 240 bytes', () => {
 expect(titleProblem('Invoice export')).toBeNull();
 expect(titleProblem('   ')).toBe('Enter a name.');
 expect(titleProblem('a\nb')).toBe('Use one line.');
 expect(titleProblem('é'.repeat(121))).toBe('Use a shorter name.');
 expect(titleProblem('é'.repeat(120))).toBeNull();
});

it('offers every other status, and Reopen only for a finished task', () => {
 expect(statusChoices('in_progress')).toEqual(['completed', 'abandoned']);
 expect(statusChoices('completed')).toEqual(['in_progress', 'abandoned', 'reopened']);
 expect(statusChoices('abandoned')).toEqual(['in_progress', 'completed', 'reopened']);
 expect(statusChoices('reopened')).toEqual(['in_progress', 'completed', 'abandoned']);
});

it('explains a conflict instead of retrying with another revision', async () => {
 const { run, runCli } = cli(() => ({ schema_version: 1, event: 'error', code: 'revision_conflict', message: 'Reload current state.' }));
 await expect(setTaskStatus(runCli, 'w', 'completed')).rejects.toMatchObject({ code: 'revision_conflict', message: 'The list changed while you were choosing, so we’ve refreshed it. Try again.' });
 expect(run.mock.calls.filter(c => c[0][1] === 'mutate')).toHaveLength(1);
});

it('says what each suggestion proposes, the proposed status first', () => {
 const since = '2026-11-10T09:00:00Z';
 expect(suggestionView({ kind: 'ready_to_close', since, bases: ['origin/main'] }, 'in_progress')).toEqual({ text: 'Ready to close · on origin/main', tone: 'ok', actions: [{ label: 'Mark completed', status: 'completed' }, { label: 'Keep open', status: 'in_progress' }] });
 expect(suggestionView({ kind: 'idle_unmerged', since, unmerged: 3 }, 'in_progress')).toEqual({ text: 'Idle · 3 commits not merged yet', tone: 'warn', actions: [{ label: 'Abandon', status: 'abandoned' }, { label: 'Keep open', status: 'in_progress' }] });
 expect(suggestionView({ kind: 'idle', since }, 'reopened').actions.map(a => a.label)).toEqual(['Mark completed', 'Abandon', 'Keep open']);
 expect(suggestionView({ kind: 'idle', since }, 'reopened').text).toBe('Idle since Nov 10');
 expect(suggestionView({ kind: 'active_again', since }, 'abandoned')).toEqual({ text: 'Active again since Nov 10', tone: 'brand', actions: [{ label: 'Reopen', status: 'reopened' }, { label: 'Ignore', status: 'abandoned' }] });
});

it('accepts an outcome carrying landing and a suggestion, and rejects an unknown kind', () => {
 const doc = fixture('outcome');
 doc.data = { ...doc.data, checkouts: [{ path: '/repo', scanned: 1, bound_reached: false, bases: ['origin/main'] }], suggestion: { kind: 'idle', since: '2026-11-10T09:00:00Z' } };
 expect(isFinops(doc)).toBe(true);
 doc.data = { ...doc.data, suggestion: { kind: 'done', since: '2026-11-10T09:00:00Z' } };
 expect(isFinops(doc)).toBe(false);
});

it('changes the status from the menu', async () => {
 const chosen: string[] = [];
 render(<TaskBadges item={item()} onStatus={async s => { chosen.push(s); }}/>);
 const trigger = screen.getByRole('button', { name: 'Change status of Fix timeline reads' });
 fireEvent.pointerDown(trigger, { button: 0, pointerType: 'mouse' });
 const menu = await screen.findByRole('menu');
 expect(within(menu).getAllByRole('menuitem').map(i => i.textContent)).toEqual(['Mark completed', 'Mark abandoned']);
 fireEvent.click(within(menu).getByRole('menuitem', { name: 'Mark completed' }));
 await waitFor(() => expect(chosen).toEqual(['completed']));
});

it('offers a suggestion’s statuses and applies only the one chosen', async () => {
 const chosen: string[] = [];
 render(<TaskBadges item={item()} outcome={suggested({ kind: 'idle_unmerged', since: '2026-11-10T09:00:00Z', unmerged: 2 })} onStatus={async s => { chosen.push(s); }}/>);
 const row = screen.getByLabelText('Suggestion for Fix timeline reads');
 expect(within(row).getByText('Idle · 2 commits not merged yet')).toBeTruthy();
 expect(within(row).getAllByRole('button').map(b => b.textContent)).toEqual(['Abandon', 'Keep open']);
 fireEvent.click(within(row).getByRole('button', { name: 'Keep open' }));
 await waitFor(() => expect(chosen).toEqual(['in_progress']));
});

it('shows no controls and no suggestion where status cannot be changed, or without one', () => {
 const { rerender } = render(<TaskBadges item={item()} outcome={suggested({ kind: 'idle', since: '2026-11-10T09:00:00Z' })}/>);
 expect(screen.queryByRole('button')).toBeNull();
 rerender(<TaskBadges item={item()} outcome="failed" onStatus={async () => {}}/>);
 expect(screen.queryByLabelText('Suggestion for Fix timeline reads')).toBeNull();
 rerender(<TaskBadges item={item()} outcome={{ linked: 0, totals: { lines_added: 0, lines_removed: 0 } }} onStatus={async () => {}}/>);
 expect(screen.queryByLabelText('Suggestion for Fix timeline reads')).toBeNull();
});

it('disables the controls while a change runs and shows a failure', async () => {
 let fail: (e: Error) => void = () => {};
 render(<TaskBadges item={item()} outcome={suggested({ kind: 'idle', since: '2026-11-10T09:00:00Z' })} onStatus={() => new Promise((_, reject) => { fail = reject; })}/>);
 fireEvent.click(screen.getByRole('button', { name: 'Mark completed' }));
 await waitFor(() => expect((screen.getByRole('button', { name: 'Abandon' }) as HTMLButtonElement).disabled).toBe(true));
 fail(new Error('This task changed while you chose. Try again.'));
 expect(await screen.findByText('This task changed while you chose. Try again.')).toBeTruthy();
 expect((screen.getByRole('button', { name: 'Abandon' }) as HTMLButtonElement).disabled).toBe(false);
});

it('keeps a reopened task reopened', () => {
 const keep = suggestionView({ kind: 'idle', since: '2026-11-10T09:00:00Z' }, 'reopened').actions.find(a => a.label === 'Keep open');
 expect(keep?.status).toBe('reopened');
});
