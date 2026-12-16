import { type ComponentPropsWithRef, type KeyboardEvent, type ReactNode, type Ref, useCallback, useLayoutEffect, useRef } from "react";
import { cn } from "cn";
import { CardContent } from "@/components/ui/card";
import { Table } from "@/components/ui/table";

// Presentational layout shared by every screen, so screens space and inset content the same way.
// Tailwind on design-system tokens only. Every part takes a className and passes through children
// and ARIA/DOM props. Parts carry no outer margin: a parent spaces its children with a gap.

export type Gap = "sm" | "md" | "lg";

const GAP: Record<Gap, string> = { sm: "gap-2", md: "gap-4", lg: "gap-6" };

type DivProps = ComponentPropsWithRef<"div">;

/** A screen's main column under its window toolbar: page gutter, top and bottom padding, children
 *  stacked with a gap. Content stops at the design system's container width through the gutter. */
export function Page({ gap = "md", className, ...rest }: DivProps & { gap?: Gap }) {
  return <div data-slot="page" className={cn("flex min-w-0 flex-1 flex-col px-(--page-gutter) pt-6 pb-10", GAP[gap], className)} {...rest} />;
}

/** Children in a column with a small (8px), medium (16px, default) or large (24px) gap. */
export function Stack({ gap = "md", className, ...rest }: DivProps & { gap?: Gap }) {
  return <div className={cn("flex flex-col", GAP[gap], className)} {...rest} />;
}

/** Children in a vertically centred row, 12px apart; optionally wrapping and justified. */
export function Row({ wrap, justify = "start", className, ...rest }: DivProps & { wrap?: boolean; justify?: "start" | "end" | "between" }) {
  return <div className={cn("flex items-center gap-3", wrap && "flex-wrap", justify === "end" && "justify-end", justify === "between" && "justify-between", className)} {...rest} />;
}

/** A Card's padded content: the card inset, for anything that is not a table or a list of rows. */
export function CardBody({ className, ...rest }: ComponentPropsWithRef<typeof CardContent>) {
  return <CardContent className={cn("py-4", className)} {...rest} />;
}

/**
 * One setting in a Card: an optional icon, then title, optional description and meta badges on the
 * left, the control on the right. Rows divide themselves; the last has no rule. Extra lines
 * (children) go under the description.
 */
export function SettingRow({ icon, title, description, meta, control, className, children, ...rest }: Omit<DivProps, "title"> & {
  /** Leads the row, before the text column: an IconTile, a status mark or a small icon. */
  icon?: ReactNode;
  title: ReactNode;
  description?: ReactNode;
  /** Badges or notes under the description. */
  meta?: ReactNode;
  control?: ReactNode;
}) {
  return (
    <div data-slot="setting-row" className={cn("flex items-start gap-4 border-b px-6 py-4 last:border-b-0", className)} {...rest}>
      {icon !== undefined && <div className="flex flex-none">{icon}</div>}
      <div className="min-w-0 flex-1">
        <div className="text-sm font-medium wrap-break-word text-foreground">{title}</div>
        {/* A path or an identifier has no spaces to wrap at; it breaks inside the row, not past the card. */}
        {description && <p className="mt-0.5 max-w-(--width-md) text-xs wrap-anywhere text-muted-foreground">{description}</p>}
        {children}
        {meta && <div className="mt-1.5 flex flex-wrap items-center gap-1.5">{meta}</div>}
      </div>
      {control && <div className="flex flex-none items-center gap-2">{control}</div>}
    </div>
  );
}

export type MarkTone = "ok" | "warn" | "error" | "info";

/** A status mark's tinted disc: the design system's status tints, one per kind of result. */
const MARK_TONE: Record<MarkTone, string> = {
  ok: "bg-tint-success text-tint-success-foreground",
  warn: "bg-tint-warning text-tint-warning-foreground",
  error: "bg-tint-error text-tint-error-icon",
  info: "bg-tint-brand text-tint-brand-foreground",
};

/**
 * One item in a list inside a Card: a status mark (a short glyph or an icon on a tinted disc), a
 * title, detail lines (children, small muted text; give a line `text-secondary-foreground` to make
 * it the instruction) and actions on the right. The mark is decorative: the title carries the meaning.
 */
