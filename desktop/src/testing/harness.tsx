import { render } from "@testing-library/react";
import type { ReactElement } from "react";
import { vi } from "vitest";
import { AppProvider } from "../app-context";
import { createBridge, type CliTransport } from "../cli/bridge";
import type { StatusDoc } from "../cli/types";
import { macosStrings } from "../platform/macos/strings";
import type { AgentDownload, Platform, SetupPrerequisites, SetupState } from "../platform/types";
import { disabledWorkspace } from "../platform/workspace";
import { ShellContext, type ShellApi } from "../ui/window";
import { checkedTransport } from "./allow-list";

/** A window whose every request is a mock, for a screen rendered alone. */
export function fakeShell(over: Partial<ShellApi> = {}): ShellApi {
  return { section: "overview", navigate: vi.fn(), openSession: vi.fn(), openSettings: vi.fn(), openRule: vi.fn(), newRule: vi.fn(), sidebarHidden: false, toggleSidebar: vi.fn(), guardLeave: vi.fn(), ...over };
}

/** `ui` inside `shell`, as the app window shows a screen. */
export const inShell = (ui: ReactElement, shell: ShellApi) => <ShellContext.Provider value={shell}>{ui}</ShellContext.Provider>;

export interface Reply {
  lines: string[];
  code?: number;
  stderr?: string;
}

type Route = Reply | Reply[] | ((stdin: string | undefined) => Reply);

/** One versioned document line. */
export const doc = (o: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...o });
/** One versioned event line. */
export const ev = (event: string, o: Record<string, unknown> = {}) => JSON.stringify({ schema_version: 1, event, ...o });
export const ok = (o: Record<string, unknown> = {}): Reply => ({ lines: [ev("result", { ok: true, ...o })] });
export const fail = (code: string, message: string): Reply => ({ lines: [ev("error", { code, message })], code: 1 });
/** The snapshot time the CLI goldens freeze their pages at. */
export const AS_OF = "2026-11-09T15:04:00Z";
/** Page metadata as the CLI prints it: `number` of `total` items, 10 per page, frozen at AS_OF. */
export const pageInfo = (total: number, number = 1, size = 10) => ({ number, size, total, pages: Math.max(1, Math.ceil(total / size)), as_of: AS_OF });
/** A `session list` reply: these sessions as one page of `page`. */
export const sessionList = (sessions: Record<string, unknown>[], page = pageInfo(sessions.length)): Reply => ({ lines: [doc({ sessions, page })] });
/** The report a `--no-ingest` read carries when no ingest has run within the CLI's freshness window. */
export const STALE_INDEX = { stale: true, as_of: AS_OF };
/** An `index refresh` reply: one ingest ran. */
export const indexRefreshed: Reply = { lines: [doc({ ran: true, took_ms: 40, heartbeat_at: AS_OF })] };
/** A CLI that speaks another schema major. */
export const mismatch: Reply = { lines: [JSON.stringify({ schema_version: 2, event: "result", ok: true })] };

/** A route key: the joined argv without `--no-ingest`, which changes only how the CLI reads its index. */
const routeKey = (args: string[]) => args.filter((arg) => arg !== "--no-ingest").join(" ");

/**
 * A scripted CLI keyed by the joined argv, `--no-ingest` aside. An array route
 * answers in order and repeats its last reply. `hold(key)` keeps a call running
 * until released, to observe the busy state.
 */
export function fakeCli(routes: Record<string, Route>) {
  const calls: { args: string[]; stdin?: string; signal?: AbortSignal }[] = [];
  type Gate = { wait: Promise<void>; when: "beforeOutput" | "afterOutput" };
  const held = new Map<string, Gate>();
  const heldCalls = new Map<string, Gate>();
  const used = new Map<string, number>();
  // Answers any argv; the administrator step reaches it through run_admin, which has no allow-list.
  const adminTransport: CliTransport = {
    async run(args, stdin, onLine, signal) {
      const key = routeKey(args);
      const callIndex = calls.filter((call) => routeKey(call.args) === key).length;
      // The cancel handle a cancellable command runs under (`isCancellable`), for tests that cancel it.
      calls.push({ args, ...(stdin === undefined ? {} : { stdin }), ...(signal ? { signal } : {}) });
      // Most screen fixtures predate the bounded status projection. Production
      // always asks for --summary; legacy fixture data remains a valid reply.
      const route = routes[key] ?? (key === "status --summary" ? routes.status : undefined);
      if (route === undefined) throw new Error(`unexpected CLI call: ${key}`);
      let reservedReply: Reply | undefined;
      if (Array.isArray(route)) {
        const n = used.get(key) ?? 0;
        used.set(key, n + 1);
        reservedReply = route[Math.min(n, route.length - 1)] as Reply;
      }
      const gate = heldCalls.get(`${key}#${callIndex}`) ?? held.get(key);
      if (gate?.when === "beforeOutput") await gate.wait;
      let reply: Reply;
      if (typeof route === "function") reply = route(stdin);
      else if (Array.isArray(route)) reply = reservedReply as Reply;
      else reply = route;
      for (const l of reply.lines) onLine(l);
      if (gate?.when === "afterOutput") await gate.wait;
      return { code: reply.code ?? 0, stderr: reply.stderr ?? "" };
    },
  };
  // What run_cli would accept: the Rust bridge refuses anything else before a process starts.
  const transport = checkedTransport(adminTransport);
  return {
    transport,
    adminTransport,
    calls,
    routes,
    hold(key: string, when: "beforeOutput" | "afterOutput" = "beforeOutput") {
      let release!: () => void;
      held.set(key, { wait: new Promise<void>((r) => (release = r)), when });
      return () => {
        held.delete(key);
        release();
      };
    },
    holdCall(key: string, callIndex: number) {
      let release!: () => void;
      const heldKey = `${key}#${callIndex}`;
      heldCalls.set(heldKey, { wait: new Promise<void>((resolve) => (release = resolve)), when: "beforeOutput" });
      return () => {
        heldCalls.delete(heldKey);
        release();
      };
    },
    argsOf: () => calls.map((c) => c.args.join(" ")),
  };
}

