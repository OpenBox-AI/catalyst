import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { messageOf, type CliOutcome, type CliRun } from "./cli/bridge";
import { createIndexRefresher, readsIndex } from "./cli/index-freshness";
import { isScan, type ScanDoc } from "./cli/scan";
import { isAttention, isSession, isStatus, type AttentionDoc, type AttentionGroup, type AttentionItem, type EventLine, type PageInfo, type Versioned } from "./cli/types";
import type { Platform } from "./platform/types";
import { WorkspaceStore } from "./screens/workspace/store";
import { disabledWorkspace } from "./platform/workspace";
import { clearScanSummary, persistScanSummary, readScanSummary, type LastScanSummary } from "./scan-summary";
import { hasPendingUninstall, markUninstallPending } from "./desktop-reset";
import { windowStorage } from "./memory-storage";

import { useCompilationController, type CompilationController } from "./rules/compilation";

export type RunCli = (args: string[], stdin?: Record<string, unknown>) => CliRun;
/** Status projection for every production desktop read; excludes global questions. */
export const STATUS_SUMMARY_ARGS = ["status", "--summary"];

interface AppServices {
  workspace: WorkspaceStore;
  runCli: RunCli;
  platform: Platform;
  documents: ReturnType<typeof createDocumentStore>;
  scan: ScanController;
  compilation: CompilationController;
  attention: AttentionReconciliationController;
  /** Counts finished background index refreshes; a screen that reads on its own reads again when it changes. */
  indexRevision: number;
  setIndexRefreshEnabled: (enabled: boolean) => void;
  uninstallPending: boolean;
  beginUninstall: () => void;
  resetSession: () => void;
  /** Where the session's screens keep their own choices (appearance, Costs columns, the last scan's
   *  summary): this Mac's localStorage, or a tour's example session's memory. */
  storage: Storage;
}

const Ctx = createContext<AppServices | null>(null);

function pollWhileVisible(refresh: () => void, intervalMs: number) {
  let timer: number | undefined;
  const tick = () => {
    if (document.visibilityState === "visible") refresh();
  };
  const schedule = () => {
    window.clearInterval(timer);
    if (document.visibilityState === "visible") timer = window.setInterval(tick, intervalMs);
  };
  schedule();
  document.addEventListener("visibilitychange", schedule);
  return () => {
    window.clearInterval(timer);
    document.removeEventListener("visibilitychange", schedule);
  };
}

export function AppProvider({ runCli, platform, children }: Pick<AppServices, "runCli" | "platform"> & { children: ReactNode }) {
  const [generation, setGeneration] = useState(0);
  const resetSession = useCallback(() => setGeneration((current) => current + 1), []);
  const storage = useMemo(windowStorage, []);
  return <AppSession key={generation} runCli={runCli} platform={platform} resetSession={resetSession} storage={storage} nested={false}>{children}</AppSession>;
}

const nothing = () => undefined;

/**
 * A session of its own over other services and storage, for what is rendered inside it: its own
 * document store, scans and rule compilation, with the window's session, its caches and this Mac's
 * storage untouched. It never starts an uninstall nor resets the window's session. The tours' example
 * data is shown this way; it ends when this unmounts.
 */
export function NestedSession({ runCli, platform, storage, children }: Pick<AppServices, "runCli" | "platform" | "storage"> & { children: ReactNode }) {
  const practicePlatform = useMemo(() => ({ ...platform, track: nothing, workspaceSimulation: false, workspaceSession: disabledWorkspace }), [platform]);
  return <AppSession runCli={runCli} platform={practicePlatform} resetSession={nothing} storage={storage} nested>{children}</AppSession>;
}

