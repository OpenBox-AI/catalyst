import { type ComponentPropsWithRef, type ReactNode, createContext, useContext, useEffect, useId, useRef, useState } from "react";
import { cn } from "cn";
import { Button as ShadButton } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuShortcut, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Field as ShadField, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectSeparator, SelectTrigger, SelectValue } from "@/components/ui/select";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { Icon, type IconName } from "./icons";

// The app's controls, each a thin wrapper over the stock shadcn component so screens pick a
// design-system variant by name instead of spelling classes.

/** Joins class names, dropping empty ones and letting a later Tailwind utility win over an earlier one. */
export function cx(...names: (string | false | null | undefined)[]): string {
  return cn(...names);
}

export type ButtonVariant = "primary" | "secondary" | "tertiary" | "link" | "danger" | "danger-secondary";
export type ButtonSize = "sm" | "md" | "lg";

/** A short hint over one control, on hover and keyboard focus: what pressing it will do or cost. */
export function Hint({ text, children, side = "top" }: { text: string; children: ReactNode; side?: "top" | "right" | "bottom" }) {
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>{children}</TooltipTrigger>
        <TooltipContent side={side}>{text}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  );
}

/** The wrapper receives hover and keyboard focus because the disabled control cannot. */
export function Upcoming({ label, children, side = "top", className }: { label: string; children: ReactNode; side?: "top" | "right" | "bottom"; className?: string }) {
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <div role="group" aria-label={label} aria-disabled="true" tabIndex={0}
            className={cn("inline-flex cursor-not-allowed rounded-md focus-visible:outline-2 focus-visible:outline-ring", className)}>
            {children}
          </div>
        </TooltipTrigger>
        <TooltipContent side={side}>Upcoming</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  );
}

const BUTTON_VARIANT = {
  primary: "default",
  secondary: "outline",
  tertiary: "ghost",
  link: "link",
  danger: "destructive",
  "danger-secondary": "outline",
} as const satisfies Record<ButtonVariant, string>;

const BUTTON_SIZE = { sm: "sm", md: "default", lg: "lg" } as const satisfies Record<ButtonSize, string>;

/**
 * The design system's button. One primary per view, everything else secondary or tertiary;
 * the danger variants are only for actions that stop or delete. A pressed toggle passes
 * aria-pressed. Controls sitting beside a text field use the default md size to match its height.
 */
export function Button({ variant = "secondary", size = "md", className, type = "button", ...rest }: ComponentPropsWithRef<"button"> & { variant?: ButtonVariant; size?: ButtonSize }) {
  return (
    <ShadButton
      type={type}
      variant={BUTTON_VARIANT[variant]}
      size={BUTTON_SIZE[size]}
      className={cn(variant === "danger-secondary" && "text-tint-error-foreground hover:text-badge-error-fg", className)}
      {...rest}
    />
  );
}

export type SegmentOption<K extends string> = { value: K; label: ReactNode; count?: number; /** Shown but not choosable. */ disabled?: boolean };

/** Radix reads "" as "nothing chosen", so an empty-string option is carried under this key instead. */
const EMPTY_OPTION = "openbox:empty-option";
const toItem = (value: string) => (value === "" ? EMPTY_OPTION : value);

/** The arrow keys of the radio pattern: each moves to, and chooses, the next or previous option. */
const ARROW_STEP: Record<string, 1 | -1> = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 };

/** Mutually exclusive choices drawn as one switch, for filters and modes; the chosen one is marked,
 *  and a null value means nothing is chosen yet. Any string is an option value, "" included.
 *  Choosing the current option again reports it again (a screen may treat that as a reset) and it
 *  stays chosen: the control never un-chooses.
 *  It is a radio group, and behaves as one: an arrow key moves to the next or previous option,
 *  wrapping, and chooses it. Radix's roving focus moves focus; this reports the choice.
 *  Drawn as the design system's segmented switch: a secondary track with the chosen option raised. */