export function ListRow({ mark, tone, title, actions, className, children, ...rest }: Omit<DivProps, "title"> & { mark: ReactNode; tone: MarkTone; title: ReactNode; actions?: ReactNode }) {
  return (
    <SettingRow
      {...rest}
      className={cn("gap-3", className)}
      icon={
        <span aria-hidden="true" className={cn("grid size-5 flex-none place-items-center rounded-full text-xs leading-none font-bold [&_svg]:size-3", MARK_TONE[tone])}>
          {mark}
        </span>
      }
      title={title}
      control={actions}
    >
      {children && <div className="mt-0.5 flex flex-col gap-0.5 text-xs text-muted-foreground">{children}</div>}
    </SettingRow>
  );
}

export type KeyValueItem = { label: ReactNode; value: ReactNode; mono?: boolean };

/** Technical label and value pairs as a definition list. Prose values break between words; mono
 *  values (ids, keys, paths) are identifiers with no break point, so they wrap anywhere. Boxed on a
 *  secondary surface by default, the label beside its value, or above it while the box is narrower
 *  than 24rem; `plain` drops the box for a list that is the content itself. */
export function KeyValue({ items, variant = "boxed", className, ...rest }: Omit<ComponentPropsWithRef<"dl">, "children"> & { items: readonly KeyValueItem[]; variant?: "boxed" | "plain" }) {
  const boxed = variant === "boxed";
  return (
    <dl data-slot="key-value" className={cn("text-sm", boxed ? "@container flex flex-col gap-2 rounded-md border bg-secondary p-3" : "grid grid-cols-[max-content_minmax(0,1fr)] gap-x-3 gap-y-2", className)} {...rest}>
      {items.map((item, i) => (
        <div key={i} className={boxed ? "flex flex-col gap-0.5 @sm:flex-row @sm:gap-3" : "contents"}>
          <dt className={cn("text-muted-foreground", boxed && "@sm:w-32 @sm:flex-none")}>{item.label}</dt>
          <dd className={cn("min-w-0 flex-1 text-foreground", item.mono ? "font-mono wrap-anywhere" : "wrap-break-word")}>{item.value}</dd>
        </div>
      ))}
    </dl>
  );
}

/** The keyboard focus mark of a focusable scroll container: inset, so a card's clipping keeps it. */
const SCROLL_FOCUS = ["focus-visible:outline-2", "focus-visible:-outline-offset-2", "focus-visible:outline-ring"];

/**
 * A cell held to its content's width on one line: a time, a badge, a count, a short status or an
 * action. The table gives its spare width to the cells that are text, so a wide window widens the
 * text column instead of opening gaps between narrow ones. Important (`!`) because DataTable sets
 * every cell to wrap from the table, which outranks a cell's own class.
 */
export const FIT_CELL = "w-px whitespace-nowrap!";

/**
 * A shadcn Table in its horizontally scrollable container, with the design system's header band
 * and cell insets. Children are TableHeader/TableBody rows from @/components/ui/table. Cells wrap
 * between words (a word longer than its column breaks only when it would overflow, so it never
 * narrows the column); header cells, times and badges do not wrap. Mark a narrow column's cells
 * FIT_CELL. The scroll container carries `data-scroll-affordance`, which shades an edge while there
 * is more table to scroll to. With a `scrollLabel` it also becomes a focusable region of that name,
 * so the keyboard can scroll a table wider than its card.
 */