export type FakeCli = ReturnType<typeof fakeCli>;

/** The notifications choice as `notify.rs` keeps it: saved by `setEnabled`, read back by `enabled`. */
export function fakeNotifications(initial = true) {
  let on = initial;
  return {
    enabled: vi.fn(async () => on),
    setEnabled: vi.fn(async (enabled: boolean) => {
      on = enabled;
    }),
    openSettings: vi.fn(async () => undefined),
  };
}

export function fakeAgentDownloads() {
  const views = new Map<string, AgentDownload>();
  const listeners = new Set<(view: AgentDownload) => void>();
  const emit = (view: AgentDownload) => {
    views.set(view.provider, view);
    listeners.forEach((listener) => listener(view));
    return view;
  };
  const bridge = {
    snapshots: async () => [...views.values()],
    subscribe: async (listener: (view: AgentDownload) => void) => {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
    start: vi.fn(async (provider: string) => emit({ phase: "downloading", provider, received: 0, total: 350_000_000 })),
    cancel: vi.fn(async (provider: string) => { emit({ phase: "cancelled", provider, received: 0, total: 350_000_000 }); }),
  };
  return { bridge, emit };
}

export function fakePlatform(cli: FakeCli, overrides: Partial<Platform> = {}): Platform {
  const admin = createBridge({
    run: (args, stdin, onLine) => cli.adminTransport.run(["admin-apply", "--plan", ...args], stdin, onLine),
  });
  return {
    strings: macosStrings,
    workspaceSession: disabledWorkspace,
    setupPrerequisites: vi.fn(async () => {
      const route = cli.routes["setup prerequisites"] ?? cli.routes["status --summary"] ?? cli.routes.status;
      const reply = typeof route === "function" ? route(undefined) : Array.isArray(route) ? route[0] : route;
      const body = reply?.lines[0] ? JSON.parse(reply.lines[0]) as SetupPrerequisites : { tools: STATUS.tools, checker_options: [] };
      return { ...body, checker_options: body.checker_options ?? [] };
    }),
    setupStatus: vi.fn(async () => ({ phase: "idle" as const, message: "" })),
    finishOnboarding: vi.fn(async (request) => ({ phase: "complete" as const, message: "", mode: request.mode })),
    cancelSetup: vi.fn(async () => ({ phase: "rolled_back" as const, message: "Restored." })),
    retrySetupRecovery: vi.fn(async () => ({ phase: "rolled_back" as const, message: "Restored." })),
    removeSetupAdminHooks: vi.fn(async () => ({ phase: "rolled_back" as const, message: "Removed." })),
    onSetupState: vi.fn(async (_listener: (state: SetupState) => void) => () => undefined),
    openUrl: vi.fn(async () => undefined),
    runAdmin: (plan) => admin.runCli([plan]),
    adminReadiness: vi.fn(async () => ({ ready: true, reason: null })),
    uninstall: { clearDesktopState: vi.fn(async () => undefined) },
    notifications: fakeNotifications(),
    installStatus: vi.fn(async () => null),
    onInstallStatus: vi.fn(async () => () => undefined),
    useBundledCli: vi.fn(async () => ({ report: null, error: null, reinit_errors: [] })),
    chooseFolder: vi.fn(async () => null),
    updatePhase: vi.fn(async () => ({ phase: "idle" as const })),
    onUpdatePhase: vi.fn(() => () => undefined),
    updateChoose: vi.fn(async () => undefined),
    updateClose: vi.fn(async () => undefined),
    updateInstall: vi.fn(async () => undefined),
    track: vi.fn(),
    feedbackEnabled: vi.fn(async () => false),
    sendFeedback: vi.fn(async () => undefined),
    takeFeedbackCapture: vi.fn(async () => null),
    captureScreenArea: vi.fn(async () => null),
    screenCaptureAllowed: vi.fn(async () => true),
    ...overrides,
  };
}

export function renderWith(ui: ReactElement, cli: FakeCli, platform: Platform = fakePlatform(cli)) {
  const bridge = createBridge(cli.transport);
  const result = render(
    <AppProvider runCli={bridge.runCli} platform={platform}>
      {ui}
    </AppProvider>,
  );
  return { ...result, platform };
}

export const STATUS = {
  schema_version: 1,
  cli_version: "1.0.0",
  cli_path: "/Users/dev/.local/bin/openbox",
  hook_cli_path: "/Users/dev/.local/bin/openbox",
  mode: "standalone",
  tools: [
    { provider: "claude-code", installed: true, selected: false, governed: false },
    { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" },
  ],
  lanes: [{ lane: "codex", addr: "127.0.0.1:7071", up: true }],
  admin_pending: false,
  health: "ok",
  counts: { blocked_today: 1, findings_today: 2 },
  recent_findings: [],
  health_reasons: [],
} satisfies StatusDoc;
