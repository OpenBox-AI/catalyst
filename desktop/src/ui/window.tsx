import { type ReactNode, createContext, useContext, useLayoutEffect, useRef, useState } from "react";
import { cn } from "cn";
import { useApp } from "../app-context";
import type { SessionListEntry } from "../cli/types";
import { Button as ShadButton } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuShortcut, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarGroupLabel,
} from "@/components/ui/sidebar";
import { CompactToolbar, Upcoming } from "./controls";
import { Icon, type IconName } from "./icons";
import { Badge, Tabs } from "./parts";
import { Wordmark } from "./logo";
import { NAV_GROUPS, SETTINGS_SECTIONS, type Section } from "./sections";
import { HELP_TARGET, pageTarget, sidebarTarget } from "./tours";

// The main window's frame: the sidebar of places, and the toolbar + content a screen renders into it.
// A screen writes
//   <Window toolbar={<Toolbar title="Sessions" views={…}><PopUp …/><SearchField …/></Toolbar>}>
//     <Page>…</Page>
//   </Window>
// and Shell draws the sidebar beside it.

/** A session page's views. */
export type SessionTab = "goal" | "timeline" | "receipts";
/** A Settings pane: general, an agent's provider (claude-code, codex, muse), safety, relay or privacy. */
export type SettingsPane = string;

/** What a screen may read or ask of the window it is shown in. */
export interface ShellApi {
  /** The place the window shows ("sessions" while a session page is open). */
  section: Section;
  /** Shows a section, or Settings. */
  navigate: (section: Section) => void;
  /** Opens a session's page on `tab` (Goal & Rules by default). A list row passes its `entry`, so the
   *  page is titled before the session is read. */
  openSession: (ref: string, tab?: SessionTab, entry?: SessionListEntry) => void;
  /** Opens Settings on `pane` (General by default). */
  openSettings: (pane?: SettingsPane) => void;
  /** Opens local device connection from a restored workspace when protection setup is still needed. */
  connectCodingTools?: (mode?: "standalone" | "org") => void;
  /** Opens Rules with the Edit Rule window of the rule labelled `label`, when the repository shown has it. */
  openRule: (label: string) => void;
  /** Opens Rules with a new rule's editor. */
  newRule?: () => void;
  sidebarHidden: boolean;
  toggleSidebar: () => void;
  /** Sets (or, with null, clears) the shown screen's hold on leaving it; one screen at a time. */
  guardLeave: (guard: LeaveGuard | null) => void;
  /** Whether a team suggestion may show now: a Personal Mac in its normal window, with nothing waiting
   *  or uncertain (no decision, protection warning, failed check, finding, dialog, tour or lost
   *  connection). Unset, as in a test rendering a screen alone, none shows. */
  teamSuggestions?: boolean;
}

/**
 * Asked before the window leaves the screen that set it, with the move to make. True holds the move:
 * the screen runs `leave` itself once it may (after its changes are saved or discarded), or never;
 * false lets it happen now.
 */
export type LeaveGuard = (leave: () => void) => boolean;

const nowhere = () => undefined;
/** A window with nowhere to go: what a screen sees when a test renders it alone. */
const DETACHED: ShellApi = { section: "overview", navigate: nowhere, openSession: nowhere, openSettings: nowhere, openRule: nowhere, sidebarHidden: false, toggleSidebar: nowhere, guardLeave: nowhere };

export const ShellContext = createContext<ShellApi>(DETACHED);
/** The window this screen is shown in. */
export const useShell = () => useContext(ShellContext);

/** The window's own notices (a quit in progress, a status error, the CLI install banner), which Window
 *  shows at the top of its content. */
export const WindowNoticesContext = createContext<ReactNode>(null);

const withShortcut = (label: string, shortcut: string | null) => shortcut ? `${label} (${shortcut})` : label;