function AppSession({ runCli: cli, platform, resetSession, storage, nested, children }: Pick<AppServices, "runCli" | "platform" | "resetSession" | "storage"> & { nested: boolean; children: ReactNode }) {
  const [uninstallPending, setUninstallPending] = useState(() => !nested && hasPendingUninstall());
  const beginUninstall = useCallback(() => {
    if (nested) return;
    markUninstallPending();
    setUninstallPending(true);
  }, [nested]);
  const index = useMemo(() => createIndexRefresher(cli, Date.now, !platform.backupTransfer), [cli, platform.backupTransfer]);
  const runCli = index.runCli;
  // A nested session's data (the tours' example) never changes on its own, so nothing in it is read again on
  // a timer: a re-read would only redraw the same page under the tour.
  const workspace = useMemo(() => new WorkspaceStore(platform.workspaceSession), [platform.workspaceSession]);
  useEffect(() => {
    const verify = () => {
      if (!platform.workspaceSimulation && document.visibilityState === "visible") void workspace.verifyAccounts();
    };
    window.addEventListener("focus", verify);
    return () => {
      window.removeEventListener("focus", verify);
      workspace.dispose();
    };
  }, [workspace, platform.workspaceSimulation]);
  const documents = useMemo(() => createDocumentStore(runCli, { timed: !nested }), [runCli, nested]);
  const [indexRevision, setIndexRevision] = useState(0);
  useEffect(() => index.onRefreshed(() => {
    documents.reloadIndexReads();
    setIndexRevision((current) => current + 1);
  }), [index, documents]);
  const scan = useCreateScanController(runCli, storage, platform.track);
  const compilation = useCompilationController(runCli);
  const attention = useCreateAttentionReconciliationController(documents);
  useEffect(() => {
    const refresh = () => {
      if (document.visibilityState === "visible") documents.refreshForeground();
    };
    const stopPolling = nested ? () => undefined : pollWhileVisible(documents.refreshPeriodic, 60_000);
    window.addEventListener("focus", refresh);
    document.addEventListener("visibilitychange", refresh);
    return () => {
      stopPolling();
      window.removeEventListener("focus", refresh);
      document.removeEventListener("visibilitychange", refresh);
      index.setEnabled(false);
      documents.dispose();
    };
  }, [documents, index, nested]);

  return <Ctx.Provider value={{ workspace, runCli, platform, documents, scan, compilation, attention, indexRevision, setIndexRefreshEnabled: index.setEnabled, uninstallPending, beginUninstall, resetSession, storage }}>{children}</Ctx.Provider>;
}

export function useApp(): AppServices {
  const v = useContext(Ctx);
  if (!v) throw new Error("useApp outside AppProvider");
  return v;
}

/** This computer in the operating system's own word ("Mac", "PC"), as in "this Mac". */
export function useDevice(): string {
  return useApp().platform.strings.device;
}
export type ScanRunStatus = "idle" | "running" | "complete" | "error";
/** Which kind of scan last started: the standard scan, a deep scan or one with model review. */
export type ScanMode = "standard" | "model" | "deep";
/** Why the last run produced no report: it failed, or this app and CLI cannot check at all. */
export type ScanFailure = "failed" | "unavailable";

export interface ScanController {
  runId: number;
  status: ScanRunStatus;
  activeStep: string | null;
  report: ScanDoc | null;
  summary: LastScanSummary | null;
  events: EventLine[];
  error: string | null;
  /** Set with `error`: whether the run failed or the check is unavailable here. */
  failure: ScanFailure | null;
  stale: boolean;
  /** The kind of scan last started, so a retry runs the same check. */
  mode: ScanMode;
  /** A report that arrived after a newer one was already shown, by its own `scanned_at`; it was not used. */
  ignoredOlder: string | null;
  reviewedGroups: ReadonlySet<string>;
  start: (mode?: "model" | "deep") => Promise<void>;
  clear: () => void;
  markReviewed: (group: string) => void;
}

interface ScanState {
  runId: number;
  status: ScanRunStatus;
  activeStep: string | null;
  report: ScanDoc | null;
  summary: LastScanSummary | null;
  events: EventLine[];
  error: string | null;
  failure: ScanFailure | null;
  stale: boolean;
  mode: ScanMode;
  ignoredOlder: string | null;
  reviewedGroups: ReadonlySet<string>;
}

