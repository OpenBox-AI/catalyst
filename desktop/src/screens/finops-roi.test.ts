import { describe, expect, it } from 'vitest';
import type { Effort, Totals } from '../cli/finops-types';
import { comparison, compactCount, effortSegments, priceListDate, producedLine, rereading, rework, statusLabel, tip, tokenLine } from './finops-roi';
import { dollars } from './FinopsUsage';

const totals = (over: Partial<Totals> = {}): Totals => ({ units: 4, tokens: { input: 2_100_000, output: 186_000, cache_read: 90_000_000, cache_write: 6_000_000, reasoning: null, total: 98_286_000 }, unknown_units: 0, priced_units: 4, unpriced_units: 0, estimated_usd_nanos: 54_850_000_000, reported: {}, ...over });
const group = (key: string, nanos: number) => ({ key, totals: totals({ estimated_usd_nanos: nanos }) });

describe('money and token formats', () => {
 it('prints dollars and cents, and a floor for tiny amounts', () => {
  expect(dollars(12_400_000_000)).toBe('$12.40');
  expect(dollars(1_234_567_000_000)).toBe('$1,234.57');
  expect(dollars(4_000_000)).toBe('<$0.01');
  expect(dollars(0)).toBe('$0.00');
 });
 it('compacts token counts', () => {
  expect([999, 1_500, 22_000, 186_000, 1_200_000, 9_400_000, 96_000_000, 2_000_000].map(compactCount)).toEqual(['999', '1.5K', '22K', '186K', '1.2M', '9.4M', '96M', '2M']);
  expect(compactCount(null)).toBe('Unknown');
 });
 it('reads tokens as in, out and cache', () => {
  expect(tokenLine(totals().tokens)).toBe('2.1M in · 186K out · 96M cache');
  expect(tokenLine({ input: 310_000, output: 22_000, cache_read: null, cache_write: null, reasoning: null, total: null })).toBe('310K in · 22K out');
  expect(tokenLine({ input: null, output: null, cache_read: null, cache_write: null, reasoning: null, total: null })).toBe('');
 });
});

describe('efficiency', () => {
 it('takes the re-reading share over the cost whose split is known', () => {
  const r = rereading(totals({ estimated_cache_read_usd_nanos: 40_000_000_000, split_recorded_usd_nanos: 50_000_000_000, split_unrecorded_units: 1 }));
  expect(r).toEqual({ nanos: 40_000_000_000, bp: 8000, partial: true });
  expect(rereading(totals())).toBeUndefined();
  expect(rereading(totals({ estimated_cache_read_usd_nanos: 0, split_recorded_usd_nanos: 0, split_unrecorded_units: 4 }))).toBeUndefined();
 });
 it('takes rework as a share of labelled cost and states the unlabelled share', () => {
  const effort: Effort = { by_activity: [group('rework', 300), group('implement', 600), group('unlabelled', 150)], labelled_usd_nanos: 900, unlabelled_usd_nanos: 150, rework_share_bp: 3333, unlabelled_share_bp: 1428, partial: false };
  expect(rework(effort)).toEqual({ nanos: 300, bp: 3333, unlabelledBp: 1428 });
  expect(rework({ ...effort, rework_share_bp: undefined })).toBeUndefined();
  expect(rework(undefined)).toBeUndefined();
 });
 it('gives one tip only when a driver dominates', () => {
  const rr = (bp: number) => ({ nanos: 1, bp, partial: false });
  const rw = (bp: number, unlabelledBp = 0) => ({ nanos: 1, bp, unlabelledBp });
  expect(tip(rr(5100), rw(3000))).toBe('Start a new chat when you switch tasks.');
  expect(tip(rr(4000), rw(2600))).toBe('A lot of this went to redoing work; a clearer first prompt or plan usually helps.');
  expect(tip(rr(5000), rw(2500))).toBeUndefined();
  expect(tip(undefined, undefined)).toBeUndefined();
  // Rework measured on a sliver of labelled cost is not a driver.
  expect(tip(rr(1000), rw(9000, 6000))).toBeUndefined();
 });
});

describe('comparison', () => {
 it('compares the whole task with the typical task of its type', () => {
  expect(comparison(54_850_000_000, { work_type: 'bugfix', median_usd_nanos: 30_470_000_000, tasks: 12 })).toEqual({ ratio: '1.8×', text: '1.8× your typical bug fix', detail: 'your typical bug fix: $30.47 (the median of 12 similar tasks)' });
  expect(comparison(4_000_000_000, { work_type: 'feature', median_usd_nanos: 10_000_000_000, tasks: 5 })?.text).toBe('0.4× your typical feature');
  expect(comparison(1, undefined)).toBeUndefined();
  // A task with no priced cost has nothing to compare; a partly priced one says so.
  expect(comparison(0, { work_type: 'feature', median_usd_nanos: 10, tasks: 5 }, { priced: false, partial: false })).toBeUndefined();
  expect(comparison(20, { work_type: 'feature', median_usd_nanos: 10, tasks: 5 }, { priced: true, partial: true })?.text).toBe('2× your typical feature · priced so far');
  const typical = (work_type: string) => comparison(2, { work_type, median_usd_nanos: 1, tasks: 5 })?.text;
  expect(['other', 'unknown', 'docs', 'style', 'refactor', 'test'].map(typical)).toEqual(['2× your typical task', '2× your typical task', '2× your typical docs task', '2× your typical style change', '2× your typical refactor', '2× your typical test task']);
 });
});

describe('effort bar', () => {
 it('orders segments the way work happens, unlabelled last, and sums to the priced cost', () => {
  const effort: Effort = { by_activity: [group('unlabelled', 250), group('rework', 250), group('investigate', 500)], labelled_usd_nanos: 750, unlabelled_usd_nanos: 250, partial: false };
  const segments = effortSegments(effort);
  expect(segments.map(s => s.label)).toEqual(['Investigating', 'Reworking', 'Unlabelled']);
  expect(segments.map(s => s.bp)).toEqual([5000, 2500, 2500]);
  expect(segments.reduce((sum, s) => sum + s.nanos, 0)).toBe(1000);
  expect(effortSegments({ ...effort, by_activity: [group('implement', 0)] })).toEqual([]);
 });
});

describe('labels', () => {
 it('names statuses', () => {
  expect(['in_progress', 'completed', 'abandoned', 'reopened'].map(statusLabel)).toEqual(['In progress', 'Completed', 'Abandoned', 'Reopened']);
 });
 it('summarises what the task produced', () => {
  expect(producedLine({ linked: 6, totals: { lines_added: 412, lines_removed: 88 } })).toBe('6 commits · +412 −88');
  expect(producedLine({ linked: 1, totals: { lines_added: 1204, lines_removed: 0 } })).toBe('1 commit · +1,204 −0');
  expect(producedLine({ linked: 0, totals: { lines_added: 0, lines_removed: 0 } })).toBe('No commits');
  expect(producedLine(undefined)).toBe('');
 });
 it('dates the public price list from its version', () => {
  expect(priceListDate('llm-prices-20261117-25b6fec1897d')).toBe('Nov 17');
  expect(priceListDate('packaged-2026-10')).toBeUndefined();
  expect(priceListDate(undefined)).toBeUndefined();
 });
});
