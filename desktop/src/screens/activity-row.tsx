import type { KeyboardEvent, MouseEvent, ReactNode } from "react";
import { cn } from "cn";
import { Button, SegmentedControl, type SegmentOption } from "../ui/controls";
import { OPENS, SettingRow, opens } from "../ui/layout";
import { Card, EmptyState } from "../ui/parts";

/** A toolbar filter as a segmented switch with its name beside it: Period, Agent, Group by. The
 *  control carries the same name for assistive technology, so the visible word is not read twice. */
export function Segmented<K extends string>({ label, options, value, onChange, tour }: { label: string; options: readonly SegmentOption<K>[]; value: K; onChange: (value: K) => void; tour?: string }) {
  return (
    <span className="inline-flex items-center gap-2 text-sm text-muted-foreground">
      <span aria-hidden="true">{label}</span>
      <SegmentedControl label={label} options={options} value={value} onChange={onChange} tour={tour} />
    </span>
  );
}

/** A row's own action (View, Decide, Details, Wrong?): pressing it never also opens the row. */
export function RowButton({ label, children, onClick, disabled }: { label?: string; children: ReactNode; onClick: () => void; disabled?: boolean }) {
  const stop = (event: MouseEvent | KeyboardEvent) => event.stopPropagation();
  return (
    <Button size="sm" variant="secondary" aria-label={label} disabled={disabled} onClick={(event) => { stop(event); onClick(); }} onKeyDown={stop}>
      {children}
    </Button>
  );
}

/**
 * One item in an Activity or Costs list: the agent's mark, a title, a line of detail (project, agent,
 * time, what matched), then its status and its action. With `onOpen` the whole row opens it too.
 */
export function EventRow({ mark, title, meta, status, action, onOpen, tour }: { mark?: ReactNode; title: ReactNode; meta?: ReactNode; status?: ReactNode; action?: ReactNode; onOpen?: () => void; tour?: string }) {
  return (
    <SettingRow
      {...(onOpen ? opens(onOpen) : {})}
      data-tour={tour}
      className={cn("items-center gap-3", onOpen && OPENS)}
      icon={mark}
      title={title}
      description={meta}
      control={status || action ? <>{status}{action}</> : undefined}
    />
  );
}

/** A list's card: its heading, and on the right one line that sums it up. */
export function ListCard({ title, summary, label, tour, children }: { title: ReactNode; summary?: ReactNode; label?: string; tour?: string; children?: ReactNode }) {
  return (
    <Card title={title} label={label} tour={tour} right={summary ? <div className="text-sm text-muted-foreground">{summary}</div> : undefined}>
      {children}
    </Card>
  );
}

/** A list with nothing in it yet: what it will hold, in a card of its own. */
export function EmptyCard({ title, children }: { title: string; children: ReactNode }) {
  return <Card><EmptyState title={title}>{children}</EmptyState></Card>;
}