const EMPTY_SCAN: ScanState = {
  runId: 0,
  status: "idle",
  activeStep: null,
  report: null,
  summary: null,
  events: [],
  error: null,
  failure: null,
  stale: false,
  mode: "standard",
  ignoredOlder: null,
  reviewedGroups: new Set(),
};
const SCAN_FATAL = "Security Check couldn’t finish. Try again.";
const SCAN_MISMATCH = "Something in Catalyst is out of date. Update Catalyst and try again.";
/** CLI error codes that mean the check cannot run here at all, rather than that one run failed. */
const SCAN_UNAVAILABLE_CODES = new Set(["upgrade_required", "unsupported_platform", "unsupported"]);

/** Whether `next` was produced before `current`, by the reports' own run numbers (when both have one)
 *  or times, rather than arrival order. */
export function scanIsOlder(next: ScanDoc, current: ScanDoc | null): boolean {
  if (!current) return false;
  if (next.run !== undefined && current.run !== undefined) return next.run < current.run;
  const a = Date.parse(next.scanned_at);
  const b = Date.parse(current.scanned_at);
  return Number.isFinite(a) && Number.isFinite(b) && a < b;
}

function useCreateScanController(runCli: RunCli, storage: Storage, track: Platform["track"]): ScanController {
  const [state, setState] = useState<ScanState>(() => ({ ...EMPTY_SCAN, summary: readScanSummary(storage) }));
  const runningToken = useRef<number | null>(null);
  const nextRunId = useRef(0);
  const generation = useRef(0);
  /** The report on screen, for ordering a late arrival against it. */
  const shown = useRef<ScanDoc | null>(null);
  useEffect(() => () => { generation.current += 1; }, []);

  const start = useCallback(async (mode?: "model" | "deep") => {
    if (runningToken.current !== null) return;
    const token = ++generation.current;
    runningToken.current = token;
    const runId = ++nextRunId.current;
    const update = (change: (current: ScanState) => ScanState) => {
      if (generation.current === token) setState(change);
    };
    const kind: ScanMode = mode ?? "standard";
    update((current) => ({ ...current, runId, mode: kind, status: "running", activeStep: null, events: [], error: null, failure: null, ignoredOlder: null, reviewedGroups: new Set() }));
    try {
      const args = ["scan"];
      if (mode === "model") args.push("--with-checker");
      if (mode === "deep") args.push("--with-semgrep");
      const run = runCli(args);
      const events: EventLine[] = [];
      for await (const event of run.events) {
        if (event.event === "document") continue;
        const line = event as EventLine;
        events.push(line);
        update((current) => ({
          ...current,
          events: [...events],
          activeStep: line.event === "step" && typeof line.name === "string" ? line.name : current.activeStep,
        }));
      }
      const outcome = await run.done;
      if (outcome.kind === "document" && isScan(outcome.body)) {
        if (generation.current !== token) return;
        const report = outcome.body;
        track("protection_scan_completed");
        // A delayed older report never replaces the one shown: it keeps its own time and is set aside.
        if (scanIsOlder(report, shown.current)) {
          update((current) => ({ ...current, status: "complete", activeStep: null, ignoredOlder: report.scanned_at }));
          return;
        }
        shown.current = report;
        const summary = persistScanSummary(report, storage);
        update((current) => ({ ...current, status: "complete", activeStep: null, report, summary, error: null, failure: null, stale: false }));
      } else {
        const unavailable = outcome.kind === "document" || (outcome.kind === "error" && SCAN_UNAVAILABLE_CODES.has(outcome.code));
        const error = outcome.kind === "document" ? SCAN_MISMATCH : SCAN_FATAL;
        update((current) => ({ ...current, status: "error", activeStep: null, error, failure: unavailable ? "unavailable" : "failed", stale: current.report !== null }));
      }
    } catch {
      update((current) => ({ ...current, status: "error", activeStep: null, error: SCAN_FATAL, failure: "failed", stale: current.report !== null }));
    } finally {
      if (runningToken.current === token) runningToken.current = null;
    }
  }, [runCli, storage, track]);

  const clear = useCallback(() => {
    generation.current += 1;
    runningToken.current = null;
    nextRunId.current = 0;
    shown.current = null;
    let failure: unknown;
    try {
      clearScanSummary(storage);
    } catch (error) {
      failure = error;
    }
    setState(EMPTY_SCAN);
    if (failure) throw failure;
  }, [storage]);
  const markReviewed = useCallback((group: string) => {
    setState((current) => ({ ...current, reviewedGroups: new Set(current.reviewedGroups).add(group) }));
  }, []);

  return useMemo(() => ({ ...state, start, clear, markReviewed }), [state, start, clear, markReviewed]);
}

