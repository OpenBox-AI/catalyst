import { type CSSProperties, type Dispatch, type SetStateAction, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar";
import { STATUS_SUMMARY_ARGS, useApp, useDocument } from "./app-context";
import { isAttention, isSessionList, isStatus, type SessionListEntry, type StatusDoc, type TodayEntry } from "./cli/types";
import { isBetaBuild } from "./beta";
import { readGettingStarted, updateGettingStarted } from "./getting-started";
import { readOnboardingProgress, type OnboardingMode, type OnboardingProgress } from "./onboarding-progress";
import type { MenuState } from "./platform/menu";
import { AnalyticsBanner } from "./screens/Analytics";
import { PausedBanner } from "./screens/ProtectionLifecycle";
import FindingDetail from "./screens/FindingDetail";
import Attention, { DEFAULT_ATTENTION_VIEW, type AttentionViewState } from "./screens/Attention";
import type { TimelineSelection } from "./screens/SessionActivityList";
import Activity, { DEFAULT_ACTIVITY_VIEW, type ActivityViewState } from "./screens/Activity";
import { BackupRecovery, useBackupStatus } from "./screens/BackupData";
import Finops from "./screens/Finops";
import Onboarding, { type Step as OnboardingStep } from "./screens/Onboarding";
import OnboardingReplay from "./screens/OnboardingReplay";
import Overview from "./screens/Overview";
import Protection, { protectionIndicatorOf, type ProtectionTab } from "./screens/Protection";
import { isPersonalOnly } from "./screens/EvidencePrivacy";
import Rules from "./screens/Rules";
import Session from "./screens/Session";
import Sessions, { DEFAULT_SESSIONS_LIST_STATE, type SessionsListState } from "./screens/Sessions";
import LiveNow from "./screens/LiveNow";
import Settings, { BackupSettings } from "./screens/Settings";
import Uninstall, { UninstallDiagnostics } from "./screens/Uninstall";
import { hasInstallToRemove, useSetupPrerequisites } from "./screens/setup-prerequisites";
import { Button } from "./ui/controls";
import { Page } from "./ui/layout";
import AboutWindow from "./ui/AboutWindow";
import FeaturesDirectory from "./screens/FeaturesDirectory";
import Feedback from "./ui/Feedback";
import InstallBanner from "./ui/InstallBanner";
import { ManagedEngineNotice } from "./ui/ManagedEngine";
import UpdateWindow from "./ui/UpdateWindow";
import { Callout } from "./ui/callout";
import { MenuHubContext, type MenuStatePart, createMenuHub, shortcutCommand } from "./ui/menu";
import { ErrorNote, Spinner } from "./ui/parts";
import { SECTIONS, agentsNeedingAttention, attentionLine, type Section } from "./ui/sections";
import { type TourDriveStep, startTour } from "./ui/tour";
import { HELP_TARGET, firstRunSteps, pageTourSteps, sessionTourSteps, tourTarget } from "./ui/tours";
import { AppSidebar, type LeaveGuard, type SessionTab, ShellContext, type ShellApi, type SidebarMarks, Toolbar, Window, WindowNoticesContext } from "./ui/window";
import { useTheme } from "./theme";

type SectionView = { section: Section; settingsTab?: string; protectionTab?: ProtectionTab };
/** `from` is the page that opened the chat's own page, where Back returns; without it that is Workspace. */
type View = SectionView | { section: "sessions"; session: { ref: string; fromHistory?: boolean; from?: { view: SectionView; opener: Opener | null }; tab?: SessionTab; entry?: SessionListEntry; activity?: TimelineSelection } };
type Dialog = "about" | "updates" | "feedback" | "features";

/** Below this width the sidebar is an icon rail. */
const NARROW_WINDOW = "(max-width: 900px)";

function onWidthChange(notify: () => void) {
  const query = window.matchMedia(NARROW_WINDOW);
  query.addEventListener("change", notify);
  return () => query.removeEventListener("change", notify);
}
const isNarrowWindow = () => window.matchMedia(NARROW_WINDOW).matches;
const RAIL_KEY = "catalyst.sidebar.rail";
function readRailChoice() {
  try { return window.localStorage.getItem(RAIL_KEY) === "1"; } catch { return false; }
}
function writeRailChoice(rail: boolean) {
  try { window.localStorage.setItem(RAIL_KEY, rail ? "1" : "0"); } catch { /* kept for this window only */ }
}

/**
 * shadcn's sidebar toggles itself on Cmd/Ctrl+B (a window keydown listener in the bubble phase); this
 * window hides its sidebar with ⌃⌘S instead, so that shortcut is held here, in the capture phase,
 * before it. Only propagation stops: a text field's own Ctrl+B (caret left on macOS) still runs.
 */
function holdSidebarShortcut(event: KeyboardEvent) {
  if (event.key === "b" && (event.metaKey || event.ctrlKey)) event.stopPropagation();
}

/** The visible search field ⌘F focuses; the first one when the layout cannot tell. */
function focusSearch() {
  const fields = [...document.querySelectorAll<HTMLInputElement>("input[data-search]")];
  const visible = fields.find(field => field.getClientRects().length > 0);
  const browse = document.querySelector<HTMLButtonElement>("button[data-browse-projects]");
  const collapsed = document.querySelector<HTMLButtonElement>('button[aria-controls="workspace-chat-list"][aria-expanded="false"]');
  if (!visible && browse?.getClientRects().length) browse.click();
  else if (!visible && collapsed) {
    collapsed.click();
    window.requestAnimationFrame(() => fields[0]?.focus());
  } else (visible ?? fields[0])?.focus();
}

/** The control on a page that opened a chat, by its name and its place among the page's controls of that
 *  name. A page is built again on Back, so the element itself cannot be kept. */
type Opener = { name: string; index: number; count: number };
const CONTENT = '[data-slot="window-content"]';
const controlName = (control: Element) => control.getAttribute("aria-label") ?? control.textContent ?? "";
const controlsNamed = (name: string) =>
  [...document.querySelectorAll<HTMLElement>(`${CONTENT} :is(button, a, [role="button"])`)].filter((control) => controlName(control) === name);

/** The control of the page that `target` sits in; null for one outside the page, such as in a dialog. */
function openerOf(target: EventTarget): Opener | null {
  const control = target instanceof Element ? target.closest(`${CONTENT} :is(button, a, [role="button"])`) : null;
  if (!control) return null;
  const name = controlName(control);
  const same = controlsNamed(name);
  return { name, index: same.findIndex((other) => other === control), count: same.length };
}

/** How long a page may take to show the control again after Back. */
const RETURN_WAIT_MS = 5000;

/** Puts focus back where a chat was opened: on the page's title at once, then on the control once the
 *  page shows it, unless the person has moved focus since. Returns what stops the wait. */
function returnFocus(opener: Opener | null): () => void {
  const title = document.querySelector<HTMLElement>('[data-slot="toolbar"] h1');
  title?.focus();
  const settle = () => {
    if (!opener) return true;
    if (document.activeElement !== title && document.activeElement !== document.body) return true;
    // With another number of them the list has changed (or is still loading), and the place says nothing.
    const same = controlsNamed(opener.name);
    if (same.length !== opener.count) return false;
    same[opener.index]?.focus();
    return true;
  };
  if (settle()) return () => undefined;
  const observer = new MutationObserver(() => { if (settle()) stop(); });
  const timer = window.setTimeout(() => stop(), RETURN_WAIT_MS);
  const stop = () => { observer.disconnect(); window.clearTimeout(timer); };
  observer.observe(document.body, { childList: true, subtree: true });
  return stop;
}

/** What a section's page may do to the window it is shown in, and the tabs it shows. */
interface PageActions {
  openSession: (ref: string, tab?: SessionTab, entry?: SessionListEntry) => void;
  openDecision: (ref: string, activity?: TimelineSelection) => void;
  openFinding: (finding: TodayEntry) => void;
  openProtection: (tab: ProtectionTab) => void;
  resetSessionsList: () => void;
  onUninstalled: () => void;
  onRestored?: () => void;
  sessions: [SessionsListState, Dispatch<SetStateAction<SessionsListState>>];
  attention: [AttentionViewState, Dispatch<SetStateAction<AttentionViewState>>];
  activity: [ActivityViewState, Dispatch<SetStateAction<ActivityViewState>>];
  protectionTab: [ProtectionTab, (tab: ProtectionTab) => void];
  settings: { key: string; initialTab?: string; showTab?: string };
}

/** How a tour runs: choosing the tabs its steps name (`chooseViews`), and what follows when it is
 *  finished with its last button (`onFinished`), not closed. Every tour runs over the page as it is. */
/** The page a running tour expects: a section, null for a session's page, or "follows" for one that goes
 *  where the person's clicks take it. */
type TourPlace = Section | null | "follows";
type TutorialEntry = "offer" | "getting_started" | "help";
interface RunTourOptions {
  chooseViews?: boolean;
  /** A page's own tour: it ends when the person opens another page from the sidebar, though it follows
   *  their clicks within its page (a session, a finding, a tab). */
  section?: Section;
  onShown?: () => void;
  onFinished?: () => void;
}

/** Shows the tab or segment whose trigger has `data-tour` name `name`. */
function chooseView(name: string) {
  const control = document.querySelector<HTMLElement>(tourTarget(name));
  if (control) choose(control);
}

/** Chooses the control `element` as a click does: a tab chooses itself on the press, a row or segment
 *  on the click. */
function choose(element: HTMLElement) {
  element.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true, button: 0 }));
  element.click();
}

