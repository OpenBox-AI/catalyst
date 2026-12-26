// How Costs colours a figure. Colour only reinforces what the text already says: the text never changes.
// The status text colours are the badge foregrounds, which reach 4.5:1 on a card and on a table's header
// band in both themes (light: teal-700, red-700, amber-700; dark: teal-300, red-300, amber-300).

/** Lines added read in the success colour, lines removed in the error colour, as in a diff. */
export const LINES_ADDED = 'text-badge-success-fg';
export const LINES_REMOVED = 'text-badge-error-fg';

/** A line count in a figure: "+412" or "−88" (a minus sign, U+2212, as the figures are written). */
const LINE_COUNT = /([+−]\d[\d,]*)/;

/** A figure such as "+412 −88 lines" or "6 commits · +412 −88", with each line count coloured. */
export function DiffLines({ text }: { text: string }) {
 return <>{text.split(LINE_COUNT).map((part, n) => n % 2 === 0 ? part : <span key={n} className={part.startsWith('+') ? LINES_ADDED : LINES_REMOVED}>{part}</span>)}</>;
}

/** Where a task's cost sits against the typical task: at most typical, up to twice it, or more. */
export type CostBand = 'within' | 'above' | 'far-above';
export function costBand(ratio: number): CostBand {
 if (ratio <= 1) return 'within';
 return ratio <= 2 ? 'above' : 'far-above';
}

/** At most typical reads in the success colour, more than twice typical in the warning colour, and
 *  in between keeps the text's own colour. A high cost is a prompt to look, never an error, so no red. */
const COST_BAND_TONE: Record<CostBand, string> = { within: 'text-badge-success-fg', above: '', 'far-above': 'text-badge-warning-fg' };

/**
 * The colour for a comparison with the typical task, read from the ratio the comparison shows ("1.8×",
 * "2.4× · priced so far"), so the colour always matches the figure on screen. No comparison, no colour. A
 * partial figure is a floor on the real cost, so it can still read as far above typical but never as
 * within it.
 */
export function comparedTone(compared: { ratio: string } | undefined): string {
 const ratio = compared ? Number.parseFloat(compared.ratio) : Number.NaN;
 if (!Number.isFinite(ratio)) return '';
 const band = costBand(ratio);
 return band === 'within' && compared!.ratio.includes('priced so far') ? '' : COST_BAND_TONE[band];
}
