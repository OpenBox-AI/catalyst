import type { Baseline, Effort, Tokens, Totals } from '../cli/finops-types';
import { dollars } from './FinopsUsage';

/** 1.2M, 84K, 999: a token count read at a glance. */
export function compactCount(value: number | null | undefined): string {
 if (value == null) return 'Unknown';
 const scaled = (n: number, unit: string) => `${n < 10 ? Number(n.toFixed(1)) : Math.round(n)}${unit}`;
 if (value >= 1e6) return scaled(value / 1e6, 'M');
 if (value >= 1e3) return scaled(value / 1e3, 'K');
 return String(value);
}

/** "2.1M in · 186K out · 96M cache"; cache is context read back plus context written. */
export function tokenLine(t: Tokens): string {
 const cache = t.cache_read == null && t.cache_write == null ? null : (t.cache_read ?? 0) + (t.cache_write ?? 0);
 return ([[t.input, 'in'], [t.output, 'out'], [cache, 'cache']] as const).filter(([n]) => n != null).map(([n, label]) => `${compactCount(n)} ${label}`).join(' · ');
}

export const percent = (bp: number) => `${Math.round(bp / 100)}%`;

export interface Rereading { nanos: number; bp: number; partial: boolean }
/** Re-reading cost over the cost whose split is known; absent when no split is known or the CLI predates it. */
export function rereading(t: Totals): Rereading | undefined {
 const base = t.split_recorded_usd_nanos;
 if (!base || t.estimated_cache_read_usd_nanos === undefined) return undefined;
 return { nanos: t.estimated_cache_read_usd_nanos, bp: Math.floor(t.estimated_cache_read_usd_nanos * 10000 / base), partial: (t.split_unrecorded_units ?? 0) > 0 };
}

export interface Rework { nanos: number; bp: number; unlabelledBp: number }
/** Rework over labelled cost, with the unlabelled share of the whole; absent when nothing is labelled. */
export function rework(effort: Effort | undefined): Rework | undefined {
 if (!effort || effort.rework_share_bp === undefined) return undefined;
 const nanos = effort.by_activity.filter(g => g.key === 'rework').reduce((sum, g) => sum + g.totals.estimated_usd_nanos, 0);
 return { nanos, bp: effort.rework_share_bp, unlabelledBp: effort.unlabelled_share_bp ?? 0 };
}

/** One tip when one driver dominates; rework counts only when most of the cost is labelled. */
export function tip(rr: Rereading | undefined, rw: Rework | undefined): string | undefined {
 if (rr && rr.bp > 5000) return 'Start a new chat when you switch tasks.';
 if (rw && rw.bp > 2500 && rw.unlabelledBp <= 5000) return 'A lot of this went to redoing work; a clearer first prompt or plan usually helps.';
 return undefined;
}

const TYPE_NOUNS: Record<string, string> = { feature: 'feature', bugfix: 'bug fix', docs: 'docs task', style: 'style change', refactor: 'refactor', test: 'test task' };
const typeName = (type: string) => TYPE_NOUNS[type] ?? 'task';
/**
 * The whole task's cost against the middle cost of the developer's other tasks of the type. Never a
 * verdict. A task with no priced cost compares with nothing; a partly priced one is marked partial.
 */
export function comparison(wholeNanos: number, baseline: Baseline | undefined, pricing = { priced: true, partial: false }): { ratio: string; text: string; detail: string } | undefined {
 if (!baseline || baseline.median_usd_nanos <= 0 || !pricing.priced) return undefined;
 const ratio = `${Number((wholeNanos / baseline.median_usd_nanos).toFixed(1))}×`;
 const partial = pricing.partial ? ' · priced so far' : '';
 return { ratio: ratio + partial, text: `${ratio} your typical ${typeName(baseline.work_type)}${partial}`, detail: `your typical ${typeName(baseline.work_type)}: ${dollars(baseline.median_usd_nanos)} (the median of ${baseline.tasks} similar tasks)` };
}
/** How a task's whole cost is priced, for comparison(). */
export const pricingOf = (t: Totals) => ({ priced: t.priced_units > 0, partial: t.unpriced_units > 0 });

const ACTIVITY_LABELS: [string, string][] = [['investigate', 'Investigating'], ['implement', 'Building'], ['test', 'Testing'], ['document', 'Documenting'], ['review', 'Reviewing'], ['rework', 'Reworking'], ['unlabelled', 'Unlabelled']];
export interface Segment { key: string; label: string; nanos: number; bp: number }
/** The effort bar: priced cost by activity, in the order work happens. */
export function effortSegments(effort: Effort): Segment[] {
 const total = effort.by_activity.reduce((sum, g) => sum + g.totals.estimated_usd_nanos, 0);
 if (total <= 0) return [];
 return ACTIVITY_LABELS.flatMap(([key, label]) => {
  const nanos = effort.by_activity.filter(g => g.key === key).reduce((sum, g) => sum + g.totals.estimated_usd_nanos, 0);
  return nanos > 0 ? [{ key, label, nanos, bp: Math.round(nanos * 10000 / total) }] : [];
 });
}

const STATUS_LABELS: Record<string, string> = { in_progress: 'In progress', completed: 'Completed', abandoned: 'Abandoned', reopened: 'Reopened' };
export const statusLabel = (status: string) => STATUS_LABELS[status] ?? status;

/** "6 commits · +412 −88" from a task's linked commits. */
export function producedLine(outcome: { linked: number; totals: { lines_added: number; lines_removed: number } } | undefined): string {
 if (!outcome) return '';
 if (outcome.linked === 0) return 'No commits';
 return `${outcome.linked} commit${outcome.linked === 1 ? '' : 's'} · +${outcome.totals.lines_added.toLocaleString('en-US')} −${outcome.totals.lines_removed.toLocaleString('en-US')}`;
}

/** "Nov 17" from a downloaded price list's version (llm-prices-YYYYMMDD-…). */
export function priceListDate(rateVersion: string | undefined): string | undefined {
 const m = rateVersion?.match(/^llm-prices-(\d{4})(\d{2})(\d{2})-/);
 if (!m) return undefined;
 return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3])).toLocaleDateString('en-US', { month: 'short', day: 'numeric' });
}