/** The page is still reading what decides its controls: a loading placeholder in its content that is not
 *  one card's own (a card loading its rows holds back only those rows). */
export function pageLoading(): boolean {
  return [...document.querySelectorAll('[data-slot="window-content"] [data-slot="loading"]')].some((placeholder) => !placeholder.closest('[data-slot="card"]'));
}

/** How far below a header step's popover the page's content starts: as far as the popover sits below the header. */
const ROOM_GAP_PX = 16;

/** Moves the page's content down to below `popoverBottom` (a viewport y), so a popover under the page's
 *  header covers none of it; given null, puts it back. The page's own scrolling region takes the room. */
function makeRoom(popoverBottom: number | null) {
  const content = document.querySelector<HTMLElement>('[data-slot="window-content"]');
  if (!content) return;
  // The page's own top padding is part of the gap, so no empty band opens between the popover and the page.
  // The page is its `Page` (or a session's timeline), wherever it sits: never a window notice above it.
  const page = content.querySelector<HTMLElement>('[data-slot="page"], [data-slot="timeline-scroll"]');
  const inset = page ? Number.parseFloat(getComputedStyle(page).paddingTop) || 0 : 0;
  // Whole pixels, written only when they change.
  const room = popoverBottom === null ? 0 : Math.ceil(popoverBottom + ROOM_GAP_PX - inset - content.getBoundingClientRect().top);
  const next = room > 0 ? `${room}px` : "";
  if (content.style.paddingTop !== next) content.style.paddingTop = next;
}

/** Where the page's content starts, below its header and tabs (a viewport y). */
const pageTop = () => document.querySelector('[data-slot="window-content"]')?.getBoundingClientRect().top ?? null;

/** The sidebar's marks for a session's status and the decisions waiting in it. */
function marksOf(s: StatusDoc | null, waiting: number | undefined): SidebarMarks {
  const agents = agentsNeedingAttention(s);
  const indicator = protectionIndicatorOf(s);
  return {
    counts: { attention: waiting },
    // A broken, paused or changing protection outranks agents whose hooks still have to move, which outrank
    // anything else that needs attention.
    dots: {
      protection:
        indicator?.tone === "error" || s?.protection_lifecycle ? (indicator ?? undefined) : agents.length > 0 ? { tone: "warn", label: attentionLine(agents) } : (indicator ?? undefined),
    },
  };
}

/** Protection over this Mac's status. */
function ProtectionPage({ tab, onTabChange }: { tab: ProtectionTab; onTabChange: (tab: ProtectionTab) => void }) {
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus).doc;
  return status && <Protection status={status} tab={tab} onTabChange={onTabChange} standalone={status.mode === "standalone"} />;
}

/**
 * Whether a team suggestion may show: a Personal Mac in its normal window with nothing waiting or
 * uncertain. Only from what the window already reads; anything unknown (an unread or failed document,
 * `waiting` null) keeps them hidden. `busy` is setup, uninstall, a connection, a finding, a window or a tour.
 */
export function teamSuggestionsAllowed(w: { status: StatusDoc | null; statusError: string | null; waiting: number | null; reconciling: number; scan: string; busy: boolean }): boolean {
  return !w.busy && isPersonalOnly(w.status) && w.statusError === null && w.waiting === 0 && w.reconciling === 0
    && protectionIndicatorOf(w.status) === null && agentsNeedingAttention(w.status).length === 0
    && w.scan !== "running" && w.scan !== "error";
}

