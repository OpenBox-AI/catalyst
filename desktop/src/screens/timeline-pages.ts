import type { TimelineListDoc } from "../cli/timeline-types";

/** The conversation with an older page read above it: the older lines go first, and a turn the page
 *  edge split is one turn again. A turn's prompt, goal, entries and summary are identical on every
 *  page, so its two pieces differ only in their activity ids and continuation marks, and the CLI
 *  marks both sides of exactly the edge it split. */
export function prependOlder(older: TimelineListDoc, newer: TimelineListDoc): TimelineListDoc {
  const groups = [...older.groups, ...newer.groups];
  const edge = older.groups.length - 1;
  const [above, below] = [older.groups[edge], newer.groups[0]];
  if (above?.kind === "turn" && below?.kind === "turn" && above.continued_after && below.continued_before) {
    groups.splice(edge, 2, { ...below, activity_ids: [...above.activity_ids, ...below.activity_ids], continued_before: above.continued_before, continued_after: below.continued_after });
  }
  return { ...newer, items: [...older.items, ...newer.items], groups, page: { ...newer.page, previous_cursor: older.page.previous_cursor } };
}