/** Show sidebar, after room for the traffic lights the system draws over the window's top-leading corner. */
export function ShowSidebar({ onShow }: { onShow: () => void }) {
  const { sidebarShortcut } = useApp().platform.strings;
  return (
    <div data-tauri-drag-region="deep" className="flex flex-none items-center border-b bg-page pl-20">
      <ShadButton variant="ghost" size="icon-sm" aria-label="Show sidebar" title={withShortcut("Show sidebar", sidebarShortcut)} className="text-muted-foreground" onClick={onShow}>
        <Icon name="sidebar" size={16} />
      </ShadButton>
    </div>
  );
}

/**
 * A screen in the main window: its `toolbar` (a Toolbar) on top, then `children` in a region that
 * scrolls under it. With the sidebar hidden, Show sidebar sits at the toolbar's leading edge.
 */
export function Window({ toolbar, children }: { toolbar: ReactNode; children: ReactNode }) {
  const shell = useShell();
  const notices = useContext(WindowNoticesContext);
  return (
    <div data-slot="window" className="flex min-h-0 min-w-0 flex-1 flex-col">
      <div className="flex flex-none items-stretch">
        {shell.sidebarHidden && <ShowSidebar onShow={shell.toggleSidebar} />}
        <div className="min-w-0 flex-1">{toolbar}</div>
      </div>
      <div data-slot="window-content" className="min-h-0 min-w-0 flex-1 overflow-auto">
        {notices}
        {children}
      </div>
    </div>
  );
}

/** A section's views, as underline tabs on their own row under the toolbar. */
export type ViewTabs<K extends string> = {
  /** Names the tab list for assistive tech. */
  label: string;
  tabs: [K, string][];
  upcoming?: ReadonlySet<K>;
  current: K;
  onChange: (key: K) => void;
  /** Ties each tab to its panel: tabs are `${idPrefix}-tab-${key}`, panels `${idPrefix}-panel-${key}`. */
  idPrefix?: string;
  /** The product tour's name for the tab list (`data-tour`); each tab is `${tour}-${key}`. */
  tour?: string;
};

/**
 * The window toolbar: a 52px strip the window is dragged by. Leading: an optional Back button, an
 * optional icon (a session's agent logo), then the title in the heading font, truncated, with an
 * optional one-line muted subtitle for a value (a date, a count; never an explanation). Trailing,
 * as `children` and in this order: scope pop-ups, filters, search, then actions with at most one
 * primary, last. `views` adds the section's underline tabs on their own row under it. `page` is the
 * section whose page it heads: the product tour points at it (`data-tour="page-<section>"`), the one
 * control a section's page shows with or without data. A toolbar narrower than `compactBelow`
 * (its own width, so the sidebar counts) shows its segmented filters as pop-ups, so the title and
 * every control fit.
 */
export function Toolbar<K extends string>({ title, subtitle, icon, onBack, views, page, compactBelow, children }: { title: ReactNode; subtitle?: ReactNode; icon?: ReactNode; onBack?: () => void; views?: ViewTabs<K>; page?: Section; compactBelow?: number; children?: ReactNode }) {
  const header = useRef<HTMLElement>(null);
  const [compact, setCompact] = useState(false);
  useLayoutEffect(() => {
    const element = header.current;
    if (!element || compactBelow === undefined) return;
    const measure = () => {
      const width = element.getBoundingClientRect().width;
      // Nothing is measured while the page is not laid out.
      if (width > 0) setCompact(width < compactBelow);
    };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(element);
    return () => observer.disconnect();
  }, [compactBelow]);
  return (
    // "deep": a press on the title or any empty spot moves the window, and a double-click zooms it, as in a
    // Mac toolbar; buttons, tabs, pop-ups and the search field inside still take their own clicks.
    <header ref={header} data-slot="toolbar" data-tauri-drag-region="deep" data-tour={page && pageTarget(page)} className="border-b bg-page">
      <div className="flex h-13 items-center gap-3 px-(--page-gutter) @max-window-narrow:gap-2">
        {onBack && (
          <ShadButton variant="ghost" size="icon-sm" aria-label="Back" title="Back" className="-ml-2 flex-none text-muted-foreground" onClick={onBack}>
            <Icon name="prev" size={18} />
          </ShadButton>
        )}
        {icon}
        <div className="flex min-w-0 flex-1 flex-col justify-center">
          <div className="flex min-w-0 items-center gap-2">
            {/* Focusable by the app only: Back puts focus here when the row that opened a chat is gone. */}
            <h1 tabIndex={-1} className="truncate font-heading text-base font-semibold text-foreground outline-none">{title}</h1>
          </div>
          {subtitle && (
            <p data-slot="toolbar-subtitle" className="truncate text-xs text-muted-foreground">
              {subtitle}
            </p>
          )}
        </div>
        {children && <div className="flex min-w-0 flex-none items-center gap-2"><CompactToolbar value={compact}>{children}</CompactToolbar></div>}
      </div>
      {views && (
        <Tabs
          tabs={views.tabs}
          upcoming={views.upcoming}
          current={views.current}
          onChange={views.onChange}
          label={views.label}
          idPrefix={views.idPrefix}
          tour={views.tour}
          variant="underline"
          className="-mb-px px-(--page-gutter) @max-window-narrow:gap-1 @max-window-narrow:[&_[role=tab]]:px-1.5"
        />
      )}
    </header>
  );
}

