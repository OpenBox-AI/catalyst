// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import type { FinopsSummary, Totals } from '../cli/finops-types';
import { EffortBar, RankedBars, costGroups, effortParts } from './FinopsCharts';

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

it('folds the activities that have no single label into one part for the effort bar', () => {
 expect(effortParts(groups([['implement', 4 * B], ['mixed', 1 * B], ['aggregated', 1 * B], ['', 1 * B], ['test', 0]]))).toEqual([['implement', 4 * B], ['unlabelled', 3 * B]]);
});

it('draws ranked bars with each value as text, and a tooltip with the share and the task count', () => {
 render(<RankedBars title="Cost by Work Type" rows={[['Bug fix', 6 * B], ['Feature', 2 * B]]} count={name => (name === 'Bug fix' ? 3 : undefined)}/>);
 const chart = screen.getByRole('figure', { name: 'Cost by Work Type' });
 expect(within(chart).getByText('$6.00')).toBeTruthy();
 expect(within(chart).getByText('$2.00')).toBeTruthy();
 fireEvent.mouseEnter(within(chart).getByText('Bug fix').parentElement!);
 expect(screen.getByRole('tooltip').textContent).toBe('Bug fix · $6.00 · 75% of the period · 3 tasks');
 fireEvent.mouseEnter(within(chart).getByText('Feature').parentElement!);
 expect(screen.getByRole('tooltip').textContent).toBe('Feature · $2.00 · 25% of the period');
});

it('shows at most eight bars, with the rest as Other', () => {
 const rows: [string, number][] = Array.from({ length: 10 }, (_, n) => [`Project ${n}`, (20 - n) * B]);
 render(<RankedBars title="Cost by Project" rows={rows} count={() => 1}/>);
 const chart = screen.getByRole('figure', { name: 'Cost by Project' });
 expect(within(chart).queryByText('Project 8')).toBeNull();
 expect(within(chart).getByText('Other')).toBeTruthy();
 expect(within(chart).getByText('$23.00')).toBeTruthy();
});

it('draws where the effort went in the activity colours, each part also as text', () => {
 render(<EffortBar parts={[['rework', 1 * B], ['implement', 3 * B], ['unlabelled', 0]]}/>);
 const chart = screen.getByRole('figure', { name: 'Where the Effort Went' });
 const legend = within(chart).getAllByRole('listitem').map(li => li.textContent);
 expect(legend).toEqual(['Building$3.0075%', 'Reworking$1.0025%']);
 expect([...chart.querySelectorAll('[aria-hidden="true"] > span')].map(el => [...el.classList].find(c => c.startsWith('bg-activity-')))).toEqual(['bg-activity-implement', 'bg-activity-rework']);
});