export function useScanController(): ScanController {
  return useApp().scan;
}

/** Every waiting decision of one chat, where `attention` alone previews the first few. */
export const chatDecisionsArgs = (sessionRef: string) => ["attention", "--session-ref", sessionRef];

export interface PendingAttentionReconciliation {
  group: AttentionGroup;
  item: AttentionItem;
  provider: string;
  /** Answered from the chat's full list, which holds decisions the page's preview leaves out. */
  fullList: boolean;
  status: "reconciling" | "stale";
}

export interface AttentionReconciliationController {
  pending: ReadonlyMap<string, PendingAttentionReconciliation>;
  track: (group: AttentionGroup, item: AttentionItem, provider: string, fullList: boolean) => Promise<void>;
  retry: (itemId: string) => Promise<void>;
}

function useCreateAttentionReconciliationController(documents: ReturnType<typeof createDocumentStore>): AttentionReconciliationController {
  const [pending, setPending] = useState<Map<string, PendingAttentionReconciliation>>(new Map());
  const pendingRef = useRef(pending);
  pendingRef.current = pending;

  const reconcile = useCallback(async (record: PendingAttentionReconciliation) => {
    const base = ["attention", ...(record.provider ? ["--provider", record.provider] : [])];
    const [attentionDoc, fullDoc, statusDoc, sessionDoc] = await Promise.all([
      documents.load(base, isAttention),
      record.fullList ? documents.load(chatDecisionsArgs(record.item.session_ref), isAttention) : undefined,
      documents.load(["status", "--summary"], isStatus),
      documents.load(["session", "show", "--session-ref", record.item.session_ref], isSession),
    ]);
    const lists = (doc: AttentionDoc | null) => doc?.groups.some((group) => group.items.some((item) => item.id === record.item.id)) ?? true;
    // The answer was saved, so a full list that can’t be read says nothing against it.
    const stillOpenInAttention = lists(attentionDoc) || (!!fullDoc && lists(fullDoc));
    const stillOpenInSession = sessionDoc?.questions === undefined || sessionDoc.questions.some((item) => item.id === record.item.id);
    setPending((current) => {
      if (!current.has(record.item.id)) return current;
      const next = new Map(current);
      if (attentionDoc && statusDoc && sessionDoc && !stillOpenInAttention && !stillOpenInSession) next.delete(record.item.id);
      else next.set(record.item.id, { ...record, status: "stale" });
      return next;
    });
  }, [documents]);

  const track = useCallback(async (group: AttentionGroup, item: AttentionItem, provider: string, fullList: boolean) => {
    const record: PendingAttentionReconciliation = { group, item, provider, fullList, status: "reconciling" };
    setPending((current) => new Map(current).set(item.id, record));
    await reconcile(record);
  }, [reconcile]);

  const retry = useCallback(async (itemId: string) => {
    const record = pendingRef.current.get(itemId);
    if (!record) return;
    setPending((current) => new Map(current).set(itemId, { ...record, status: "reconciling" }));
    await reconcile(record);
  }, [reconcile]);

  return useMemo(() => ({ pending, track, retry }), [pending, track, retry]);
}

