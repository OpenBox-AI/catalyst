import { type ReactNode, createContext, useContext, useRef } from "react";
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
  SidebarGroupLabel,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
} from "@/components/ui/sidebar";
import { Upcoming } from "./controls";
import { Icon, type IconName } from "./icons";
import { Badge, Tabs } from "./parts";
import { SECTIONS, type Section } from "./sections";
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
  sidebarHidden: boolean;
  toggleSidebar: () => void;
  /** Sets (or, with null, clears) the shown screen's hold on leaving it; one screen at a time. */
  guardLeave: (guard: LeaveGuard | null) => void;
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

/** Show Sidebar, after room for the traffic lights the system draws over the window's top-leading corner. */
export function ShowSidebar({ onShow }: { onShow: () => void }) {
  const { sidebarShortcut } = useApp().platform.strings;
  return (
    <div data-tauri-drag-region="deep" className="flex flex-none items-center border-b bg-page pl-20">
      <ShadButton variant="ghost" size="icon-sm" aria-label="Show Sidebar" title={withShortcut("Show Sidebar", sidebarShortcut)} className="text-muted-foreground" onClick={onShow}>
        <Icon name="sidebar" size={16} />
      </ShadButton>
    </div>
  );
}

/**
 * A screen in the main window: its `toolbar` (a Toolbar) on top, then `children` in a region that
 * scrolls under it. With the sidebar hidden, Show Sidebar sits at the toolbar's leading edge.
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
 * control a section's page shows with or without data.
 */
