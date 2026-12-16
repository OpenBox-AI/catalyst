import { type ReactNode, useId, useState } from "react";
import { cn } from "cn";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { TableCell, TableRow } from "@/components/ui/table";
import { Button } from "./controls";
import { Icon } from "./icons";
import { KeyValue, type KeyValueItem } from "./layout";

/** A disclosure trigger: a ghost button whose chevron turns while its `data-state` is open. */
const TRIGGER = cn(
  "group/disclosure h-auto min-h-8 self-start px-0 py-1 text-left font-semibold whitespace-normal text-secondary-foreground",
  "hover:bg-transparent hover:text-foreground has-[>svg]:px-0 dark:hover:bg-transparent",
);
const CHEVRON = "transition-transform group-data-[state=open]/disclosure:rotate-90 motion-reduce:transition-none";

/**
 * Detail the reader opens on request: a ghost trigger with a chevron that turns when open, over
 * content that is unmounted while closed (`forceMount` keeps it in the page, hidden). Uncontrolled
 * unless `open` is given. The trigger sits at the start of its column; `triggerClassName` restyles it
 * for a denser context (a meta row) or a wider one (a card-width band).
 */
export function Disclosure({
  summary,
  open,
  defaultOpen,
  onOpenChange,
  forceMount,
  className,
  triggerClassName,
  contentClassName,
  children,
}: {
  summary: ReactNode;
  open?: boolean;
  defaultOpen?: boolean;
  onOpenChange?: (open: boolean) => void;
  forceMount?: boolean;
  className?: string;
  triggerClassName?: string;
  contentClassName?: string;
  children: ReactNode;
}) {
  return (
    <Collapsible open={open} defaultOpen={defaultOpen} onOpenChange={onOpenChange} className={cn("flex flex-col gap-2", className)}>
      <CollapsibleTrigger asChild>
        <Button variant="tertiary" size="sm" className={cn(TRIGGER, triggerClassName)}>
          <Icon name="next" className={CHEVRON} />
          {summary}
        </Button>
      </CollapsibleTrigger>
      {/* Radix keeps force-mounted content visible when closed, so the closed state hides it here.
          `true | undefined`: Radix reads any present forceMount, false included, as "keep mounted". */}
      <CollapsibleContent forceMount={forceMount || undefined} className={cn(forceMount && "data-[state=closed]:hidden", contentClassName)}>
        {children}
      </CollapsibleContent>
    </Collapsible>
  );
}

/** A row's technical facts, closed until asked for. */
export function TechnicalDetails({ items, className }: { items: readonly KeyValueItem[]; className?: string }) {
  return (
    <Disclosure summary="Technical details" className={className}>
      <KeyValue items={items} />
    </Disclosure>
  );
}

/**
 * A table row's technical facts, closed until asked for, opening in a row of their own under it
 * that spans every column, so the key-value list is never squeezed into one cell's width.
 * `children` renders the row itself, given the "Technical details" trigger to place in one of its
 * cells and whether the facts are open (the row drops its rule then, reading as one with them).
 */
export function TechnicalDetailsRows({ columns, items, children }: {
  /** The table's column count, for the facts row's span. */
  columns: number;
  items: readonly KeyValueItem[];
  children: (trigger: ReactNode, open: boolean) => ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const trigger = (
    <Button variant="tertiary" size="sm" className={TRIGGER} data-state={open ? "open" : "closed"} aria-expanded={open} aria-controls={open ? id : undefined} onClick={() => setOpen((was) => !was)}>
      <Icon name="next" className={CHEVRON} />
      Technical details
    </Button>
  );
  return (
    <>
      {children(trigger, open)}
      {open && (
        <TableRow className="hover:bg-transparent">
          <TableCell id={id} colSpan={columns} className="pt-0">
            {/* Held in view at the scroll container's left edge, and to a readable width, while a
                table wider than its card scrolls under it. */}
            <KeyValue items={items} className="sticky left-6 max-w-(--width-md)" />
          </TableCell>
        </TableRow>
      )}
    </>
  );
}

/** How many rows a group shows before the rest wait behind "Show all". */
export const ROWS_SHOWN = 5;

/**
 * A long list inside a Card: it stops at a bounded height and scrolls by itself, so a page with many
 * sessions or files keeps its other cards in reach. Focusable, so the keyboard can scroll it too.
 */
export function ScrollList({ label, className, children }: { label: string; className?: string; children: ReactNode }) {
  return (
    <div role="group" aria-label={label} tabIndex={0} data-slot="scroll-list"
      className={cn("max-h-[min(32rem,60vh)] overflow-y-auto overscroll-contain [scrollbar-width:thin] focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring", className)}>
      {children}
    </div>
  );
}

/**
 * One group of rows in a Card, such as a session and what it holds or left: a header that stays pinned
 * at the top of a ScrollList while its rows scroll under it, and opens or closes the group. An open group
 * shows its first `shown` rows and a "Show all N" for the rest. `actions` sit at the header's end and
 * stay usable while the group is closed.
 */
export function RowGroup({ label, title, meta, actions, rows, empty, defaultOpen = true, shown = ROWS_SHOWN }: {
  /** The group's accessible name: it is a named region. */
  label: string;
  title: ReactNode;
  /** Short facts after the title, such as a size or a count. */
  meta?: ReactNode;
  actions?: ReactNode;
  rows: ReactNode[];
  /** Shown in place of rows when there are none. */
  empty?: ReactNode;
  defaultOpen?: boolean;
  shown?: number;
}) {
  const [open, setOpen] = useState(defaultOpen);
  const [all, setAll] = useState(false);
  const visible = all ? rows : rows.slice(0, shown);
  const hidden = rows.length - visible.length;
  return (
    <section aria-label={label} className="border-b last:border-b-0">
      <Collapsible open={open} onOpenChange={setOpen}>
        <div className={cn("sticky top-0 z-10 flex items-center justify-between gap-3 bg-card px-6 py-2", open && rows.length > 0 && "border-b border-dashed")}>
          <CollapsibleTrigger asChild>
            <Button variant="tertiary" size="sm" className={cn(TRIGGER, "min-w-0 flex-1 justify-start self-center text-foreground")}>
              <Icon name="next" className={CHEVRON} />
              <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">{title}</span>
            </Button>
          </CollapsibleTrigger>
          {(meta || actions) && (
            <div className="flex flex-none items-center gap-2">
              {meta && <span className="text-xs text-muted-foreground tabular-nums">{meta}</span>}
              {actions}
            </div>
          )}
        </div>
        <CollapsibleContent>
          {rows.length === 0 && empty}
          {visible}
          {hidden > 0 && (
            <div className="px-6 py-2">
              <Button variant="link" size="sm" onClick={() => setAll(true)}>Show all {rows.length}</Button>
            </div>
          )}
        </CollapsibleContent>
      </Collapsible>
    </section>
  );
}