export function useAttentionReconciliation(): AttentionReconciliationController {
  return useApp().attention;
}

/** A finished call with the events it streamed. */
export type Outcome = CliOutcome & { events: EventLine[] };

/** One CLI call at a time from a screen: streamed events, busy flag and a readable error. */
export function useCli() {
  const { runCli } = useApp();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [events, setEvents] = useState<EventLine[]>([]);
  // The running command's cancel, when it is one the app can cancel (`isCancellable`).
  const cancelRun = useRef<(() => void) | undefined>(undefined);

  const consume = useCallback(async (run: CliRun): Promise<Outcome | null> => {
    setBusy(true);
    setError(null);
    setEvents([]);
    cancelRun.current = run.cancel;
    const seen: EventLine[] = [];
    try {
      for await (const ev of run.events) {
        if (ev.event === "document") continue;
        const line = ev as EventLine;
        seen.push(line);
        setEvents((list) => [...list, line]);
      }
      const out = await run.done;
      if (out.kind === "error") setError(out.message || out.code);
      return Object.assign(out, { events: seen });
    } catch (e) {
      setError(messageOf(e));
      return null;
    } finally {
      if (cancelRun.current === run.cancel) cancelRun.current = undefined;
      setBusy(false);
    }
  }, []);

  const run = useCallback(
    (args: string[], stdin?: Record<string, unknown>) => consume(runCli(args, stdin)),
    [consume, runCli],
  );

  /** Stops the running command, if it is one the app can cancel; its outcome still arrives. */
  const cancel = useCallback((): void => {
    cancelRun.current?.();
  }, []);

  return { run, consume, cancel, busy, error, events, setError };
}

interface DocumentSnapshot {
  doc: Versioned | null;
  error: string | null;
  loading: boolean;
}

type Listener = () => void;
type DocumentGuard = (v: unknown) => v is Versioned;
interface DocumentEntry {
  snapshot: DocumentSnapshot;
  listeners: Map<Listener, number>;
  stopPolling?: () => void;
  guard: DocumentGuard;
  reading: boolean;
  reloadQueued: boolean;
  generation: number;
}

const IDLE: DocumentSnapshot = { doc: null, error: null, loading: false };
const LOADING: DocumentSnapshot = { ...IDLE, loading: true };
const ARG_SEPARATOR = "\u0000";
const INPUT_SEPARATOR = "\u0001";
const LIVE_DOCUMENTS = new Set(["status", "status\u0000--summary", "today", "session\u0000list", "session\u0000list\u0000--all"]);
const FOREGROUND_DOCUMENTS = new Set([...LIVE_DOCUMENTS, "doctor"]);

function documentKey(args: string[], stdin?: Record<string, unknown>): string {
  const argv = args.join(ARG_SEPARATOR);
  return stdin === undefined ? argv : `${argv}${INPUT_SEPARATOR}${JSON.stringify(stdin)}`;
}

function documentRequest(key: string): { args: string[]; stdin?: Record<string, unknown>; argvKey: string } {
  const split = key.indexOf(INPUT_SEPARATOR);
  const argvKey = split < 0 ? key : key.slice(0, split);
  if (split < 0) return { args: argvKey.split(ARG_SEPARATOR), argvKey };
  return { args: argvKey.split(ARG_SEPARATOR), stdin: JSON.parse(key.slice(split + 1)) as Record<string, unknown>, argvKey };
}

/** Share documents between the active screen and the sidebar by CLI arguments. Untimed, a reader's poll
 *  interval is not kept: documents are read when first watched and when asked to, never on a timer. */