/** Setup runs until it is finished in this build, and again once no agent is protected any more. */
export function needsSetup(progress: OnboardingProgress | null, status: Pick<StatusDoc, "tools" | "protection_lifecycle">): boolean {
  return progress === null || (!status.protection_lifecycle && !status.tools.some((tool) => tool.governed));
}

/** A Mac already in Organization mode starts setup on that choice; any other starts on Personal. */
export function setupModeOf(status: Pick<StatusDoc, "tools" | "mode">): OnboardingMode {
  return status.mode === "cloud" && status.tools.some((tool) => tool.governed) ? "org" : "standalone";
}

/**
 * The app window: the setup wizard, always from Welcome, until its final confirmation, then the
 * sidebar and the place it points at. It answers the app menu (or, outside the app, the menu's
 * shortcuts) and tells the menu what the window shows. `setupStep` opens setup at another step, so
 * the screenshot pages can capture each one.
 */
export default function Shell({ quitting = null, setupStep: firstSetupStep = "welcome" }: { quitting?: string | null; setupStep?: OnboardingStep }) {
  const { uninstallPending, platform, documents, resetSession, setIndexRefreshEnabled, scan, attention: reconciliation } = useApp();
  // The window follows the chosen appearance on every screen, and System again once a reset clears the choice.
  useTheme();
  const rail = useSyncExternalStore(onWidthChange, isNarrowWindow);
  const [sidebarHidden, setSidebarHidden] = useState(false);
  // Collapsed to the icon rail by choice, remembered on this Mac. A narrow window holds the rail anyway.
  const [railChosen, setRailChosen] = useState(() => readRailChoice());
  const [onboarding, setOnboarding] = useState<OnboardingProgress | null>(readOnboardingProgress);
  const [completedThisWindow, setCompletedThisWindow] = useState(false);
  const [setupUninstall, setSetupUninstall] = useState(false);
  // Removal ends here, not in setup: the person removed Catalyst and may now quit and delete the app.
  // Kept in this window's session storage: removal resets the app session, which remounts the shell.
  const [removed, setRemovedState] = useState(() => readRemoved());
  const setRemoved = (value: boolean) => { writeRemoved(value); setRemovedState(value); };
  const [setupSettings, setSetupSettings] = useState(false);
  const backup = useBackupStatus(!uninstallPending);
  const [openedRestoredWorkspace, setOpenedRestoredWorkspace] = useState(false);
  const [connectionMode, setConnectionMode] = useState<OnboardingMode | null>(null);
  const prerequisites = useSetupPrerequisites(!uninstallPending, onboarding !== null);
  const backupRecovery = backup.status?.recoveryRequired === true;
  const setupRecovery = prerequisites.doc?.recovery_required === true;
  const restoredWorkspace = !uninstallPending && !backupRecovery && backup.status?.historyAvailable === true;
  // Verified setup can proceed if only the backup-status response failed.
  const checkingBackup = !uninstallPending && !!platform.backupTransfer && backup.status === null
    && !(backup.failed && prerequisites.doc?.setup_complete === true);
  const openingRestore = restoredWorkspace && !openedRestoredWorkspace && !setupRecovery;
  const lostProtection = prerequisites.doc !== null
    && !prerequisites.doc.protection_suspended
    && !prerequisites.doc.tools.some((tool) => tool.governed);
  const needsOnboarding = !uninstallPending && (backupRecovery || setupRecovery || (!restoredWorkspace
    && ((onboarding === null && prerequisites.doc?.setup_complete !== true) || (!completedThisWindow && lostProtection))));
  useEffect(() => {
    setIndexRefreshEnabled(!platform.backupTransfer || (!checkingBackup && !needsOnboarding
      && (!restoredWorkspace || prerequisites.doc?.setup_complete === true)));
  }, [platform.backupTransfer, checkingBackup, needsOnboarding, restoredWorkspace, prerequisites.doc?.setup_complete, setIndexRefreshEnabled]);
  const status = useDocument(!setupUninstall && !checkingBackup && !needsOnboarding && prerequisites.doc !== null ? STATUS_SUMMARY_ARGS : null, isStatus);
  // Keep the startup recent-sessions document subscribed as Overview mounts.
  const [view, setView] = useState<View>(uninstallPending ? { section: "settings", settingsTab: "uninstall" } : { section: "overview" });
  const restoredSessions = useDocument(restoredWorkspace && !setupRecovery && prerequisites.doc !== null
    && (openingRestore || view.section === "overview") ? ["session", "list"] : null, isSessionList);
  const restoreReadFailed = openingRestore && !!(prerequisites.error || status.error || restoredSessions.error);
  const restoreReadReady = openingRestore && !restoreReadFailed
    && !prerequisites.loading && prerequisites.doc !== null && status.doc !== null && restoredSessions.doc !== null;
  useEffect(() => {
    if (restoreReadReady) setOpenedRestoredWorkspace(true);
  }, [restoreReadReady]);
  const [sessionsState, setSessionsState] = useState<SessionsListState>(DEFAULT_SESSIONS_LIST_STATE);
  // Activity's and Decisions' tabs and filters, kept while a chat opened from them is shown.
  const [activityState, setActivityState] = useState<ActivityViewState>(DEFAULT_ACTIVITY_VIEW);
  const [attentionState, setAttentionState] = useState<AttentionViewState>(DEFAULT_ATTENTION_VIEW);
  // The control pressed last, and the one that opened the chat Back has just closed.
  const pressed = useRef<Opener | null>(null);
  const [returned, setReturned] = useState<{ opener: Opener | null } | null>(null);
  useEffect(() => (returned ? returnFocus(returned.opener) : undefined), [returned]);
  const [finding, setFinding] = useState<TodayEntry | null>(null);
  // Setup asks the usage-data question; a window that just finished it does not ask again.
  const [justOnboarded, setJustOnboarded] = useState(false);
  const [feedbackRequest, setFeedbackRequest] = useState(0);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  // Whether this build has somewhere to send feedback (a beta build always offers it): the sidebar's Send feedback row and ? menu item.
  const [feedbackOn, setFeedbackOn] = useState(false);
  useEffect(() => {
    let live = true;
    platform.feedbackEnabled().then((on) => { if (live) setFeedbackOn(on); }, () => undefined);
    return () => { live = false; };
  }, [platform]);
  const [published, setPublished] = useState<MenuStatePart>({});
  const [hub] = useState(() => createMenuHub(setPublished));
  const [menuReady, setMenuReady] = useState(false);

  const s = status.doc;
  const needsConnection = restoredWorkspace && !completedThisWindow && prerequisites.doc?.setup_complete !== true;
  const inSetup = needsOnboarding;
  const inWindow = s !== null && !inSetup && !setupUninstall && !openingRestore && connectionMode === null;
  const appOpened = useRef(false);
  useEffect(() => {
    if (!inWindow || appOpened.current) return;
    appOpened.current = true;
    platform.track("app_opened");
  }, [inWindow, platform]);
  // Setup reopened because nothing is protected: the old finish no longer counts, so protecting an
  // agent part way through cannot end setup before its last step.
  useEffect(() => {
    if (!inSetup || openingRestore || checkingBackup || backupRecovery || setupRecovery || onboarding === null) return;
    setOnboarding(null);
  }, [inSetup, openingRestore, checkingBackup, backupRecovery, setupRecovery, onboarding]);
  // Until the status is read the window cannot tell setup from the sidebar; a menu id that arrives
  // then (native replays one chosen while the window was closed) waits for it.
  const statusPending = checkingBackup ? !backup.failed
    : openingRestore ? !restoreReadFailed
    : !inSetup && connectionMode === null && s === null && status.error === null;
  const heldCommand = useRef<string | null>(null);
  const attention = useDocument(inWindow && !uninstallPending ? ["attention"] : null, isAttention);
  /** The latest session is wanted for the whole onboarding's second half. */

  const reloadProtection = status.reload;
  useEffect(() => {
    const lifecycle = platform.protectionLifecycle;
    if (!lifecycle || !inWindow) return;
    let disposed = false;
    let unsubscribe: (() => void) | undefined;
    void lifecycle.subscribe((state) => {
      if (!disposed && !state.busy) reloadProtection();
    }).then((stop) => {
      if (disposed) stop(); else unsubscribe = stop;
    }).catch(() => undefined);
    return () => { disposed = true; unsubscribe?.(); };
  }, [inWindow, platform, reloadProtection]);

  useEffect(() => {
    window.addEventListener("keydown", holdSidebarShortcut, true);
    return () => window.removeEventListener("keydown", holdSidebarShortcut, true);
  }, []);



  const screen = !inWindow ? null : "session" in view ? "session" : view.section;
  useEffect(() => {
    if (screen) platform.track("screen_viewed", { screen });
  }, [platform, screen]);

  const refreshSummary = status.reload;
  // A screen with unsaved changes (Settings) holds every move away from it until they are saved or discarded.
  const leaveGuard = useRef<LeaveGuard | null>(null);
  const guardLeave = useCallback((guard: LeaveGuard | null) => {
    leaveGuard.current = guard;
  }, []);
  const leave = (move: () => void) => {
    if (!leaveGuard.current?.(move)) move();
  };
  const connectionDefault = prerequisites.doc?.mode === "cloud" && prerequisites.doc.tools.some((tool) => tool.selected)
    ? "org" : "standalone";
  const openConnection = useCallback((mode: OnboardingMode = connectionDefault) => {
    const move = () => setConnectionMode(mode);
    if (!leaveGuard.current?.(move)) move();
  }, [connectionDefault]);
  const go = (section: Section, settingsTab?: string) => {
    // Menu commands and shortcuts share this path. Ignore them before asking about unsaved edits.
    if (platform.upcoming?.has(section) || (settingsTab && platform.upcoming?.has(settingsTab))) return;
    // Settings asked for on the tab it already shows stays as it is, unsaved changes and all.
    const staying = !("session" in view) && section === "settings" && view.section === "settings" && settingsTab === view.settingsTab;
    if (staying) goNow(section, settingsTab);
    else leave(() => goNow(section, settingsTab));
  };
  const goNow = (section: Section, settingsTab?: string) => {
    hub.clearPending();
    if (uninstallPending) {
      if (section === "settings") setView({ section, settingsTab: "uninstall" });
      return;
    }
    // Resources, Storage and Vault are Settings tabs: their sections open Settings there.
    if (section === "resources" || section === "storage" || section === "vault") setView({ section: "settings", settingsTab: section });
    else setView({ section, settingsTab });
    // Decisions asked for by name opens on what is waiting; Activity keeps its tab and filters.
    if (section === "attention" && ("session" in view || view.section !== "attention")) setAttentionState(DEFAULT_ATTENTION_VIEW);
    refreshSummary();
  };
  const toggleSidebar = useCallback(() => setSidebarHidden((hidden) => !hidden), []);

  // The tours are short, one place each, and none starts by itself: the first-run tour over Overview
  // (from Show Onboarding), the first-session tour over a session's page (offered once, and from Help),
  // and each page's own tour (from Tour This Page). Setup ends on Overview with no tour, and opening a
  // page never starts one. Every tour runs over this Mac's page as it is. A running tour records the
  // page it expects; the person leaving that page ends it.
  const [sessionTourAsked, setSessionTourAsked] = useState<TutorialEntry | null>(null);
  /** Show Onboarding: its opening screens again, then the first-run tour. */
  const [replaying, setReplaying] = useState(false);
  const [replayTourAsked, setReplayTourAsked] = useState(false);
  // `place` is the page the tour expects: a section, or null for a session's page.
  // "follows": a tour the person moves through by clicking (a session, a tab, the next page), which
  // goes wherever those clicks take the window.
  const runningTour = useRef<{ place: TourPlace; section?: Section; stop: () => void } | null>(null);
  const pageTour: Section | null = inWindow && !uninstallPending && !("session" in view) ? view.section : null;
  /** The next tour comes from the sidebar's ? button. */
  const fromHelp = useRef(false);
  /** Whether this command came from ?, which it alone answers for. */
  const takeFromHelp = () => {
    const was = fromHelp.current;
    fromHelp.current = false;
    return was;
  };
  /** A tour is up: no window of the app opens over it. */
  const [tourShown, setTourShown] = useState(false);
  /** `entry` is over, unless another tour has taken its place. */
  const tourEnded = useCallback((entry: object) => {
    if (runningTour.current === entry) runningTour.current = null;
    if (runningTour.current === null) setTourShown(false);
  }, []);
  /** Runs `steps` over the page as it is, expecting `place`. A tour started from ? gives focus back to ?
   *  however the person ends it (Done, Close, Esc, a click outside). A tour stopped because the person
   *  went elsewhere does not take focus. A finding or a window (About, Feedback, Updates) the page had
   *  open closes first: neither belongs over a tour. */
  const runTour = useCallback((steps: TourDriveStep[], place: TourPlace, options: RunTourOptions = {}) => {
    const returnToHelp = fromHelp.current;
    fromHelp.current = false;
    setFinding(null);
    setDialog(null);
    setTourShown(true);
    const entry = { place, section: options.section, stop: () => tourEnded(entry) };
    runningTour.current = entry;
    const stop = startTour(steps, {
      onShown: options.onShown,
      // A tour never opens a page itself: the person's own clicks do, and its next step waits for them.
      navigate: () => undefined,
      // An optional control may yet come while its page is still reading.
      loading: pageLoading,
      ...(options.chooseViews && { showView: chooseView }),
      makeRoom,
      // The window's own frame, which a host page may keep a strip of its own beside.
      frame: () => document.querySelector("[data-capture-root]")?.getBoundingClientRect() ?? null,
      pageTop,
      onClose: (reason) => {
        tourEnded(entry);
        if (reason === "done" && options.onFinished) return options.onFinished();
        // After driver.js has finished its own focus return, which runs once this returns.
        if (returnToHelp) window.setTimeout(() => document.querySelector<HTMLElement>(tourTarget(HELP_TARGET))?.focus(), 0);
      },
    });
    entry.stop = () => {
      stop();
      tourEnded(entry);
    };
  }, [tourEnded]);
  const runSessionTour = useCallback((entry_point: TutorialEntry) => {
    const run = readGettingStarted().sessionTour === "done" ? "replay" : "first";
    runTour(sessionTourSteps(), null, {
      chooseViews: true,
      onShown: () => platform.track("tutorial_begin", { entry_point }),
      onFinished: () => {
        updateGettingStarted({ sessionTour: "done" });
        platform.track("tutorial_complete", { entry_point, run });
      },
    });
  }, [platform, runTour]);
  /** The first-run tour's steps over Overview. `replay`: from Show Onboarding, where Getting Started may be
   *  hidden or done (its step is passed over then). */
  const overviewSteps = useCallback(
    (options: { replay?: boolean }) => firstRunSteps(platform.strings.device, options).map((step) => ({ ...step, place: "overview" })),
    [platform],
  );
  /** One app-menu command: the window answers its own ids and hands the rest to the screen. */
  const command = (id: string) => {
    if (id === "about" || id === "updates" || id === "feedback") {
      // A window of the app's never opens over a tour: the tour ends first.
      const running = runningTour.current;
      runningTour.current = null;
      running?.stop();
      if (id === "feedback") setFeedbackRequest((previous) => previous + 1);
      setDialog(id);
      return;
    }
    if (!inWindow) {
      if (id === "settings" && inSetup && platform.backupTransfer && !setupSettings && !setupUninstall && prerequisites.doc?.recovery_required !== true) {
        hub.dispatch(id);
      } else if (statusPending) heldCommand.current = id;
      return;
    }
    if (id.startsWith("section:")) {
      const section = SECTIONS.find((x) => `section:${x.key}` === id);
      if (section) go(section.key);
      return;
    }
    switch (id) {
      case "settings":
        go("settings");
        return;
      case "find":
        focusSearch();
        return;
      case "refresh":
        // Every document on screen is read again in place, so unsaved input stays; a screen that reads
        // outside the shared documents subscribes to "refresh". One no screen took is not kept.
        documents.refreshShown();
        refreshSummary();
        hub.dispatch(id);
        hub.clearPending();
        return;
      case "toggle-sidebar":
        toggleSidebar();
        return;
      // Show Onboarding (the Help menu or ?): the onboarding's opening screens, then its tours from Overview with the sidebar shown.
      case "tour:product": {
        // From ? only if the tour starts: a cancelled leave prompt leaves the next tour's origin unset.
        const returnToHelp = takeFromHelp();
        if (uninstallPending) return;
        leave(() => {
          fromHelp.current = returnToHelp;
          goNow("overview");
          setSidebarHidden(false);
          setReplaying(true);
        });
        return;
      }
      // Tour This Page: the tour of the page shown, on every page: a session's is the first-session tour.
      case "tour:page": {
        const returnToHelp = takeFromHelp();
        if (uninstallPending) return;
        if ("session" in view) {
          fromHelp.current = returnToHelp;
          if (!view.session.tab) {
            setView({ section: "sessions", session: { ...view.session, tab: "goal", fromHistory: true } });
            setSessionTourAsked("help");
          } else runSessionTour("help");
        } else if (pageTour !== null) {
          fromHelp.current = returnToHelp;
          runTour(pageTourSteps(pageTour, platform.strings), "follows", { chooseViews: true, section: pageTour });
        }
        return;
      }
      case "new-rule":
      case "choose-repository":
        // Rules answers both; from another section it opens first and takes the command as it mounts.
        leave(() => {
          goNow("rules");
          hub.dispatch(id);
        });
        return;
      default:
        if (id.startsWith("session:") && "session" in view && !view.session.tab) {
          setView({ section: "sessions", session: { ...view.session, tab: "goal", fromHistory: true } });
        }
        hub.dispatch(id);
    }
  };
  /** A tour chosen from the ? menu: the same command as the app menu's, marked as coming from ?. */
  const tourFromHelp = (id: "tour:page" | "tour:product") => {
    fromHelp.current = true;
    command(id);
  };
  const latestCommand = useRef(command);
  useEffect(() => {
    latestCommand.current = command;
  });
  // Once the status is read, a held id runs once (or is dropped, as any id is, while setup shows).
  useEffect(() => {
    const id = heldCommand.current;
    if (statusPending || id === null) return;
    heldCommand.current = null;
    latestCommand.current(id);
  }, [statusPending]);

  // The native menu: listen first, and only then send the first state, which native waits for before
  // it delivers a menu id chosen while the window was closed.
  useEffect(() => {
    const menu = platform.menu;
    if (!menu) return;
    let live = true;
    let unlisten: (() => void) | null = null;
    menu.listen((id) => latestCommand.current(id)).then(
      (off) => {
        if (!live) return off();
        unlisten = off;
        setMenuReady(true);
      },
      (e: unknown) => {
        console.error("Catalyst could not listen to the app menu", e);
        // The menu still needs its state (checked section, sidebar label) even without commands.
        if (live) setMenuReady(true);
      },
    );
    return () => {
      live = false;
      unlisten?.();
    };
  }, [platform]);

  // Without the native menu (a browser, the replay page), the window answers the menu's shortcuts.
  useEffect(() => {
    if (platform.menu) return;
    const onKey = (event: KeyboardEvent) => {
      const id = shortcutCommand(event);
      if (!id) return;
      event.preventDefault();
      latestCommand.current(id);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [platform]);

  const session = "session" in view ? view.session : null;
  const menuState: MenuState = {
    section: view.section,
    sessionOpen: session !== null || published.sessionOpen === true,
    sessionReleased: published.sessionReleased ?? session?.entry?.goal.status === "released",
    sidebarHidden,
    finopsColumns: published.finopsColumns ?? [],
  };
  const menuKey = JSON.stringify(menuState);
  useEffect(() => {
    const menu = platform.menu;
    if (!menuReady || !menu) return;
    menu.setState(JSON.parse(menuKey) as MenuState).catch((e: unknown) => console.error("Catalyst could not update the app menu", e));
  }, [platform, menuReady, menuKey]);

  const askAnalytics = !uninstallPending && !needsConnection && !justOnboarded && s?.analytics?.consent === "not_asked" && !("session" in view) && view.section === "overview";

  // The person opening a page other than the one the tour expects (a section, a session, setup again)
  // ends it unread; the tour's own moves set the page they expect before they make it.
  useEffect(() => {
    const running = runningTour.current;
    if (!running || running.place === pageTour) return;
    // A page's own tour follows the person's clicks within its page, and ends once they open another.
    if (running.place === "follows" && (running.section === undefined || (inWindow && running.section === view.section))) return;
    runningTour.current = null;
    running.stop();
  }, [pageTour, view.section, inWindow]);
  // The first-session tour, once its session's page shows.
  useEffect(() => {
    if (!sessionTourAsked || !("session" in view)) return;
    setSessionTourAsked(null);
    runSessionTour(sessionTourAsked);
  }, [sessionTourAsked, view, runSessionTour]);
  // Show Onboarding, past its screens, once the window shows Overview: the first-run tour.
  useEffect(() => {
    if (!replayTourAsked || pageTour !== "overview") return;
    setReplayTourAsked(false);
    runTour(overviewSteps({ replay: true }), "overview");
  }, [replayTourAsked, pageTour, runTour, overviewSteps]);
  useEffect(() => () => runningTour.current?.stop(), []);
  const notices = useMemo(
    () => (
      <>
        {(quitting || status.error) && (
          <div className="px-(--page-gutter) pt-3">
            {quitting && <Callout tone="warn" className="mb-0">{quitting}</Callout>}
            <ErrorNote title="Couldn’t refresh agent status" message={status.error} />
          </div>
        )}
        {needsConnection && (
          <div className="px-(--page-gutter) pt-3">
            <Callout tone="warn" title="Setup needs attention"
              action={<Button variant="secondary" size="sm" onClick={() => openConnection()}>Connect agents…</Button>}>
              Your restored history is ready. Set up your agents so Catalyst can check them on this {platform.strings.device}.
            </Callout>
          </div>
        )}
        <div className="px-(--page-gutter) pt-3 empty:hidden">
          {!uninstallPending && <PausedBanner bridge={platform.protectionLifecycle} hidden={!("session" in view) && view.section === "overview"} />}
        </div>
        <div className="px-(--page-gutter) pt-3 empty:hidden">
          <InstallBanner />
        </div>
        <div className="px-(--page-gutter) pt-3 empty:hidden">
          <ManagedEngineNotice />
        </div>
        {/* A Mac set up before setup asked about sharing is asked once, on Overview; setup asks everyone else. */}
        {askAnalytics && (
          <div className="px-(--page-gutter) pt-3">
            <AnalyticsBanner onAnswered={status.reload} />
          </div>
        )}
      </>
    ),
    [quitting, status.error, askAnalytics, status.reload, needsConnection, openConnection, platform.protectionLifecycle, platform.strings.device, uninstallPending, view],
  );

  const dialogs = (
    <>
      {dialog === "about" && <AboutWindow version={s?.cli_version ?? null} onClose={() => setDialog(null)} />}
      {dialog === "features" && <FeaturesDirectory onOpen={(section) => go(section)} onClose={() => setDialog(null)} />}
      {dialog === "feedback" && <Feedback request={feedbackRequest} mode={s?.mode} onClose={() => setDialog(null)} />}
      <UpdateWindow requested={dialog === "updates"} held={tourShown} onDone={() => setDialog((d) => (d === "updates" ? null : d))} />
    </>
  );

  if (removed) return <Removed onSetUpAgain={() => { setRemoved(false); prerequisites.reload(); }} />;

  const openSetupUninstall = <Button variant="tertiary" onClick={() => setSetupUninstall(true)}>Remove Catalyst…</Button>;
  if (setupUninstall) return <div className="h-full overflow-y-auto bg-background p-6">
    <div className="mx-auto max-w-xl space-y-6">
      <h1 className="text-xl font-semibold">Remove Catalyst</h1>
      <Uninstall onUninstalled={() => {
        setRemoved(true);
        setSetupUninstall(false);
        setCompletedThisWindow(false);
        setOnboarding(null);
        setView({ section: "overview" });
        prerequisites.reload();
      }} />
      {!uninstallPending && <Button variant="secondary" onClick={() => setSetupUninstall(false)}>Back to setup</Button>}
    </div>
  </div>;

  if (checkingBackup || openingRestore) {
    const failed = backup.failed || restoreReadFailed;
    return <div data-capture-root className="grid h-full place-items-center bg-background p-6">
      <div className="flex max-w-sm flex-col items-center gap-4 text-center">
        {failed ? <>
          <ErrorNote title={openingRestore ? "Couldn’t load your restored data" : "Couldn’t check local backup status"}
            message={openingRestore ? "Your backup is already restored. Try loading the workspace again." : "Try checking your local Catalyst data again."} />
          <Button variant="secondary" onClick={resetSession}>Retry loading</Button>
        </> : <p className="flex items-center gap-2 text-sm" role="status"><Spinner />
          {openingRestore ? "Loading your restored data…" : "Checking local Catalyst data…"}
        </p>}
      </div>
    </div>;
  }
  if (!uninstallPending && !inSetup && s === null && status.error === null) return <>{prerequisites.error && <div className="p-6"><ErrorNote message={prerequisites.error} /><Button onClick={prerequisites.reload}>Check again</Button>{openSetupUninstall}</div>}</>;

  if (inSetup && prerequisites.doc === null && !platform.backupTransfer) return <div className="p-6"><ErrorNote message={prerequisites.error} />{prerequisites.error ? <><Button onClick={prerequisites.reload}>Check again</Button>{openSetupUninstall}</> : <p>Checking prerequisites…</p>}</div>;

  if (inSetup && (setupSettings || backupRecovery) && !uninstallPending && !setupRecovery) {
    return <div data-capture-root className="flex h-full bg-background">
      <Window toolbar={<Toolbar onBack={backupRecovery ? undefined : () => setSetupSettings(false)} title="Settings"
        views={{ label: "Settings", tabs: [["general", "General"]], current: "general", onChange: () => undefined }} />}>
        {quitting && <Callout tone="warn">{quitting}</Callout>}
        <Page gap="lg">
          {backupRecovery ? <BackupRecovery onRecovered={resetSession} /> : <BackupSettings onRestored={resetSession} />}
        </Page>
      </Window>
    </div>;
  }

  // Show Onboarding's screens take the window, as setup's did; nothing in them installs or saves.
  if (replaying) return <>
    {dialogs}
    <OnboardingReplay
      onTour={() => { setReplaying(false); setReplayTourAsked(true); }}
      onClose={() => {
        const returnToHelp = fromHelp.current;
        fromHelp.current = false;
        setReplaying(false);
        if (returnToHelp) window.setTimeout(() => document.querySelector<HTMLElement>(tourTarget(HELP_TARGET))?.focus(), 0);
      }}
    />
  </>;

  if (inSetup || connectionMode !== null) {
    return (
      <div data-capture-root className="flex h-full bg-background">
        {quitting && <Callout tone="warn" className="mb-0">{quitting}</Callout>}
        <MenuHubContext.Provider value={hub}>
          <Onboarding
            discovery={connectionMode === null ? prerequisites : undefined}
            onUninstall={connectionMode === null && hasInstallToRemove(prerequisites) ? () => setSetupUninstall(true) : undefined}
            onOpenSettings={connectionMode === null && platform.backupTransfer ? () => setSetupSettings(true) : undefined}
            initialStep={connectionMode === null ? firstSetupStep : "agents"}
            initialAnalytics={connectionMode === null || s?.analytics?.consent !== "declined"}
            initialMode={connectionMode ?? (prerequisites.doc ? setupModeOf({ tools: prerequisites.doc.tools, mode: prerequisites.doc.mode ?? "standalone" }) : "standalone")}
            onBackFromAgents={connectionMode === null ? undefined : () => setConnectionMode(null)}
            onFinish={(section, mode) => {
              setCompletedThisWindow(true);
              const connecting = connectionMode !== null;
              setConnectionMode(null);
              setOnboarding({ schema_version: 2, complete: true, mode });
              prerequisites.reload();
              setJustOnboarded(true);
              setView({ section: section ?? (connecting ? "protection" : "overview") });
              if (!connecting) {
                updateGettingStarted({ started: true });
              }
              refreshSummary();
            }}
          />
        </MenuHubContext.Provider>
      </div>
    );
  }

  const openProtection = (protectionTab: ProtectionTab) =>
    leave(() => {
      setView({ section: "protection", protectionTab });
      refreshSummary();
    });
  /** The page a chat is opened from; none from Workspace, whose own state brings its list back. */
  const origin = () => ("session" in view ? view.session.from : view.section === "sessions" ? undefined : { view, opener: pressed.current });
  const openSession = (ref: string, tab?: SessionTab, entry?: SessionListEntry) => leave(() => setView({ section: "sessions", session: { ref, tab, entry, from: tab && origin(), fromHistory: !!tab && "session" in view && !view.session.tab && view.session.ref === ref } }));
  const shell: ShellApi = {
    section: view.section,
    navigate: (section: Section, settingsTab?: string) => {
      // A page's link to Activity means today's goal checks, whatever was last shown there.
      if (section === "activity") setActivityState(DEFAULT_ACTIVITY_VIEW);
      go(section, settingsTab);
    },
    openSession,
    // Settings → Safety checks is the built-in checks' home again.
    openSettings: (pane) => go("settings", pane),
    connectCodingTools: needsConnection ? openConnection : undefined,
    // Rules takes the held command as it mounts, as it takes New Rule sent from another section.
    openRule: (label) =>
      leave(() => {
        goNow("rules");
        hub.dispatch(`edit-rule:${label}`);
      }),
    newRule: () =>
      leave(() => {
        goNow("rules");
        hub.dispatch("new-rule");
      }),
    sidebarHidden,
    toggleSidebar,
    guardLeave,
    teamSuggestions: teamSuggestionsAllowed({
      status: s, statusError: status.error, waiting: attention.error === null ? attention.doc?.total_items ?? null : null,
      reconciling: reconciliation.pending.size, scan: scan.status,
      busy: !inWindow || uninstallPending || needsConnection || finding !== null || dialog !== null || tourShown,
    }),
  };
  const refreshAfterMutation = () => {
    refreshSummary();
    setSessionsState((current) => ({ ...current, focusedSessionRef: null }));
  };
  const resetSessionsList = () => setSessionsState((current) => ({ ...current, focusedSessionRef: null }));
  const onUninstalled = () => {
    setRemoved(true);
    setOnboarding(null);
    setView({ section: "overview" });
  };

  /** A section's page, with what it may do to the window. */
  const sectionPage = (section: Section, actions: PageActions) => {
    switch (section) {
      case "overview":
        return <Overview onOpenFinding={actions.openFinding} />;
      case "attention":
        return <Attention view={actions.attention} onOpen={(ref, _id, activity) => actions.openDecision(ref, activity)} onReconcile={actions.resetSessionsList} />;
      case "protection":
        if (platform.uninstall.clearDesktopState && uninstallPending && prerequisites.doc === null) return <UninstallDiagnostics onBack={() => go("settings", "uninstall")} />;
        return <ProtectionPage tab={actions.protectionTab[0]} onTabChange={actions.protectionTab[1]} />;
      case "activity":
        return <Activity view={actions.activity} onOpenFinding={actions.openFinding} />;
      case "finops":
        return <Finops />;
      case "sessions":
        return <Sessions state={actions.sessions[0]} onStateChange={actions.sessions[1]} aside={<LiveNow />} onOpen={(ref, _id, entry) => actions.openSession(ref, undefined, entry)} />;
      case "rules":
        return <Rules />;
      // Resources, Storage and Vault open as Settings tabs (goNow); a stray view of one lands there too.
      case "resources":
      case "storage":
      case "vault":
      case "settings":
        return <Settings key={actions.settings.key} initialTab={actions.settings.initialTab} showTab={actions.settings.showTab} onOpenAgents={() => actions.openProtection("agents")} onOpenHealth={() => actions.openProtection("diagnostics")} onUninstalled={actions.onUninstalled} onRestored={actions.onRestored} />;
    }
  };
  const settingsTab = "settingsTab" in view ? view.settingsTab : undefined;
  const realActions: PageActions = {
    openSession,
    openDecision: (ref, activity) => leave(() => setView({ section: "sessions", session: { ref, tab: activity ? "timeline" : "goal", activity, from: origin() } })),
    openFinding: setFinding,
    openProtection,
    resetSessionsList,
    onUninstalled,
    onRestored: resetSession,
    sessions: [sessionsState, setSessionsState],
    attention: [attentionState, setAttentionState],
    activity: [activityState, setActivityState],
    protectionTab: ["protectionTab" in view ? (view.protectionTab ?? "agents") : "agents", (protectionTab) => setView({ section: "protection", protectionTab })],
    // Opening Settings on a tab opens it afresh there.
    settings: { key: settingsTab ?? "", initialTab: settingsTab },
  };
  let body;
  if (session && !session.tab && session.entry) {
    body = <Sessions state={sessionsState} onStateChange={setSessionsState} selected={session.entry}
      onBack={() => setView({ section: "sessions" })} aside={<LiveNow />}
      onOpen={(ref, _id, entry) => openSession(ref, undefined, entry)} />;
  } else if ("session" in view) {
    const { ref, tab, entry, activity, from, fromHistory } = view.session;
    const back = () => {
      if (from) {
        setView(from.view);
        setReturned({ opener: from.opener });
      } else setView({ section: "sessions", ...(fromHistory && { session: { ref, entry } }) });
    };
    body = <Session key={ref} sessionRef={ref} entry={entry} initialTab={tab} initialActivity={activity} onBack={() => leave(back)} onChange={refreshAfterMutation} />;
  } else body = sectionPage(view.section, realActions);
  const marks = marksOf(s, attention.doc?.total_items);

  // data-capture-root marks the root a window capture reads (ui/images.ts). @container makes the window
  // the frame the toolbar's and controls' window-width variants measure.
  return (
    <ShellContext.Provider value={shell}>
      <MenuHubContext.Provider value={hub}>
        <WindowNoticesContext.Provider value={notices}>
          <SidebarProvider
            open
            onOpenChange={() => undefined}
            data-capture-root
            className="@container h-full"
            onClickCapture={(event) => { pressed.current = openerOf(event.target); }}
            onKeyDownCapture={(event) => { if (event.key === "Enter" || event.key === " ") pressed.current = openerOf(event.target); }}
            // The app's own sidebar width (224px) instead of shadcn's 16rem; the rail is 80px (w-20).
            style={{ "--sidebar-width": "var(--spacing-56)" } as CSSProperties}
          >
            {!sidebarHidden && (
              <AppSidebar
                current={view.section}
                onNavigate={(section) => go(section)}
                onRail={rail ? undefined : () => setRailChosen((chosen) => { writeRailChoice(!chosen); return !chosen; })}
                rail={rail || railChosen}
                marks={marks}
                disabled={(key) => uninstallPending && key !== "settings"}
                help={uninstallPending ? undefined : { features: () => setDialog("features"), tourPage: () => tourFromHelp("tour:page"), fullTour: () => tourFromHelp("tour:product"), ...((feedbackOn || isBetaBuild()) && { feedback: () => command("feedback") }) }}
                beta={isBetaBuild()}
                plan={uninstallPending || !status.doc ? undefined : isPersonalOnly(status.doc)
                  ? { label: "Upgrade to the Team plan", sub: "Shared rules and approvals", onOpen: () => go("settings", "upgrade") }
                  : { label: "Team plan · Manage", sub: "Manage your organization", onOpen: () => go("settings", "general") }}
              />
            )}
            <SidebarInset className="min-w-0 overflow-hidden bg-page">
              <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
                {body}
              </div>
            </SidebarInset>
            {finding && <FindingDetail findingId={finding.finding_id} entry={finding} onDone={() => setFinding(null)} />}
            {dialogs}
          </SidebarProvider>
        </WindowNoticesContext.Provider>
      </MenuHubContext.Provider>
    </ShellContext.Provider>
  );
}

const REMOVED_KEY = "catalyst.removed";
function readRemoved(): boolean {
  try { return window.sessionStorage.getItem(REMOVED_KEY) === "1"; } catch { return false; }
}
function writeRemoved(value: boolean) {
  try {
    if (value) window.sessionStorage.setItem(REMOVED_KEY, "1");
    else window.sessionStorage.removeItem(REMOVED_KEY);
  } catch {
    // Without session storage the screen still shows until the window reloads.
  }
}

/** The end of removal: what went, and Quit. Where this build cannot quit, Set up again takes its place. */
function Removed({ onSetUpAgain }: { onSetUpAgain: () => void }) {
  const { platform } = useApp();
  return (
    <main className="grid h-full place-items-center bg-background p-6">
      <section aria-labelledby="removed-title" className="flex max-w-md flex-col gap-4 text-center">
        <h1 id="removed-title" className="font-heading text-xl font-semibold">Catalyst has been removed</h1>
        <p className="text-sm text-muted-foreground">Catalyst, its checks and its history were removed from this {platform.strings.device}.</p>
        <p className="text-sm text-muted-foreground">Your network settings are back to how they were.</p>
        <div className="flex flex-wrap justify-center gap-2">
          {platform.quit && <Button onClick={() => void platform.quit?.()}>Quit</Button>}
          {!platform.quit && <Button variant="tertiary" onClick={onSetUpAgain}>Set up again</Button>}
        </div>
      </section>
    </main>
  );
}
