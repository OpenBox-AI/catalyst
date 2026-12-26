// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/react';
import type { FinopsSummary, Totals } from '../cli/finops-types';
import { CostBreakdown, costGroups } from './FinopsCharts';

afterEach(cleanup);
const B = 1_000_000_000;
const totals = (nanos: number): Totals => ({ units: 1, tokens: { input: 1, output: 1, cache_read: 0, cache_write: 0, reasoning: null, total: 2 }, unknown_units: 0, priced_units: 1, unpriced_units: 0, estimated_usd_nanos: nanos, reported: {} });
const groups = (entries: [string, number][]) => entries.map(([key, nanos]) => ({ key, totals: totals(nanos) }));
const summary = (entries: [string, number][]): Pick<FinopsSummary, 'groups' | 'projects'> => ({ groups: groups(entries), projects: { 'proj-1': 'example-workspace', 'proj-2': 'docs' } });
const sum = (rows: [string, number][]) => rows.reduce((n, [, v]) => n + v, 0);

it('names each group in words, largest first, and adds up to every group the CLI counted', () => {
 const byType = costGroups(summary([['feature', 3 * B], ['bugfix', 5 * B], ['unknown', 1 * B], ['other', 1 * B], ['', 0.5 * B]]), 'work_type');
 expect(byType).toEqual([['Bug fix', 5 * B], ['Feature', 3 * B], ['General', 2 * B], ['Uncategorized', 0.5 * B]]);
 expect(sum(byType)).toBe(10.5 * B);
 expect(costGroups(summary([['proj-1', 4 * B], ['proj-2', 1 * B]]), 'project')).toEqual([['example-workspace', 4 * B], ['docs', 1 * B]]);
 expect(costGroups(summary([['codex', 1 * B], ['claude-code', 2 * B]]), 'provider')).toEqual([['Claude Code', 2 * B], ['Codex', 1 * B]]);
 expect(costGroups(summary([['claude-opus-4', 2 * B], ['', 1 * B]]), 'model')).toEqual([['claude-opus-4', 2 * B], ['Unknown', 1 * B]]);
 const byActivity = costGroups(summary([['implement', 4 * B], ['mixed', 1 * B], ['aggregated', 1 * B], ['unknown', 1 * B], ['rework', 2 * B]]), 'activity');
 expect(byActivity).toEqual([['Building', 4 * B], ['Unlabeled', 3 * B], ['Reworking', 2 * B]]);
});

it('draws a row per group with its bar and its cost as text, and a title with the share and the task count', () => {
 render(<CostBreakdown rows={[['Bug fix', 6 * B], ['Feature', 2 * B]]} count={name => (name === 'Bug fix' ? 3 : undefined)}/>);
 const list = screen.getByRole('list', { name: 'Cost breakdown' });
 const rows = within(list).getAllByRole('listitem');
 expect(rows.map(row => row.textContent)).toEqual(['Bug fix$6.00', 'Feature$2.00']);
 expect(rows[0]!.getAttribute('title')).toBe('Bug fix · $6.00 · 75% of the period · 3 tasks');
 expect(rows[1]!.getAttribute('title')).toBe('Feature · $2.00 · 25% of the period');
 // The largest group fills the track; the rest are scaled to it.
 expect((rows[0]!.querySelector('[aria-hidden="true"] > span') as HTMLElement).style.width).toBe('max(2px, 100%)');
 expect((rows[1]!.querySelector('[aria-hidden="true"] > span') as HTMLElement).style.width).toMatch(/^max\(2px, 33\.33/);
});

it('shows at most eight rows, with the rest as Other', () => {
 const rows: [string, number][] = Array.from({ length: 10 }, (_, n) => [`Project ${n}`, (20 - n) * B]);
 render(<CostBreakdown rows={rows} count={() => 1}/>);
 const list = screen.getByRole('list', { name: 'Cost breakdown' });
 expect(within(list).queryByText('Project 8')).toBeNull();
 expect(within(list).getByText('Other')).toBeTruthy();
 expect(within(list).getByText('$23.00')).toBeTruthy();
});

it('says so when there is nothing to break down', () => {
 render(<CostBreakdown rows={[]} count={() => undefined} empty="No usage recorded yet."/>);
 expect(screen.getByText('No usage recorded yet.')).toBeTruthy();
 expect(screen.queryByRole('list')).toBeNull();
});