function createDocumentStore(runCli: RunCli, { timed = true }: { timed?: boolean } = {}) {
  const entries = new Map<string, DocumentEntry>();

  function publish(entry: DocumentEntry, snapshot: DocumentSnapshot) {
    entry.snapshot = snapshot;
    for (const listener of entry.listeners.keys()) listener();
  }

  function read(key: string, entry: DocumentEntry) {
    const { args, stdin } = documentRequest(key);
    return load(args, entry.guard, stdin);
  }

  // Readers of the same CLI request share the shortest interval they requested.
  function updatePolling(key: string, entry: DocumentEntry) {
    entry.stopPolling?.();
    entry.stopPolling = undefined;
    const intervals = [...entry.listeners.values()].filter((ms) => ms > 0);
    if (!timed || intervals.length === 0) return;
    entry.stopPolling = pollWhileVisible(() => {
      if (!entry.reading) void read(key, entry);
    }, Math.min(...intervals));
  }

  function subscribe(key: string, guard: DocumentGuard, listener: Listener, pollIntervalMs: number) {
    let entry = entries.get(key);
    if (!entry) {
      entry = { snapshot: LOADING, listeners: new Map(), guard, reading: false, reloadQueued: false, generation: 0 };
      entries.set(key, entry);
    }
    const watched = entry;
    watched.listeners.set(listener, pollIntervalMs);
    if (pollIntervalMs) updatePolling(key, watched);
    if (!watched.reading && watched.snapshot === LOADING) void read(key, watched);
    return () => {
      watched.listeners.delete(listener);
      if (pollIntervalMs) updatePolling(key, watched);
      if (watched.listeners.size === 0 && !watched.reading) entries.delete(key);
    };
  }

  function reload(key: string) {
    const entry = entries.get(key);
    if (!entry?.listeners.size) return;
    if (entry.reading) entry.reloadQueued = true;
    else void read(key, entry);
  }

  function refreshDocuments(reason: "foreground" | "periodic") {
    const keys = reason === "foreground" ? FOREGROUND_DOCUMENTS : LIVE_DOCUMENTS;
    for (const [key, entry] of entries) {
      if (entry.reading || !entry.listeners.size) continue;
      if (reason === "periodic" && entry.stopPolling) continue;
      const { argvKey } = documentRequest(key);
      // Later pages keep their original snapshot while the base document refreshes.
      const review = argvKey.startsWith("review\u0000--since\u0000") && !argvKey.includes("\u0000--as-of\u0000");
      const liveList = argvKey.startsWith("session\u0000list") && !argvKey.includes("\u0000--as-of\u0000");
      const attentionList = (argvKey === "attention" || argvKey.startsWith("attention\u0000--")) && !argvKey.includes("\u0000--as-of\u0000");
      if (keys.has(argvKey) || review || liveList || attentionList || argvKey.startsWith("session\u0000show\u0000") || argvKey.startsWith("git-hooks\u0000status\u0000")) void read(key, entry);
    }
  }

  async function load<T extends Versioned>(args: string[], guard: (value: unknown) => value is T, stdin?: Record<string, unknown>): Promise<T | null> {
    const key = documentKey(args, stdin);
    const entry = entries.get(key);
    const generation = entry ? ++entry.generation : 0;
    if (entry) {
      entry.reading = true;
      entry.reloadQueued = false;
      if (!entry.snapshot.loading) publish(entry, { ...entry.snapshot, loading: true });
    }
    let doc: T | null = null;
    let error: string | null = null;
    try {
      const out = await runCli(args, stdin).done;
      if (out.kind === "document" && guard(out.body)) doc = out.body;
      else error = out.kind === "error" ? out.message || out.code : "Something in Catalyst is out of date. Update Catalyst and try again.";
    } catch (cause) {
      error = messageOf(cause);
    }
    // An explicit load can supersede a background read. Only the latest request
    // can end the loading state or publish a result to subscribers.
    if (entry && generation === entry.generation) {
      entry.reading = false;
      if (entry.listeners.size === 0) entries.delete(key);
      else if (entry.reloadQueued) void read(key, entry);
      else publish(entry, { doc: doc ?? entry.snapshot.doc, error, loading: false });
    }
    return doc;
  }

  // After the read index caught up: every shown index read once more; one already reading reads again when it ends.
  const reloadIndexReads = () => {
    for (const key of [...entries.keys()]) if (readsIndex(documentRequest(key).args)) reload(key);
  };
  const refreshForeground = () => refreshDocuments("foreground");
  const refreshPeriodic = () => refreshDocuments("periodic");
  /** Re-reads every document the window shows now (View → Refresh), not only the live ones. */
  const refreshShown = () => {
    for (const [key, entry] of entries) {
      if (entry.listeners.size && !entry.reading) void read(key, entry);
    }
  };
  const dispose = () => {
    for (const entry of entries.values()) {
      entry.generation += 1;
      entry.stopPolling?.();
    }
    entries.clear();
  };

  return { subscribe, snapshot: (key: string) => entries.get(key)?.snapshot ?? LOADING, reload, reloadArgs: (args: string[]) => reload(documentKey(args)), reloadIndexReads, load, refreshForeground, refreshPeriodic, refreshShown, dispose };
}