/* ---------- the sidebar ---------- */

/** The current place: the brand tint, its label and icon in the brand ink. */
const CURRENT = "data-[active=true]:bg-card data-[active=true]:font-semibold data-[active=true]:text-foreground data-[active=true]:shadow-xs data-[active=true]:[&>svg]:text-foreground";
const DOT = { warn: "bg-dot-warning", error: "bg-badge-error-fg" } as const;

/** A mark beside a place: a count (Decisions waiting) or a dot with the reason for assistive tech. */
export type SidebarMarks = {
  counts: Partial<Record<Section, number>>;
  dots: Partial<Record<Section, { tone: keyof typeof DOT; label: string }>>;
};

/** What the sidebar's ? button offers: the shown page's tour, the whole onboarding and, where this
 *  build can send it, feedback (also the Send Feedback row above Settings). */
export type SidebarHelp = { features?: () => void; tourPage?: () => void; fullTour: () => void; feedback?: () => void };

/**
 * The ? button: Help, a menu of the two tours, as the app menu's Help offers them. The tour chosen
 * starts once the menu has closed and focus is back on ?: the tour's popover takes focus from there,
 * and driver.js gives it back to ? when the tour ends.
 */
function HelpMenu({ help, rail }: { help: SidebarHelp; rail: boolean }) {
  const { feedback } = useApp().platform.strings;
  const trigger = useRef<HTMLButtonElement>(null);
  const chosen = useRef<(() => void) | null>(null);
  return (
    <DropdownMenu modal={false}>
      <Tooltip>
        <TooltipTrigger asChild>
          <DropdownMenuTrigger asChild>
            {rail
              ? <ShadButton ref={trigger} variant="ghost" size="icon-sm" aria-label="Help" data-tour={HELP_TARGET} className="flex-none self-center text-sidebar-foreground">
                  <Icon name="help" size={16} />
                </ShadButton>
              : <SidebarMenuButton ref={trigger} aria-label="Help" data-tour={HELP_TARGET}>
                  <Icon name="help" />
                  <span>Help</span>
                </SidebarMenuButton>}
          </DropdownMenuTrigger>
        </TooltipTrigger>
        <TooltipContent side="right" hidden={!rail}>Help</TooltipContent>
      </Tooltip>
      <DropdownMenuContent
        side={rail ? "right" : "top"}
        align={rail ? "end" : "start"}
        className="min-w-44"
        onCloseAutoFocus={(event) => {
          const run = chosen.current;
          chosen.current = null;
          if (!run) return;
          event.preventDefault();
          trigger.current?.focus();
          run();
        }}
      >
        {help.features && <>
          <DropdownMenuItem onSelect={() => (chosen.current = help.features ?? null)}>Explore features</DropdownMenuItem>
          <DropdownMenuSeparator />
        </>}
        {help.tourPage && <DropdownMenuItem onSelect={() => (chosen.current = help.tourPage ?? null)}>Tour this page</DropdownMenuItem>}
        <DropdownMenuItem onSelect={() => (chosen.current = help.fullTour)}>Show the welcome tour</DropdownMenuItem>
        {help.feedback && <>
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={() => (chosen.current = help.feedback ?? null)}>Send feedback…<DropdownMenuShortcut>{feedback.openShortcut}</DropdownMenuShortcut></DropdownMenuItem>
        </>}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/**
 * The window's sidebar: room for the traffic lights with Hide Sidebar (⌃⌘S) on the trailing edge,
 * the sections grouped Home, Work, Policy and Machine, and Settings at the foot with the ? button (`help`)
 * beside it. In a window narrower than 900px (`rail`) it is an 80px icon rail: labels, group labels
 * and Hide Sidebar go; each place keeps its tooltip, count and dot, and ? sits under Settings.
 */
/** The plan line above Settings: Upgrade to OpenBox in Personal mode, the organization with Manage once connected. */
export interface SidebarPlan { label: string; detail?: string; /** A second line under the label, in the wide sidebar. */ sub?: string; onOpen: () => void }

export function AppSidebar({ current, onNavigate, onRail, rail, marks, disabled, help, beta, plan }: { current: Section; onNavigate: (s: Section) => void; /** Collapse to the icon rail, or expand from it; absent while a narrow window holds the rail. */ onRail?: () => void; rail: boolean; marks: SidebarMarks; disabled?: (s: Section) => boolean; help?: SidebarHelp; /** A private beta build: a BETA badge at the top. */ beta?: boolean; plan?: SidebarPlan }) {
  const { platform } = useApp();
  const { feedback } = platform.strings;
  const item = (key: Section, icon: IconName, label: string) => {
    const count = marks.counts[key];
    const dot = marks.dots[key];
    const dotId = `sidebar-dot-${key}`;
    const upcoming = platform.upcoming?.has(key);
    // Resources, Storage and Vault are Settings tabs: Settings stays current on them.
    const isCurrent = key === "settings" ? SETTINGS_SECTIONS.includes(current) : current === key;
    const button = (
      <SidebarMenuButton
        isActive={isCurrent}
        aria-current={isCurrent ? "page" : undefined}
        aria-label={count ? `${label}, ${count}` : label}
        aria-describedby={dot ? dotId : undefined}
        data-tour={sidebarTarget(key)}
        disabled={upcoming || disabled?.(key)}
        tooltip={upcoming ? undefined : { children: label, hidden: !rail }}
        className={cn(CURRENT, rail && "justify-center [&>span]:hidden")}
        onClick={() => onNavigate(key)}
      >
        <Icon name={icon} />
        <span>{label}</span>
      </SidebarMenuButton>
    );
    return (
      <SidebarMenuItem key={key}>
        {upcoming ? <Upcoming label={label} side="right" className="flex w-full">{button}</Upcoming> : button}
        {/* In the rail a count is a dot, so it never covers the icon; the button's name still carries the number. */}
        {count ? (rail
          ? !dot && <SidebarMenuBadge className="top-0 right-1"><span aria-hidden="true" className="size-2 rounded-full bg-primary" /></SidebarMenuBadge>
          : <SidebarMenuBadge className="rounded-full bg-primary px-1.5 text-primary-foreground tabular-nums peer-data-[active=true]/menu-button:text-primary-foreground">{count}</SidebarMenuBadge>) : null}
        {dot && (
          <SidebarMenuBadge className={cn(rail && "top-0 right-1")}>
            <span aria-hidden="true" className={cn("size-2 rounded-full", DOT[dot.tone])} />
            <span id={dotId} className="sr-only">{dot.label}</span>
          </SidebarMenuBadge>
        )}
      </SidebarMenuItem>
    );
  };
  return (
    <Sidebar collapsible="none" data-rail={rail ? "" : undefined} className={cn("border-r border-sidebar-border", rail && "w-20")}>
      {/* The top-left corner is the window's own buttons' strip: Collapse sits on its trailing edge, and
          in the rail Expand sits under it, so neither is ever drawn under the buttons. */}
      <div data-tauri-drag-region="deep" className="flex h-13 flex-none items-center justify-end gap-2 px-3">
        {!rail && onRail && (
          <ShadButton variant="ghost" size="icon-sm" aria-label="Collapse sidebar" title="Collapse sidebar" className="text-muted-foreground" onClick={onRail}>
            <Icon name="sidebar" size={16} />
          </ShadButton>
        )}
      </div>
      {rail ? onRail && (
        <div className="flex flex-none justify-center pb-1">
          <ShadButton variant="ghost" size="icon-sm" aria-label="Expand sidebar" title="Expand sidebar" className="text-muted-foreground" onClick={onRail}>
            <Icon name="sidebar" size={16} />
          </ShadButton>
        </div>
      ) : (
        <div className="flex flex-none items-center gap-2 px-4 pb-2">
          <Wordmark width={84} />
          {beta && <span title="Private beta"><Badge tone="brand">BETA</Badge></span>}
        </div>
      )}
      <nav aria-label="Sections" className="flex min-h-0 flex-1 flex-col">
        <SidebarContent className={cn("gap-0", rail && "[scrollbar-gutter:stable]")}>
          {NAV_GROUPS.map((group) => (
            <SidebarGroup key={group.name} className="py-1.5">
              {!rail && <SidebarGroupLabel className="h-6 text-xs font-medium text-muted-foreground">{group.name}</SidebarGroupLabel>}
              <SidebarMenu>{group.items.map((s) => item(s.key, s.icon, s.label))}</SidebarMenu>
            </SidebarGroup>
          ))}
        </SidebarContent>
        <SidebarFooter className="gap-2.5">
          {/* The plan card: Upgrade to OpenBox in Personal mode, the organisation once connected. */}
          {plan && (rail
            ? <SidebarMenu>
                <SidebarMenuItem>
                  <SidebarMenuButton aria-label={plan.detail ? `${plan.label}, ${plan.detail}` : plan.label} data-tour="sidebar-plan" tooltip={{ children: plan.label }} className="justify-center [&>span]:hidden" onClick={plan.onOpen}>
                    <Icon name="org" />
                    <span>{plan.label}</span>
                  </SidebarMenuButton>
                </SidebarMenuItem>
              </SidebarMenu>
            : <ShadButton variant="ghost" data-tour="sidebar-plan" aria-label={plan.detail ? `${plan.label}, ${plan.detail}` : plan.label} onClick={plan.onOpen}
                className="h-auto w-full justify-start gap-2.5 rounded-lg border border-sidebar-border bg-card px-3 py-2.5 text-left font-normal whitespace-normal hover:bg-sidebar-accent">
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="truncate text-sm font-semibold text-foreground">{plan.label}</span>
                  {(plan.sub ?? plan.detail) && <span className="truncate text-xs text-muted-foreground">{plan.sub ?? plan.detail}</span>}
                </span>
                <span aria-hidden="true" className="flex-none text-base text-muted-foreground">›</span>
              </ShadButton>)}
          {plan && !rail && <div aria-hidden="true" className="mx-1 h-px bg-sidebar-border" />}
          <SidebarMenu>
            {/* Send feedback, with its shortcut in the tooltip. */}
            {help?.feedback && <SidebarMenuItem>
              <SidebarMenuButton aria-label="Send feedback" tooltip={{ children: withShortcut("Send feedback", feedback.openShortcut), hidden: !rail }} className={rail ? "justify-center [&>span]:hidden" : undefined} onClick={help.feedback}>
                <Icon name="chat" />
                <span className="min-w-0 flex-1 truncate">Send feedback</span>
                {!rail && <kbd className="font-sans text-xs text-muted-foreground">{feedback.openShortcut}</kbd>}
              </SidebarMenuButton>
            </SidebarMenuItem>}
            {help && <SidebarMenuItem className={rail ? "flex justify-center" : undefined}><HelpMenu help={help} rail={rail} /></SidebarMenuItem>}
            {item("settings", "gear", "Settings")}
          </SidebarMenu>
        </SidebarFooter>
      </nav>
    </Sidebar>
  );
}
