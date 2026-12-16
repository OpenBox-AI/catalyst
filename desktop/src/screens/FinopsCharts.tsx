import { type ReactNode, useState } from 'react';
import { cn } from 'cn';
import type { FinopsSummary } from '../cli/finops-types';
import { toolName } from '../ui/parts';
import { dollars, workTypeLabel } from './FinopsUsage';

// FinOps charts, drawn with the app's tokens (the app ships no chart library): cost by one grouping as
// ranked bars, and where the period's effort went as one bar in the activity colours. Every value is
// also text, so nothing is read from colour alone.

/** The groupings `finops summary` accepts, and their names in the Group by pop-up. */
export const GROUP_BY = [
 { value: 'work_type', label: 'Work Type' },
 { value: 'project', label: 'Project' },
 { value: 'provider', label: 'Agent' },
 { value: 'model', label: 'Model' },
 { value: 'activity', label: 'Activity' },
] as const;
export type GroupBy = typeof GROUP_BY[number]['value'];

/** The activities in the order work usually happens, each with its name and data colour (theme.css). */
const ACTIVITY: [string, string, string][] = [
 ['investigate', 'Investigating', 'bg-activity-investigate'],
 ['implement', 'Building', 'bg-activity-implement'],
 ['test', 'Testing', 'bg-activity-test'],
 ['document', 'Documenting', 'bg-activity-document'],
 ['review', 'Reviewing', 'bg-activity-review'],
 ['rework', 'Reworking', 'bg-activity-rework'],
 ['unlabelled', 'Unlabeled', 'bg-activity-unlabelled'],
];
const LABELLED = new Set(ACTIVITY.map(([key]) => key));
/** The CLI's own activity key for usage with no single activity ("mixed", "unknown", an aggregate) is unlabelled. */
const activityKey = (key: string) => (LABELLED.has(key) ? key : 'unlabelled');
const activityOf = (key: string) => ACTIVITY.find(([k]) => k === activityKey(key))!;

/** One group's name, as the developer reads it. */
function groupName(key: string, by: GroupBy, projects: Record<string, string>): string {
 if (by === 'activity') return activityOf(key)[1];
 if (!key) return by === 'model' ? 'Unknown' : 'Uncategorized';
 if (by === 'work_type') return workTypeLabel(key);
 if (by === 'project') return projects[key] ?? key;
 if (by === 'provider') return toolName(key);
 return key;
}

/** Sums the cost of entries that share a key, largest first. */
function totalsBy(entries: [string, number][]): [string, number][] {
 const sums = new Map<string, number>();
 for (const [key, nanos] of entries) sums.set(key, (sums.get(key) ?? 0) + nanos);
 return [...sums.entries()].sort((a, b) => b[1] - a[1]);
}

/** The period's coding cost per group, named and largest first. Groups sharing a name are one bar, so
 *  the bars always add up to every group the CLI counted: the period's estimated cost. */
export function costGroups(summary: Pick<FinopsSummary, 'groups' | 'projects'>, by: GroupBy): [string, number][] {
 return totalsBy(summary.groups.map(g => [groupName(g.key, by, summary.projects), g.totals.estimated_usd_nanos]));
}

/** The period's coding cost per activity key (unlabelled for usage with no single activity), without empty parts. */
export function effortParts(groups: FinopsSummary['groups']): [string, number][] {
 return totalsBy(groups.map(g => [activityKey(g.key), g.totals.estimated_usd_nanos])).filter(([, nanos]) => nanos > 0);
}

const share = (part: number, whole: number) => (whole ? `${Math.round((part / whole) * 100)}%` : '0%');

/** The share of the track the axis spans; the rest is kept for the value at the end of the longest bar. */
const PLOT = 82;
/** At most this many bars; the rest add up to one Other bar. */
const MAX_BARS = 8;

/** A "nice" axis maximum and its four steps, so gridlines land on round amounts. */
function axis(max: number): number[] {
 const raw = max / 1e9 / 4;
 const mag = 10 ** Math.floor(Math.log10(raw || 1));
 const step = [1, 2, 2.5, 5, 10].map(m => m * mag).find(s => s >= raw) ?? raw;
 return [0, 1, 2, 3, 4].map(i => i * step * 1e9);
}
/** An axis label: whole dollars, or cents for a period that cost under a few dollars. */
const tick = (nanos: number) => `$${Number((nanos / 1e9).toFixed(2))}`;

const CHART = 'flex min-w-0 flex-col gap-4 rounded-xl border bg-card p-6 shadow-xs';

