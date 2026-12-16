/**
 * A paged read's `--as-of` snapshot. The argv allowlist accepts only
 * whole-second UTC times (`2026-11-17T03:54:06Z`), the same precision the CLI
 * returns as `as_of`, so the milliseconds `toISOString` adds are dropped.
 */
export function asOfNow(): string {
  return wholeSecond(new Date());
}

/** A fresh snapshot for a refresh, at least one second after the previous one so the read reloads. */
export function nextAsOf(previous: string): string {
  const next = asOfNow();
  return next > previous ? next : wholeSecond(new Date(Date.parse(previous) + 1000));
}

function wholeSecond(date: Date): string {
  return date.toISOString().replace(/\.\d{3}Z$/, "Z");
}
