import { type ReactNode, useState } from "react";
import { Button } from "@/components/ui/button";
import { Pagination, PaginationContent, PaginationItem } from "@/components/ui/pagination";
import type { PageInfo } from "../cli/types";
import { PopUp } from "./controls";
import { Icon } from "./icons";

/** How many pages either side of the current one get their own button. */
const AROUND = 2;

/** Page numbers to show, with null for a gap: first, last and current ±2. */
function strip(current: number, pages: number): (number | null)[] {
  const shown = new Set([1, pages]);
  for (let n = current - AROUND; n <= current + AROUND; n++) if (n >= 1 && n <= pages) shown.add(n);
  const out: (number | null)[] = [];
  let prev = 0;
  for (const n of [...shown].sort((a, b) => a - b)) {
    if (prev > 0 && n - prev > 1) out.push(null);
    out.push(n);
    prev = n;
  }
  return out;
}

/** Numbered page controls under a paged list; nothing when everything fits on one page. Page
 *  buttons stay buttons (not shadcn's links): Previous and Next must be disableable. `summary={false}`
 *  leaves out the "Page 1 of 3 · 21 items" line, where the page numbers already say where you are. */
export function Pager({ page, onPage, summary = true }: { page: PageInfo; onPage: (n: number) => void; summary?: boolean }) {
  const { number: current, pages, total } = page;
  if (pages <= 1) return null;
  return (
    <Pagination aria-label="Pages" className="items-center gap-3 py-3">
      <Button type="button" variant="outline" size="sm" onClick={() => onPage(current - 1)} disabled={current <= 1}>
        <Icon name="prev" />
        Previous
      </Button>
      <PaginationContent className="flex-1 justify-center">
        {strip(current, pages).map((n, i) =>
          n === null ? (
            <PaginationItem key={`gap-${i}`} aria-hidden="true" className="w-8 text-center text-muted-foreground">
              …
            </PaginationItem>
          ) : (
            <PaginationItem key={n}>
              <Button
                type="button"
                variant={n === current ? "outline" : "ghost"}
                size="icon-sm"
                aria-current={n === current ? "page" : undefined}
                onClick={() => onPage(n)}
              >
                {n}
              </Button>
            </PaginationItem>
          ),
        )}
      </PaginationContent>
      {summary && (
        <span className="text-sm whitespace-nowrap text-muted-foreground">
          Page {current} of {pages} · {total} items
        </span>
      )}
      <Button type="button" variant="outline" size="sm" onClick={() => onPage(current + 1)} disabled={current >= pages}>
        Next
        <Icon name="next" />
      </Button>
    </Pagination>
  );
}

/** The rows-per-page choices; the first is the default. */
export const PAGE_SIZES = [10, 25, 50] as const;

/**
 * The footer under a paged table or list: the page buttons (without the summary line) and, at the
 * trailing edge, a rows-per-page pop-up. When a larger page holds every row it says how many there
 * are instead of the buttons; a list that fits on the smallest page shows nothing at all. Works for
 * rows paged here (usePaged) and for pages the CLI returns (pass its PageInfo).
 */
export function PagerBar({ page, onPage, onSize }: { page: PageInfo; onPage: (n: number) => void; onSize: (size: number) => void }) {
  if (page.total <= PAGE_SIZES[0]) return null;
  return (
    <div data-slot="pager-bar" className="flex items-center gap-3 border-t px-6">
      <div className="min-w-0 flex-1">
        {page.pages > 1 ? <Pager page={page} onPage={onPage} summary={false} /> : <p className="py-4 text-sm text-muted-foreground">{page.total} items</p>}
      </div>
      <PopUp label="Rows per page" value={String(page.size)} onChange={(v) => onSize(Number(v))} items={PAGE_SIZES.map((n) => ({ value: String(n), label: `${n} per page` }))} />
    </div>
  );
}

/**
 * A list's rows a page at a time: 10 per page by default, with the PagerBar under them. A new
 * `resetKey` (the filter and search the rows came from) goes back to page 1, and so does a new page
 * size; when rows go away the last page that still exists is shown.
 */
export function usePaged<T>(rows: readonly T[], resetKey?: unknown): { shown: T[]; footer: ReactNode } {
  const [page, setPage] = useState(1);
  const [size, setSize] = useState<number>(PAGE_SIZES[0]);
  const key = JSON.stringify(resetKey ?? null);
  const [seen, setSeen] = useState(key);
  if (seen !== key) {
    setSeen(key);
    setPage(1);
  }
  const pages = Math.max(1, Math.ceil(rows.length / size));
  const current = Math.min(page, pages);
  const shown = rows.slice((current - 1) * size, current * size);
  const footer = (
    <PagerBar
      page={{ number: current, size, total: rows.length, pages, as_of: "" }}
      onPage={setPage}
      onSize={(next) => {
        setSize(next);
        setPage(1);
      }}
    />
  );
  return { shown, footer };
}

/** usePaged for rows rendered as a Card's children: the page of rows, then the PagerBar. */
export function Paged<T>({ rows, resetKey, children }: { rows: readonly T[]; resetKey?: unknown; children: (shown: T[]) => ReactNode }) {
  const { shown, footer } = usePaged(rows, resetKey);
  return (
    <>
      {children(shown)}
      {footer}
    </>
  );
}