/** Cost per group, largest first: one hue, the value at each bar's end, a tooltip with the share and task count. */
export function RankedBars({ rows, count, title, action, status }: { rows: [string, number][]; count: (name: string) => number | undefined; title: string; action?: ReactNode; status?: ReactNode }) {
 const [hover, setHover] = useState<string | null>(null);
 const total = rows.reduce((n, [, v]) => n + v, 0);
 const ticks = axis(rows[0]?.[1] ?? 0);
 const top = ticks[ticks.length - 1] || 1;
 const other = rows.slice(MAX_BARS).reduce((n, [, v]) => n + v, 0);
 const bars: [string, number][] = other > 0 ? [...rows.slice(0, MAX_BARS), ['Other', other]] : rows.slice(0, MAX_BARS);
 const tasks = (name: string) => {
  const n = name === 'Other' ? undefined : count(name);
  return n === undefined ? '' : ` · ${n} task${n === 1 ? '' : 's'}`;
 };
 return <figure className={CHART} aria-label={title}>
  <figcaption className="flex items-center gap-3">
   <span className="flex-1 font-heading text-base font-semibold text-foreground">{title}</span>
   {action}
  </figcaption>
  {status ?? <div className="grid grid-cols-[minmax(0,9rem)_minmax(0,1fr)] gap-x-3">
   {bars.map(([name, value]) => <div key={name} className="contents" onMouseEnter={() => setHover(name)} onMouseLeave={() => setHover(null)}>
    <span data-user-content className={cn('truncate py-1.5 text-sm', hover === name ? 'text-foreground' : 'text-secondary-foreground')} title={name}>{name}</span>
    <div className="relative flex items-center py-1.5">
     {ticks.slice(1).map(t => <span key={t} aria-hidden="true" className="absolute inset-y-0 w-px bg-border/60" style={{ left: `${(t / top) * PLOT}%` }}/>)}
     <span aria-hidden="true" className={cn('relative h-5 rounded-r-sm bg-primary transition-opacity motion-reduce:transition-none', hover && hover !== name && 'opacity-40')} style={{ width: `max(2px, ${(value / top) * PLOT}%)` }}/>
     <span className="relative ml-2 text-sm text-foreground tabular-nums">{dollars(value)}</span>
     {hover === name && <span role="tooltip" className="absolute top-full left-0 z-10 mt-1 rounded-md border bg-popover px-2.5 py-1.5 text-xs whitespace-nowrap text-popover-foreground shadow-md">
      <b className="font-medium">{name}</b> · {dollars(value)} · {share(value, total)} of the period{tasks(name)}
     </span>}
    </div>
   </div>)}
   <span/>
   <div className="relative h-5 text-xs text-muted-foreground tabular-nums" aria-hidden="true">
    {ticks.map((t, i) => <span key={t} className={cn('absolute top-1', i > 0 && '-translate-x-1/2')} style={{ left: `${(t / top) * PLOT}%` }}>{tick(t)}</span>)}
   </div>
  </div>}
 </figure>;
}

/** The period's cost by what the agents were doing: one segmented bar, then a legend with every value.
 *  The legend takes two columns only when the card itself is wide enough that no label is cut off. */
export function EffortBar({ parts }: { parts: [string, number][] }) {
 const [hover, setHover] = useState<string | null>(null);
 const shown = ACTIVITY.flatMap(([key, label, colour]) => {
  const nanos = parts.filter(([k]) => activityKey(k) === key).reduce((n, [, v]) => n + v, 0);
  return nanos > 0 ? [{ key, label, colour, nanos }] : [];
 });
 const total = shown.reduce((n, p) => n + p.nanos, 0);
 const dim = (key: string) => hover !== null && hover !== key && 'opacity-40';
 return <figure className={cn('@container', CHART)} aria-label="Where the Effort Went">
  <figcaption className="font-heading text-base font-semibold text-foreground">Where the Effort Went</figcaption>
  <div className="flex h-5 gap-0.5 overflow-hidden rounded-sm" aria-hidden="true">
   {shown.map(p => <span key={p.key} onMouseEnter={() => setHover(p.key)} onMouseLeave={() => setHover(null)} title={`${p.label} · ${dollars(p.nanos)} · ${share(p.nanos, total)}`}
    className={cn('min-w-0.5 transition-opacity motion-reduce:transition-none', p.colour, dim(p.key))} style={{ flexGrow: p.nanos }}/>)}
  </div>
  <ul className="grid grid-cols-1 gap-x-6 gap-y-2 text-sm tabular-nums @lg:grid-cols-2">
   {shown.map(p => <li key={p.key} onMouseEnter={() => setHover(p.key)} onMouseLeave={() => setHover(null)} className="flex items-center gap-2">
    <span aria-hidden="true" className={cn('size-3 flex-none rounded-xs', p.colour)}/>
    <span className="min-w-0 flex-1 text-secondary-foreground">{p.label}</span>
    <span className="text-foreground">{dollars(p.nanos)}</span>
    <span className="w-10 text-right text-muted-foreground">{share(p.nanos, total)}</span>
   </li>)}
  </ul>
 </figure>;
}