/** A shared CLI document with an optional polling interval while the window is visible. */
export function useDocument<T extends Versioned>(
  args: string[] | null,
  guard: (v: unknown) => v is T,
  stdin?: Record<string, unknown>,
  pollIntervalMs = 0,
) {
  const { documents } = useApp();
  const key = args ? documentKey(args, stdin) : null;
  const subscribe = useCallback(
    (listener: Listener) => key === null ? () => undefined : documents.subscribe(key, guard, listener, pollIntervalMs),
    [documents, key, guard, pollIntervalMs],
  );
  const snapshot = useCallback(() => key === null ? IDLE : documents.snapshot(key), [documents, key]);
  const { doc, error, loading } = useSyncExternalStore(subscribe, snapshot);
  const reload = useCallback(() => {
    if (key !== null) documents.reload(key);
  }, [documents, key]);
  return { doc: doc as T | null, error, loading, reload };
}

interface PageState {
  key: string;
  page: number;
  asOf: string | null;
  snapshot?: string;
}

/**
 * A paged read-only document verb. Page 1 is `base` as given and fixes the
 * snapshot time; later pages send `--page N --as-of <page 1's as_of>` so rows
 * do not shift while the user pages. A new `base` starts again at page 1.
 */
export function usePagedDocument<T extends Versioned>(
  base: string[],
  guard: (v: unknown) => v is T,
  pageOf: (doc: T) => PageInfo,
  snapshot?: { flag: string; from: (doc: T) => string | undefined },
) {
  const { documents } = useApp();
  const key = base.join(ARG_SEPARATOR);
  const [state, setState] = useState<PageState>({ key, page: 1, asOf: null });
  // Reset during render, not in an effect, so the new base is never fetched
  // with the old base's page or snapshot.
  const current = state.key === key ? state : { key, page: 1, asOf: null };
  if (current !== state) setState(current);

  let args: string[] | null = [...base];
  if (current.page > 1) {
    // Pages past 1 wait for page 1's snapshot time.
    args = current.asOf === null ? null : [
      ...base, "--page", String(current.page), "--as-of", current.asOf,
      ...(snapshot && current.snapshot ? [snapshot.flag, current.snapshot] : []),
    ];
  }
  const { doc, error } = useDocument(args, guard);

  useEffect(() => {
    if (!doc) return;
    const info = pageOf(doc);
    if (info.number !== 1) return;
    const boundary = snapshot?.from(doc);
    setState((s) => s.key === key && s.page === 1 && (s.asOf !== info.as_of || s.snapshot !== boundary)
      ? { ...s, asOf: info.as_of, snapshot: boundary } : s);
    // The page and snapshot accessors are pure. The document alone drives this.
  }, [doc]);

  const goTo = useCallback((n: number) => setState((s) => ({ ...s, page: n })), []);
  const refresh = () => {
    documents.reload(key);
    setState((s) => ({ ...s, page: 1, asOf: null, snapshot: undefined }));
  };

  return { doc, error, page: current.page, goTo, refresh };
}