export function SegmentedControl<K extends string>({ label, options, value, onChange, wide, disabled, tour }: { label: string; options: readonly SegmentOption<K>[]; value: K | null; onChange: (value: K) => void; wide?: boolean; disabled?: boolean; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  function chooseByArrow(index: number, key: string) {
    const step = ARROW_STEP[key];
    if (disabled || step === undefined || options.length === 0) return;
    // A disabled option is passed over, as the radio pattern skips it.
    for (let i = 1; i < options.length; i++) {
      const next = options[(index + step * i + options.length * options.length) % options.length];
      if (next && !next.disabled) return onChange(next.value);
    }
  }
  return (
    <ToggleGroup
      type="single"
      size="sm"
      spacing={0.5}
      aria-label={label}
      data-tour={tour}
      value={value === null ? "" : toItem(value)}
      // Radix reports "" when the chosen item is pressed again: that is a repeat of the current choice.
      onValueChange={(next) => {
        if (next === "") {
          if (value !== null) onChange(value);
          return;
        }
        const picked = options.find((option) => toItem(option.value) === next);
        if (picked) onChange(picked.value);
      }}
      disabled={disabled}
      className={cn("max-w-full overflow-x-auto rounded-md border bg-secondary p-0.5", wide && "flex w-full")}
    >
      {options.map((option, index) => (
        <ToggleGroupItem
          key={toItem(option.value)}
          value={toItem(option.value)}
          disabled={option.disabled}
          data-tour={tour ? `${tour}-${toItem(option.value)}` : undefined}
          onKeyDown={(event) => chooseByArrow(index, event.key)}
          className={cn(
            "rounded-sm px-3 font-semibold text-muted-foreground hover:bg-transparent hover:text-secondary-foreground disabled:text-muted-foreground",
            "data-[state=on]:bg-background data-[state=on]:text-foreground data-[state=on]:shadow-xs",
            wide && "flex-1",
          )}
        >
          {option.label}
          {option.count !== undefined && (
            <>
              {/* The space keeps the accessible name "Codex 17", not "Codex17". */}
              {" "}
              <span className="font-mono text-xs text-muted-foreground">{option.count}</span>
            </>
          )}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  );
}

/** One option of a ChoiceGroup: a label, and on a card a line under it and an icon. */
export type ChoiceOption<K extends string> = { value: K; label: ReactNode; description?: ReactNode; icon?: IconName };

/**
 * One choice from a few, shown all at once: as pills (a service to pick) or as cards with a line
 * each (a kind of account). Single choice, like a SegmentedControl; pressing the chosen one again
 * keeps it chosen.
 */
export function ChoiceGroup<K extends string>({ label, options, value, onChange, look = "pill", disabled, className }: { label: string; options: readonly ChoiceOption<K>[]; value: K; onChange: (value: K) => void; look?: "pill" | "card"; disabled?: boolean; className?: string }) {
  return (
    <ToggleGroup
      type="single"
      spacing={2}
      aria-label={label}
      value={toItem(value)}
      onValueChange={(next) => {
        const picked = options.find((option) => toItem(option.value) === next);
        onChange(picked ? picked.value : value);
      }}
      disabled={disabled}
      className={cn(look === "card" ? "grid w-full gap-2 sm:grid-cols-2" : "flex w-full flex-wrap gap-2", className)}
    >
      {options.map((option) => (
        <ToggleGroupItem
          key={toItem(option.value)}
          value={toItem(option.value)}
          className={cn(
            "border bg-card text-secondary-foreground hover:bg-muted/50 hover:text-foreground",
            "data-[state=on]:border-primary data-[state=on]:bg-tint-brand data-[state=on]:text-primary",
            look === "card"
              ? "h-auto items-start justify-start gap-3 rounded-lg px-3 py-2.5 text-left whitespace-normal data-[state=on]:ring-1 data-[state=on]:ring-primary"
              : "h-8 rounded-full px-3.5 font-normal data-[state=on]:font-semibold",
          )}
        >
          {option.icon && <Icon name={option.icon} size={18} className="mt-0.5" />}
          {look === "card" ? (
            <span className="flex flex-col">
              <span className="text-sm font-semibold text-foreground">{option.label}</span>
              {option.description && <span className="text-xs font-normal text-muted-foreground">{option.description}</span>}
            </span>
          ) : option.label}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  );
}

/** How long typing must pause before a search reports what was typed. */
export const SEARCH_DELAY_MS = 250;

/**
 * A screen's search field, for its toolbar: placeholder "Search", results as you type (reported once
 * typing pauses for 250ms; clearing reports at once), and `data-search`, so ⌘F (Edit → Find…)
 * focuses it. 224px wide (160px in a compact toolbar), 128px in a window narrower than 900px. With `fold` it folds to its
 * magnifier there instead, and opens when focused (by a click or ⌘F), staying open while it holds a
 * search. `value` is the search the screen applies; setting it (to "" for a reset) updates the field.
 */
export function SearchField({ value, onChange, fold, label = "Search", className, tour }: { value: string; onChange: (value: string) => void; fold?: boolean; label?: string; className?: string; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  const compact = useContext(CompactToolbar);
  const [text, setText] = useState(value);
  const [applied, setApplied] = useState(value);
  if (applied !== value) {
    setApplied(value);
    setText(value);
  }
  const timer = useRef<number | undefined>(undefined);
  const report = useRef(onChange);
  useEffect(() => {
    report.current = onChange;
  }, [onChange]);
  useEffect(() => () => window.clearTimeout(timer.current), []);

  function edit(next: string) {
    setText(next);
    window.clearTimeout(timer.current);
    if (next === "") report.current("");
    else timer.current = window.setTimeout(() => report.current(next), SEARCH_DELAY_MS);
  }

  return (
    <div
      data-tour={tour}
      className={cn(
        "relative flex-none",
        compact ? "w-40" : "w-56",
        // Folded, the box holds the whole field (its icon's padding and its border), so nothing beside it
        // is overlapped.
        fold ? cn("transition-[width] motion-reduce:transition-none @max-window-narrow:w-9 @max-window-narrow:focus-within:w-40", text && "@max-window-narrow:w-40") : "@max-window-narrow:w-32",
        className,
      )}
    >
      <Icon name="search" size={16} className="pointer-events-none absolute top-1/2 left-2 -translate-y-1/2 text-muted-foreground" />
      <Input
        data-search
        type="search"
        aria-label={label}
        placeholder="Search"
        value={text}
        onChange={(e) => edit(e.target.value)}
        className={cn("h-8 pl-8", fold && "@max-window-narrow:cursor-pointer @max-window-narrow:focus:cursor-text", fold && !text && "@max-window-narrow:not-focus:pr-0")}
      />
    </div>
  );
}

export type PopUpItem = { value: string; label: string; disabled?: boolean };

/** True inside a toolbar too narrow for its segmented filters (Toolbar's `compactBelow`). */
export const CompactToolbar = createContext(false);

/** Radix Select keeps "" for "nothing chosen", so the trailing item is carried under this value. */
const OTHER = "openbox:other";

/**
 * A pop-up button (stock shadcn Select, small) for a filter or a choice, named by `label`. Items are
 * strings or {value, label}. `other` adds a last item after a separator, such as "Add repository…",
 * that calls `onOther` instead of choosing.
 */
export function PopUp({ value, onChange, items, label, other, onOther, className, disabled, tour }: { value: string; onChange: (value: string) => void; items: readonly (PopUpItem | string)[]; label: string; other?: string; onOther?: () => void; className?: string; disabled?: boolean; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  const list = items.map((i) => (typeof i === "string" ? { value: i, label: i } : i));
  return (
    <Select value={value} disabled={disabled} onValueChange={(v) => (v === OTHER ? onOther?.() : onChange(v))}>
      <SelectTrigger size="sm" aria-label={label} data-tour={tour} className={cn("min-w-0", className)}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {list.map((i) => (
          <SelectItem key={i.value} value={i.value} disabled={i.disabled}>
            {i.label}
          </SelectItem>
        ))}
        {other && (
          <>
            <SelectSeparator />
            <SelectItem value={OTHER}>{other}</SelectItem>
          </>
        )}
      </SelectContent>
    </Select>
  );
}

/** One action in a RowMenu, or "-" for a separator. */
export type RowAction = { label: string; description?: string; shortcut?: string; destructive?: boolean; disabled?: boolean; onSelect?: () => void } | "-";

/**
 * A ⋯ button (shadcn DropdownMenu) holding a row's or a toolbar's actions, named `label` (More by
 * default). A press on it never reaches the row it sits in, so it does not also open the row.
 */
export function RowMenu({ items, label = "More", outline, text, icon = "more" }: { items: readonly RowAction[]; label?: string; outline?: boolean; /** A visible label on the button, beside its icon; the menu then reads as an action rather than "more". */ text?: string; icon?: IconName }) {
  const descriptionId = useId();
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild>
        <ShadButton
          variant={outline || text ? "outline" : "ghost"}
          size={text ? "sm" : "icon-sm"}
          aria-label={label}
          title={label}
          onClick={(e) => e.stopPropagation()}
          onPointerDown={(e) => e.stopPropagation()}
          onKeyDown={(e) => e.stopPropagation()}
        >
          <Icon name={text ? icon : "more"} size={16} />
          {text}
        </ShadButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-44" onClick={(e) => e.stopPropagation()}>
        {items.map((item, i) =>
          item === "-" ? (
            <DropdownMenuSeparator key={i} />
          ) : (
            <DropdownMenuItem key={i} variant={item.destructive ? "destructive" : "default"} disabled={item.disabled} onSelect={item.onSelect}
              aria-label={item.description ? item.label : undefined} aria-describedby={item.description ? `${descriptionId}-${i}` : undefined} textValue={item.label}>
              {item.description ? (
                <span className="flex flex-col">
                  <span>{item.label}</span>
                  <span id={`${descriptionId}-${i}`} className="text-xs text-muted-foreground">{item.description}</span>
                </span>
              ) : item.label}
              {item.shortcut && <DropdownMenuShortcut>{item.shortcut}</DropdownMenuShortcut>}
            </DropdownMenuItem>
          ),
        )}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** A label above one control, with an optional hint below. The control carries the matching id.
 *  A className sizes the field itself, e.g. in a wrapping row of filters. */
export function Field({ label, htmlFor, hint, className, children }: { label?: ReactNode; htmlFor?: string; hint?: ReactNode; className?: string; children: ReactNode }) {
  return (
    <ShadField className={cn("gap-1.5", className)}>
      {label && <FieldLabel htmlFor={htmlFor}>{label}</FieldLabel>}
      {children}
      {hint && <FieldDescription>{hint}</FieldDescription>}
    </ShadField>
  );
}
