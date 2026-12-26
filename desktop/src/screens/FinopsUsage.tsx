import type { Totals } from '../cli/finops-types';
export function count(value: number | null | undefined) { return value == null ? 'Unknown' : value.toLocaleString(); }
/** "$12.40", or "<$0.01" for a cost too small to show in cents. */
export function dollars(nanos: number) {
 const value = nanos / 1e9;
 return value > 0 && value < 0.01 ? '<$0.01' : value.toLocaleString('en-US', { style: 'currency', currency: 'USD' });
}
/** Estimated cost of some work in dollars and cents; '' when nothing in it is priced. */
export function workCost(totals: Totals) {
 if (!totals.priced_units) return '';
 const text = dollars(totals.estimated_usd_nanos);
 return totals.unpriced_units ? `${text} priced so far` : text;
}
export const workTypeLabel = (type: string) => type === 'unknown' || type === 'other' ? 'General' : type === 'bugfix' ? 'Bug fix' : type.charAt(0).toUpperCase() + type.slice(1);

/** Costs tables on the shared DataTable: cells sit at the top and break long words only when they overflow, numbers line up,
 *  and row headers read as body text rather than as the header band, wide enough that a name never breaks mid-word. */
export const FINOPS_TABLE = '[&_td]:align-top [&_td]:tabular-nums [&_td]:wrap-break-word [&_th]:align-top [&_tbody_th]:min-w-48 [&_tbody_th]:border-b-0 [&_tbody_th]:bg-transparent [&_tbody_th]:text-sm [&_tbody_th]:text-foreground [&_tbody_th]:whitespace-normal [&_tbody_th]:wrap-break-word';
/** A table caption above the table, inset like the cells. */
export const FINOPS_CAPTION = 'mt-0 caption-top px-6 py-3 text-left text-xs';
/** A Costs headline figure: one size and weight on every Costs card. */
export const FIGURE = 'font-heading text-3xl font-semibold tabular-nums text-foreground';