export function DataTable({ scrollLabel, className, ref, ...rest }: ComponentPropsWithRef<"table"> & { scrollLabel?: string }) {
  const table = useRef<HTMLTableElement | null>(null);
  const setRef = useCallback(
    (node: HTMLTableElement | null) => {
      table.current = node;
      assignRef(ref, node);
    },
    [ref],
  );
  // The container is stock shadcn's own wrapper, which takes no props: it is reached through the table.
  useLayoutEffect(() => {
    const box = table.current?.parentElement;
    if (!box) return;
    box.setAttribute("data-scroll-affordance", "");
    if (scrollLabel) {
      box.tabIndex = 0;
      box.setAttribute("role", "region");
      box.setAttribute("aria-label", scrollLabel);
      box.classList.add(...SCROLL_FOCUS);
    }
    return () => {
      box.removeAttribute("data-scroll-affordance");
      if (!scrollLabel) return;
      box.removeAttribute("tabindex");
      box.removeAttribute("role");
      box.removeAttribute("aria-label");
      box.classList.remove(...SCROLL_FOCUS);
    };
  }, [scrollLabel]);
  return (
    <Table
      ref={setRef}
      className={cn(
        "[&_th]:h-auto [&_th]:bg-secondary [&_th]:px-6 [&_th]:py-3 [&_th]:text-xs [&_th]:font-medium [&_th]:text-muted-foreground",
        "[&_td]:px-6 [&_td]:py-3 [&_td]:whitespace-normal [&_td]:wrap-break-word [&_time]:whitespace-nowrap",
        className,
      )}
      {...rest}
    />
  );
}

function assignRef<T>(ref: Ref<T> | undefined, value: T | null) {
  if (typeof ref === "function") ref(value);
  else if (ref) ref.current = value;
}

/** A table row that opens something: pointer cursor and the inset keyboard focus mark. Pair it with
 *  tabIndex={0}, onClick and onKeyDown={rowKeys(...)} from ./findings. */
export const CLICKABLE_ROW = "cursor-pointer focus-visible:bg-muted/50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring";

/** A SettingRow (or any row) that opens something: the whole row is the target. Pair it with opens(). */
export const OPENS = "cursor-pointer hover:bg-muted/50 focus-visible:bg-muted/50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring";

/** The props that make a whole row a button opening `go`, on a click, Return or Space. A key pressed
 *  on a control inside the row (a ⋯ menu, a switch) stays with that control. */
export function opens(go: () => void) {
  return {
    role: "button" as const,
    tabIndex: 0,
    onClick: go,
    onKeyDown: (e: KeyboardEvent<HTMLElement>) => {
      if (e.target !== e.currentTarget || (e.key !== "Enter" && e.key !== " ")) return;
      e.preventDefault();
      go();
    },
  };
}

/** A row of kit Metrics as a grid, for three or four. Four go two by two in a window narrower than
 *  1100px, so none sits alone on a row; below 900px each figure steps down a size, and one that still
 *  does not fit ends in an ellipsis instead of overflowing its card. */
export function metricRow(count: 3 | 4): string {
  // A narrow window gives each of three figures a third of a narrow page: a seven-digit count fits a size down.
  return cn("grid gap-4 [&>*]:min-w-0 [&_b]:truncate", count === 3 ? "grid-cols-3 @max-window-narrow:[&_b]:text-2xl" : "grid-cols-4 @max-window-medium:grid-cols-2 @max-window-narrow:[&_b]:text-3xl");
}

const HEADING = {
  3: "font-heading text-base font-semibold text-foreground",
  4: "font-heading text-sm font-semibold text-foreground",
  5: "text-sm font-medium text-muted-foreground",
} as const;

/** A heading under the window toolbar: level 3 titles a panel (the size of a Card title), level 4 a
 *  part of one, level 5 a labelled section inside that part. Screens use these three for every
 *  heading below the page title. */
export function Heading({ level = 3, className, ...rest }: ComponentPropsWithRef<"h3"> & { level?: 3 | 4 | 5 }) {
  const Tag = `h${level}` as const;
  return <Tag className={cn(HEADING[level], className)} {...rest} />;
}

/** A secondary line under a cell's or a row's main text. */
export function Sub({ className, ...rest }: ComponentPropsWithRef<"span">) {
  return <span data-slot="sub" className={cn("block text-xs text-muted-foreground", className)} {...rest} />;
}

/** A small muted line of supporting text. */
export function Note({ className, ...rest }: ComponentPropsWithRef<"p">) {
  return <p data-slot="note" className={cn("text-xs text-muted-foreground", className)} {...rest} />;
}

/** A form's buttons, right-aligned in the order given: put the one primary button last. */
export function FormActions({ className, ...rest }: DivProps) {
  return <div data-slot="form-actions" className={cn("flex flex-wrap items-center justify-end gap-3", className)} {...rest} />;
}