export function Toolbar<K extends string>({ title, subtitle, icon, onBack, views, page, children }: { title: ReactNode; subtitle?: ReactNode; icon?: ReactNode; onBack?: () => void; views?: ViewTabs<K>; page?: Section; children?: ReactNode }) {
  return (
    // "deep": a press on the title or any empty spot moves the window, and a double-click zooms it, as in a
    // Mac toolbar; buttons, tabs, pop-ups and the search field inside still take their own clicks.
    <header data-slot="toolbar" data-tauri-drag-region="deep" data-tour={page && pageTarget(page)} className="border-b bg-page">
      <div className="flex h-13 items-center gap-3 px-(--page-gutter) @max-window-narrow:gap-2">
        {onBack && (
          <ShadButton variant="ghost" size="icon-sm" aria-label="Back" title="Back" className="-ml-2 flex-none text-muted-foreground" onClick={onBack}>
            <Icon name="prev" size={18} />
          </ShadButton>
        )}
        {icon}
        <div className="flex min-w-0 flex-1 flex-col justify-center">
          <div className="flex min-w-0 items-center gap-2">
            <h1 className="truncate font-heading text-base font-semibold text-foreground">{title}</h1>
          </div>
          {subtitle && (
            <p data-slot="toolbar-subtitle" className="truncate text-xs text-muted-foreground">
              {subtitle}
            </p>
          )}
        </div>
        {children && <div className="flex min-w-0 flex-none items-center gap-2">{children}</div>}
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
const CURRENT = "data-[active=true]:bg-nav-current data-[active=true]:text-tint-brand-foreground data-[active=true]:[&>svg]:text-tint-brand-foreground";
const DOT = { warn: "bg-dot-warning", error: "bg-badge-error-fg" } as const;

/** A mark beside a place: a count (Decisions waiting) or a dot with the reason for assistive tech. */
export type SidebarMarks = {
  counts: Partial<Record<Section, number>>;
  dots: Partial<Record<Section, { tone: keyof typeof DOT; label: string }>>;
};

/** What the sidebar's ? button offers: the shown page's tour, the whole onboarding and, where this
 *  build can send it, feedback (also the Send Feedback row above Settings). */
export type SidebarHelp = { tourPage?: () => void; fullTour: () => void; feedback?: () => void };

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
            <ShadButton ref={trigger} variant="ghost" size="icon-sm" aria-label="Help" data-tour={HELP_TARGET} className={cn("flex-none text-sidebar-foreground", rail && "self-center")}>
              <Icon name="help" size={16} />
            </ShadButton>
          </DropdownMenuTrigger>
        </TooltipTrigger>
        <TooltipContent side="right">Help</TooltipContent>
      </Tooltip>
      <DropdownMenuContent
        side={rail ? "right" : "top"}
        align="end"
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
        {help.tourPage && <DropdownMenuItem onSelect={() => (chosen.current = help.tourPage ?? null)}>Tour This Page</DropdownMenuItem>}
        <DropdownMenuItem onSelect={() => (chosen.current = help.fullTour)}>Show Onboarding</DropdownMenuItem>
        {help.feedback && <>
          <DropdownMenuSeparator />
          <DropdownMenuItem onSelect={() => (chosen.current = help.feedback ?? null)}>Send Feedback…<DropdownMenuShortcut>{feedback.openShortcut}</DropdownMenuShortcut></DropdownMenuItem>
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
export function AppSidebar({ current, onNavigate, onHide, rail, marks, disabled, help, beta }: { current: Section; onNavigate: (s: Section) => void; onHide: () => void; rail: boolean; marks: SidebarMarks; disabled?: (s: Section) => boolean; help?: SidebarHelp; /** A private beta build: a BETA badge at the top. */ beta?: boolean }) {
  const { platform } = useApp();
  const { feedback, sidebarShortcut } = platform.strings;
  const groups = [...new Set(SECTIONS.map((s) => s.group))];
  const item = (key: Section, icon: IconName, label: string) => {
    const count = marks.counts[key];
    const dot = marks.dots[key];
    const dotId = `sidebar-dot-${key}`;
    const upcoming = platform.upcoming?.has(key);
    const button = (
      <SidebarMenuButton
        isActive={current === key}
        aria-current={current === key ? "page" : undefined}
        aria-label={label}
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
        {count ? <SidebarMenuBadge className={cn("tabular-nums", rail && "top-0 right-0")}>{count}</SidebarMenuBadge> : null}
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
      {/* The top-left corner stays clear for the window's traffic lights: BETA sits on the trailing edge. */}
      <div data-tauri-drag-region="deep" className="flex h-13 flex-none items-center justify-end gap-2 px-4">
        {beta && !rail && (
          <span title="Private beta">
            <Badge tone="brand">BETA</Badge>
          </span>
        )}
        {!rail && (
          <ShadButton variant="ghost" size="icon-sm" aria-label="Hide Sidebar" title={withShortcut("Hide Sidebar", sidebarShortcut)} className="text-muted-foreground" onClick={onHide}>
            <Icon name="sidebar" size={16} />
          </ShadButton>
        )}
      </div>
      <nav aria-label="Sections" className="flex min-h-0 flex-1 flex-col">
        <SidebarContent className="gap-0">
          {groups.map((group) => (
            <SidebarGroup key={group} className="py-1">
              {!rail && <SidebarGroupLabel>{group}</SidebarGroupLabel>}
              <SidebarMenu>{SECTIONS.filter((s) => s.group === group).map((s) => item(s.key, s.icon, s.label))}</SidebarMenu>
            </SidebarGroup>
          ))}
        </SidebarContent>
        {/* Send Feedback, with its shortcut. */}
        {help?.feedback && <SidebarMenu className="px-2">
          <SidebarMenuItem>
            <SidebarMenuButton aria-label="Send Feedback" tooltip={{ children: withShortcut("Send Feedback", feedback.openShortcut), hidden: !rail }} className={rail ? "justify-center [&>span]:hidden" : "pr-1 tracking-tight"} onClick={help.feedback}>
              <Icon name="chat" />
              <span className="min-w-0 flex-1 truncate">Send Feedback</span>
              {!rail && <kbd className="-ml-1 font-sans text-xs text-muted-foreground">{feedback.openShortcut}</kbd>}
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>}
        {/* Wide: Settings and ? side by side. Rail: Settings full width like every other place, ? under it. */}
        <SidebarFooter className={cn("gap-1", rail ? "flex-col" : "flex-row items-center")}>
          <SidebarMenu className={cn(!rail && "min-w-0 flex-1")}>{item("settings", "gear", "Settings")}</SidebarMenu>
          {help && <HelpMenu help={help} rail={rail} />}
        </SidebarFooter>
      </nav>
    </Sidebar>
  );
}
