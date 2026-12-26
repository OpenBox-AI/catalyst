import type { ReactNode } from 'react';
import type { FinopsSummary } from '../cli/finops-types';
import { toolName } from '../ui/parts';
import { dollars, workTypeLabel } from './FinopsUsage';

// Costs' cost breakdown, drawn with the app's tokens (the app ships no chart library): cost by one
// grouping as a bar per group. Every value is also text, so nothing is read from colour alone.

/** The groupings `finops summary` accepts, and their names in Group by (activity is the effort bar's). */
export const GROUP_BY = [
 { value: 'project', label: 'Project' },
 { value: 'provider', label: 'Agent' },
 { value: 'work_type', label: 'Work type' },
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

const share = (part: number, whole: number) => (whole ? `${Math.round((part / whole) * 100)}%` : '0%');

/** At most this many rows; the rest add up to one Other row. */
const MAX_BARS = 8;

/**
 * The period's cost by one grouping, largest first: each group's name, a bar in one hue scaled to the
 * largest, and its cost as text. A row's title gives its share of the period and, when known, how
 * many tasks fall in it. `empty` shows in place of the rows when the period recorded nothing.
 */
export function CostBreakdown({ rows, count, empty, status }: { rows: [string, number][]; count: (name: string) => number | undefined; empty?: ReactNode; status?: ReactNode }) {
 const total = rows.reduce((n, [, v]) => n + v, 0);
 const other = rows.slice(MAX_BARS).reduce((n, [, v]) => n + v, 0);
 const bars: [string, number][] = other > 0 ? [...rows.slice(0, MAX_BARS), ['Other', other]] : rows.slice(0, MAX_BARS);
 const top = Math.max(1, ...bars.map(([, v]) => v));
 const tasks = (name: string) => {
  const n = name === 'Other' ? undefined : count(name);
  return n === undefined ? '' : ` · ${n} task${n === 1 ? '' : 's'}`;
 };
 if (status) return <div className="px-6 py-4">{status}</div>;
 if (bars.length === 0) return <div className="px-6 py-4 text-sm text-muted-foreground">{empty}</div>;
 return <ul aria-label="Cost breakdown">
  {bars.map(([name, value]) => <li key={name} title={`${name} · ${dollars(value)} · ${share(value, total)} of the period${tasks(name)}`}
   className="grid grid-cols-[minmax(0,10rem)_minmax(0,1fr)_auto] items-center gap-3 border-b px-6 py-3 last:border-b-0">
   <span data-user-content className="truncate text-sm font-semibold text-foreground">{name}</span>
   <span aria-hidden="true" className="h-2 rounded-full bg-secondary"><span className="block h-2 rounded-full bg-primary" style={{ width: `max(2px, ${(value / top) * 100}%)` }}/></span>
   <span className="min-w-16 text-right font-heading text-sm text-foreground tabular-nums">{dollars(value)}</span>
  </li>)}
 </ul>;
}
