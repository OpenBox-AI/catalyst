import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { RestoredSetupChoices } from "./RestoredSetupChoices";
import { Button as ShadButton } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { withDevice } from "../platform/strings";
import { messageOf } from "../cli/bridge";
import { isConfigGet, isConfigSchema, isSafetyShow, isStatus, signInOf, type CheckerOption, type ConfigValue } from "../cli/types";
import { setAppearance, useAppearance, useTheme, type Appearance } from "../theme";
import { Callout } from "../ui/callout";
import { Button, PopUp, type PopUpItem } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Icon } from "../ui/icons";
import { Page, SettingRow } from "../ui/layout";
import { AdminCard, Card, ConfirmDialog, EmptyState, ErrorNote, Loading, Modal, Spinner, StepList, adminManualOf, adminPlanOf, adminPurposeOf, humanize, modeName, planFromResult, toolName, useAdminFlow } from "../ui/parts";
import { Toolbar, Window, useShell } from "../ui/window";
import AnalyticsSettings from "./Analytics";
import { BackupButton } from "./BackupData";
import { choiceOf, effortLabel, modelItems, splitChoice } from "./DefaultModel";
import EvidencePrivacy, { isPersonalOnly } from "./EvidencePrivacy";
import LocalData, { ShortenRetention } from "./LocalData";
import BrowserChats, { useBrowserChats } from "./Relay";
import { useAgentSignIn, useRecheckOnFocus } from "./AgentSignIn";
import { ConnectOrganization } from "./SignIn";
import { useProtectAgents } from "./Tools";
import Uninstall from "./Uninstall";
import { ProtectionLifecycle } from "./ProtectionLifecycle";

const CHECK_PREFIX = "safety.checks.";
const AUTONOMOUS_JUDGING_KEY = "local_constraints.autonomous_judging";
/** The tabs that are not a coding tool's own. */
const FIXED_TABS = new Set(["general", "safety", "relay", "privacy", "uninstall"]);
/** Tabs that no longer exist, and the tab that took their content. */
const MOVED_TABS: Record<string, string> = { account: "general" };
/** Settings whose change can lower protection; the CLI asks the developer to confirm a lowering out of band. */
const PROTECTIVE_KEYS = new Set(["local_constraints.enabled", "local_constraints.action", "secret_detection", "org_constraints"]);
const isProtective = (key: string) => key.startsWith("safety.") || PROTECTIVE_KEYS.has(key);

/** inference.provider's "check with the coding tool itself". */
const CHECKER_SAME = "same";
const CHECKER_KEYS = ["inference.provider", "inference.model", "inference.effort"] as const;
const DEFAULT_KEYS = ["inference.default.provider", "inference.default.model", "inference.default.effort"] as const;
/** A pop-up's value while nothing is chosen: Radix keeps "" for its own placeholder. */
const NONE = "openbox:none";

/** Settings the app saves itself rather than with `config set`, held in the same draft under these
 *  keys: Appearance (this window's storage), notifications (the app's data folder, `notify.rs`),
 *  Share analytics (`analytics enable|disable`) and Browser Chats (`relay enable|disable`, with its
 *  macOS step). */
const APPEARANCE_KEY = "app:appearance";
const NOTIFY_KEY = "app:notifications";
const ANALYTICS_KEY = "app:analytics";
const RELAY_KEY = "app:relay";
const APP_KEYS = new Set([APPEARANCE_KEY, NOTIFY_KEY, ANALYTICS_KEY, RELAY_KEY]);

/** A key that reloads the page where the browser would (⌘R is the app's own Refresh, which keeps
 *  unsaved input): F5, Ctrl+R, and ⌘⇧R or Ctrl+Shift+R. */
function isReloadKey(e: KeyboardEvent): boolean {
  if (e.key === "F5") return true;
  if (e.key.toLowerCase() !== "r" || e.altKey) return false;
  return (e.ctrlKey && !e.metaKey) || (e.metaKey && e.shiftKey);
}

/** The agent tab's rows, in order; any other tool key the CLI adds is listed under Advanced by name. */
const SENT: [string, string, string?][] = [
  ["content_capture", "Send prompts and command text", "Secrets are removed first. When off, only metadata is sent."],
  ["telemetry", "Send activity to OpenBox"],
  ["finops", "Send token usage"],
];
const ADVANCED: [string, string, string?][] = [
  ["findings", "Show findings in the session"],
  ["secret_detection", "Detect secrets", "Redacted on this {device} before anything is sent."],
  ["realtime_flush", "Send without delay"],
  ["org_constraints", "Apply organization rules"],
];
const KNOWN_TOOL_KEYS = new Set([...SENT, ...ADVANCED].map(([k]) => k).concat(["local_constraints.enabled", "local_constraints.action", "approval_hold_ms", ...CHECKER_KEYS, "mode", "backend_url", "core_url"]));
const MODE_LABEL: Record<string, string> = { off: "Off", monitor: "Warn", enforce: "Block" };
const APPEARANCE: PopUpItem[] = [{ value: "system", label: "System" }, { value: "light", label: "Light" }, { value: "dark", label: "Dark" }];

// Row names for the checks that had them before `safety show` carried titles; every other check uses its own.
const CHECK_TITLES: Readonly<Record<string, string>> = {
  [CHECK_PREFIX + "secret_in_prompt"]: "Secret in prompt",
  [CHECK_PREFIX + "secret_in_tool_call"]: "Secret in tool call",
  [CHECK_PREFIX + "secret_in_tool_result"]: "Secret in tool result",
  [CHECK_PREFIX + "personal_data"]: "Personal data",
};
// Safety Checks groups every check the engine reports, in this order; one the app does not know yet goes last.
const CHECK_GROUPS: readonly (readonly [string, readonly string[]])[] = [
  ["Secrets & Data", ["secret_in_prompt", "secret_in_tool_call", "secret_in_tool_result", "proxy_secret_hold", "personal_data", "personal_data_transfer"]],
  ["Threats", ["threat_in_prompt", "threat_in_tool_call", "threat_in_tool_result"]],
  ["Organization", ["org_block_list"]],
  ["OpenBox Protection", ["self_protection"]],
];
const GROUPED_CHECKS = new Set(CHECK_GROUPS.flatMap(([, ids]) => ids.map((id) => CHECK_PREFIX + id)));

type Draft = Record<string, unknown>;

/** A provider, model and reasoning effort, as the save checks them. */
interface Pair {
  provider: string;
  model: string;
  effort: string;
}

interface Applied {
  key: string;
  applies: string;
}

/** The effort a newly picked model starts on: the current one when the model supports it, else its first explicit effort. */
function effortFor(efforts: string[], current: string): string {
  if (efforts.includes(current)) return current;
  return efforts.find((e) => e !== "default") ?? efforts[0] ?? "";
}

/** "local_constraints.enabled" -> "Local constraints enabled". */
function labelOf(key: string): string {
  const words = key.replace(/[._]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** Who set a value outside the app, on the row it overrides; nothing when the app may change it. A
 *  managed file's path is the developer's own. */
function Locked({ value }: { value?: ConfigValue }) {
  if (!value?.read_only) return null;
  const by = value.source === "env"
    ? (value.reason?.includes("Claude Code settings") ? "Claude Code's settings" : "your shell profile")
    : <span data-user-content>{value.reason ?? value.source}</span>;
  return <p className="mt-0.5 text-xs text-muted-foreground">Set by {by}</p>;
}

/** A pop-up's items with a disabled placeholder first while nothing is chosen. */
const withNone = (items: PopUpItem[], value: string, label: string) => (value === NONE ? [{ value: NONE, label, disabled: true }, ...items] : items);

/**
 * Settings, a place in the main window: underline tabs for General, each selected agent, Safety
 * Checks, Browser Chats and Privacy, from `config schema` and `config get`, saved with `config set`.
 * Every setting on every tab is held for the save bar until Save (which checks a new model, and
 * confirms a shorter record-keeping time and a Browser Chats change, first); only actions act at
 * once: Connect…, Open Notification Settings…, Clear All… and Uninstall…. With unsaved changes, switching tabs, leaving
 * Settings or reloading the window asks to save or discard them first.
 */
export function BackupSettings({ onRestored, canPauseProtection }: { onRestored?: () => void; canPauseProtection?: boolean }) {
  const { platform } = useApp();
  const [restoreRevision, setRestoreRevision] = useState(0);
  const handleRestore = onRestored ?? (() => {
    setRestoreRevision((previous) => previous + 1);
  });
  if (!platform.backupTransfer) return null;
  return <>
    <Card>
      <SettingRow title="Encrypted backup" description="Save history, evidence, personal rules and portable settings."
        control={<BackupButton size="sm" action="export" />} />
      <SettingRow title="Restore from backup" description="Review and restore data from an encrypted OpenBox backup."
        control={<BackupButton size="sm" action="import" onRestored={handleRestore} canPauseProtection={canPauseProtection} />} />
    </Card>
    <RestoredSetupChoices key={restoreRevision} />
  </>;
}

export default function Settings(props: { initialTab?: string; /** A tab to show now, after the page opened. */ showTab?: string; onOpenAgents?: () => void; onOpenHealth?: () => void; onUninstalled?: () => void; onRestored?: () => void }) {
  const { onOpenAgents, onOpenHealth, onUninstalled } = props;
  const { platform, uninstallPending, storage } = useApp();
  const { guardLeave, connectCodingTools } = useShell();
  useTheme();
  const appearance = useAppearance(storage);
  const chats = useBrowserChats();
  const notify = useNotifySetting();
  const status = useDocument(uninstallPending ? null : STATUS_SUMMARY_ARGS, isStatus);
  const providers = connectCodingTools ? [] : status.doc?.tools.filter((t) => t.selected).map((t) => t.provider) ?? [];
  const initialTab = props.initialTab ? MOVED_TABS[props.initialTab] ?? props.initialTab : null;
  const [tab, setTab] = useState<string | null>(initialTab);
  const [agent, setAgent] = useState<string | null>(initialTab);
  const [announcement, setAnnouncement] = useState<string | null>(null);
  const current = agent && providers.includes(agent) ? agent : providers[0] ?? null;
  // Uninstall lives at the end of General; it has a view of its own only while an uninstall is
  // unfinished, so a relaunch resumes it there.
  const available = tab && tab !== "uninstall" && !platform.upcoming?.has(tab) && (FIXED_TABS.has(tab) || providers.includes(tab));
  const shown = uninstallPending ? "uninstall" : available ? tab : "general";
  const schema = useDocument(uninstallPending ? null : ["config", "schema"], isConfigSchema);
  const safety = useDocument(uninstallPending ? null : ["safety", "show"], isSafetyShow);
  const values = useDocument(!uninstallPending && status.doc ? (current ? ["config", "get", "--provider", current] : ["config", "get"]) : null, isConfigGet);
  // A tab asked for while the page is open (a tour step about that tab) is shown as if it were chosen.
  useEffect(() => {
    if (props.showTab) pick(MOVED_TABS[props.showTab] ?? props.showTab);
    // Only a new ask; a choice made since stands.
  }, [props.showTab]);
  const save = useCli();
  const apply = useCli();
  const applyAdmin = useAdminFlow(() => applyDone());
  const account = useCli();
  // Switching to Personal sets each agent up again; one whose hooks live in administrator-owned
  // settings waits for the administrator step, and the agents after it wait for that.
  const switchQueue = useRef<string[]>([]);
  const switchAdmin = useAdminFlow(() => void switchNext(), () => { switchQueue.current = []; });
  const [draft, setDraft] = useState<Draft>({});
  const [verifying, setVerifying] = useState(false);
  const [applied, setApplied] = useState<Applied[]>([]);
  const [dialog, setDialog] = useState<"connect" | "link" | "switch" | null>(null);
  // A shorter record-keeping time waiting on its confirmation, and the move held for unsaved changes.
  const [shorten, setShorten] = useState<number | null>(null);
  const shortenAnswer = useRef<((yes: boolean) => void) | null>(null);
  const [leaving, setLeaving] = useState<{ go: () => void } | null>(null);
  const unloading = useRef(false);

  useEffect(() => {
    if (!status.doc || !tab || FIXED_TABS.has(tab) || providers.includes(tab)) return;
    const removed = toolName(tab);
    setTab("general");
    setAgent(null);
    setAnnouncement(`${removed} is no longer selected. Settings moved to General.`);
    window.setTimeout(() => document.getElementById("settings-tab-general")?.focus(), 0);
  }, [status.doc, tab, providers.join("\u0000")]);

  const byKey = useMemo(() => new Map((values.doc?.values ?? []).map((v) => [v.key, v])), [values.doc]);
  const keys = schema.doc?.keys ?? [];
  // Another tool's values replace this one's: its unsaved edits go, machine-wide and the app's own stay.
  // Switching tabs asks first, so this is for an agent that stops being selected while it is shown.
  useEffect(() => {
    const machine = new Set(keys.filter((k) => k.scope === "machine").map((k) => k.key));
    setDraft((d) => Object.fromEntries(Object.entries(d).filter(([key]) => machine.has(key) || APP_KEYS.has(key))));
  }, [current]);
  const specOf = (key: string) => keys.find((k) => k.key === key);
  const mode = byKey.get("mode")?.value;
  const org = mode === "cloud";
  const personal = mode === "standalone";
  const personalOnly = isPersonalOnly(status.doc);
  const governed = new Set(status.doc?.tools.filter((t) => t.selected && t.governed).map((t) => t.provider) ?? []);
  const changes = Object.keys(draft).length;
  const pendingApply = applied.some((c) => c.applies === "reinit");
  // Every tab is a form with the save bar; only the unfinished-uninstall view has none.
  const formTab = shown !== "uninstall";
  // The agent and Safety Checks tabs wait for their documents; General, Browser Chats and Privacy show as they load.
  const formLoads = formTab && shown !== "relay" && shown !== "privacy";
  const ready = schema.doc !== null && values.doc !== null;

  /** A setting's saved value: the CLI's, or for the app's own settings where the app keeps it. */
  const savedOf = (key: string): unknown => {
    if (key === APPEARANCE_KEY) return appearance;
    if (key === NOTIFY_KEY) return notify.on;
    if (key === ANALYTICS_KEY) return status.doc?.analytics?.consent === "granted";
    if (key === RELAY_KEY) return chats.on;
    if (key === AUTONOMOUS_JUDGING_KEY) return byKey.get(key)?.value === true;
    return byKey.get(key)?.value;
  };
  /** A setting as shown: the unsaved choice, else the saved value. */
  const shownValue = (key: string) => (key in draft ? draft[key] : savedOf(key));
  const shownText = (key: string) => {
    const v = shownValue(key);
    return typeof v === "string" ? v : "";
  };
  const checkerOptions: CheckerOption[] = values.doc?.checker_options ?? [];
  const optionOf = (p: string) => checkerOptions.find((o) => o.provider === p);
  const signedOutChosen = (p: string) => optionOf(p)?.sign_in === "signed_out";

  // The checker: "same" is the tool itself. Its models come from checker_options, or, for an older
  // CLI that lists none, the models config get resolved for the saved checker.
  const checkWith = shownText("inference.provider");
  const checkerProvider = checkWith === CHECKER_SAME ? current ?? "" : checkWith;
  const modelsOf = (p: string) => optionOf(p)?.models ?? (p === (byKey.get("inference.provider")?.value === CHECKER_SAME ? current : byKey.get("inference.provider")?.value) ? values.doc?.models ?? [] : []);
  const selected = shownText("inference.model");
  const efforts = modelsOf(checkerProvider).find((m) => m.model === selected)?.efforts ?? [];
  const effort = shownText("inference.effort");
  const checkerChanged = CHECKER_KEYS.some((k) => k in draft);
  const invalidPair = checkerChanged && efforts.length > 0 && !efforts.includes(effort);

  // The default model is machine-wide: it runs FinOps classification, Work Receipts and rule checks.
  const defaultProvider = shownText("inference.default.provider");
  const defaultModel = shownText("inference.default.model");
  const defaultEffort = shownText("inference.default.effort");
  const defaultEfforts = optionOf(defaultProvider)?.models.find((m) => m.model === defaultModel)?.efforts ?? [];
  // A chosen model whose agent is signed out shows Sign In…; coming back to the window reads again.
  useRecheckOnFocus(signedOutChosen(defaultProvider) || signedOutChosen(checkerProvider), values.reload);
  const defaultChanged = DEFAULT_KEYS.some((k) => k in draft);
  const invalidDefault = defaultChanged && defaultEfforts.length > 0 && !defaultEfforts.includes(defaultEffort);
  const checking = save.busy && verifying;

  // Safety: every check the engine lists, a locked one included; a picked but unsaved strictness previews
  // what it gives each check it sets.
  const checkOf = (key: string) => safety.doc?.checks.find((c) => CHECK_PREFIX + c.check === key);
  // A retired check an older engine still advertises is not one `safety show` reports, so it is not listed.
  const checks = keys.filter((k) => k.key.startsWith(CHECK_PREFIX) && (checkOf(k.key) || CHECK_TITLES[k.key])).map((k): [string, string] => [k.key, CHECK_TITLES[k.key] ?? checkOf(k.key)?.title ?? labelOf(k.key.slice(CHECK_PREFIX.length))]);
  const checkLocked = (key: string) => byKey.get(key)?.read_only === true || checkOf(key)?.locked === true;
  const picked = "safety.preset" in draft ? String(draft["safety.preset"]) : null;
  const fromPreset = (key: string) => (picked && !(key in draft) ? checkOf(key)?.presets?.[picked] : undefined);
  // Personal mode offers Off and Warn only: a saved Block warns there. A lock is the administrator's and shows as set.
  const effectiveCheckMode = (value: string) => personalOnly && value === "enforce" ? "monitor" : value;
  const checkMode = (key: string) => {
    const lockedMode = checkLocked(key) ? checkOf(key)?.mode : undefined;
    return lockedMode ?? effectiveCheckMode(key in draft ? String(draft[key]) : fromPreset(key)?.mode ?? String(byKey.get(key)?.value ?? ""));
  };
  /** True while a check differs from what `level` gives it, read with `modeOf`. */
  const differs = (level: string, modeOf: (key: string) => string) => checks.some(([key]) => {
    const want = checkOf(key)?.presets?.[level]?.mode;
    return want !== undefined && effectiveCheckMode(modeOf(key)) !== effectiveCheckMode(want);
  });
  const savedPreset = String(byKey.get("safety.preset")?.value ?? "");
  // Saving the level the checks already differ from clears their overrides, so picking it is a change.
  const savedCustom = differs(savedPreset, (key) => String(byKey.get(key)?.value ?? ""));

  function change(key: string, v: unknown) {
    changeAll({ [key]: v });
  }

  function changeAll(updates: Record<string, unknown>) {
    save.setError(null);
    setDraft((d) => {
      const next = { ...d, ...updates };
      for (const [key, v] of Object.entries(updates)) {
        // A new strictness is a fresh starting point: it drops unsaved edits to the checks it sets.
        if (key === "safety.preset") for (const c of safety.doc?.checks ?? []) if (c.presets) delete next[CHECK_PREFIX + c.check];
        // Saving a value read from a damaged file rewrites the file, so even the same value is a change.
        if (v === savedOf(key) && !(key === "safety.preset" && savedCustom) && byKey.get(key)?.source !== "invalid") delete next[key];
      }
      return next;
    });
  }

  /** Drops what was just saved from the draft. */
  function settle(saved: string[]) {
    setDraft((d) => Object.fromEntries(Object.entries(d).filter(([key]) => !saved.includes(key))));
  }

  function selectTab(k: string) {
    setAnnouncement(null);
    setTab(k);
    if (providers.includes(k)) setAgent(k);
  }

  function pick(k: string) {
    if (uninstallPending || k === shown || platform.upcoming?.has(k)) return;
    if (changes > 0) setLeaving({ go: () => selectTab(k) });
    else selectTab(k);
  }

  /** Asks before a shorter record-keeping time is saved; true once confirmed. */
  function confirmShorten(days: number): Promise<boolean> {
    setShorten(days);
    return new Promise((resolve) => {
      shortenAnswer.current = resolve;
    });
  }

  function answerShorten(yes: boolean) {
    setShorten(null);
    shortenAnswer.current?.(yes);
    shortenAnswer.current = null;
  }

  /**
   * Saves every change in the draft: the CLI's settings in one `config set`, then the app's own.
   * Asks first where a change needs it. True once everything is saved; what was saved before a
   * failure or a cancelled question leaves the draft, the rest stays for another try.
   */
  async function onSave(): Promise<boolean> {
    if (save.busy || chats.busy || changes === 0 || invalidPair || invalidDefault) return false;
    const held = draft;
    save.setError(null);
    const days = held.retention_days;
    const savedDays = byKey.get("retention_days")?.value;
    if (typeof days === "number" && typeof savedDays === "number" && days < savedDays && !(await confirmShorten(days))) return false;

    const config = Object.fromEntries(Object.entries(held).filter(([key]) => !APP_KEYS.has(key)));
    if (Object.keys(config).length > 0) {
      // A changed checker or default model is saved as a whole pair, so the CLI checks what is shown.
      const checker: Pair | null = current && checkerChanged ? { provider: checkWith, model: selected, effort } : null;
      const fallback: Pair | null = defaultChanged ? { provider: defaultProvider, model: defaultModel, effort: defaultEffort } : null;
      const verify = checker !== null || fallback !== null;
      setVerifying(verify);
      const out = await save.run(["config", "set"], verify ? {
        provider: current ?? undefined,
        verify_inference: true,
        changes: {
          ...config,
          ...(checker && { "inference.provider": checker.provider, "inference.model": checker.model, "inference.effort": checker.effort }),
          ...(fallback && { "inference.default.provider": fallback.provider, "inference.default.model": fallback.model, "inference.default.effort": fallback.effort }),
        },
      } : { provider: current ?? undefined, changes: config });
      setVerifying(false);
      if (!out || out.kind !== "result" || !out.ok) return false;
      setApplied(Array.isArray(out.body.changes) ? (out.body.changes as Applied[]) : []);
      settle(Object.keys(config));
      values.reload();
      safety.reload();
    }
    if (APPEARANCE_KEY in held) {
      setAppearance(held[APPEARANCE_KEY] as Appearance, storage);
      settle([APPEARANCE_KEY]);
    }
    if (NOTIFY_KEY in held) {
      try {
        await notify.save(held[NOTIFY_KEY] === true);
      } catch (e) {
        save.setError(`Notifications couldn't be saved: ${messageOf(e)}`);
        return false;
      }
      settle([NOTIFY_KEY]);
    }
    if (ANALYTICS_KEY in held) {
      const out = await save.run(["analytics", held[ANALYTICS_KEY] === true ? "enable" : "disable"]);
      if (!out || out.kind !== "result" || !out.ok) return false;
      settle([ANALYTICS_KEY]);
      status.reload();
    }
    if (RELAY_KEY in held) {
      if (!(await chats.change(held[RELAY_KEY] === true ? "enable" : "disable"))) return false;
      settle([RELAY_KEY]);
    }
    return true;
  }

  function discard() {
    setDraft({});
    save.setError(null);
  }

  /** Holds a move away from these settings while any change is unsaved: true when it is held. */
  function holdLeave(go: () => void): boolean {
    if (changes === 0) return false;
    setLeaving({ go });
    return true;
  }
  const latestHold = useRef(holdLeave);
  useEffect(() => {
    latestHold.current = holdLeave;
  });
  useEffect(() => {
    guardLeave((go) => latestHold.current(go));
    return () => guardLeave(null);
  }, [guardLeave]);

  // A reload drops unsaved changes. ⌘R is the app's Refresh and keeps them; WKWebView shows no
  // beforeunload prompt, so the reload keys a browser acts on are held for the same question, and
  // beforeunload covers a browser's own reload or close where it is honoured.
  useEffect(() => {
    if (changes === 0) return;
    const onKey = (e: KeyboardEvent) => {
      if (!isReloadKey(e)) return;
      e.preventDefault();
      e.stopPropagation();
      setLeaving({
        go: () => {
          unloading.current = true;
          window.location.reload();
        },
      });
    };
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      if (unloading.current) return;
      e.preventDefault();
      e.returnValue = "";
    };
    window.addEventListener("keydown", onKey, true);
    window.addEventListener("beforeunload", onBeforeUnload);
    return () => {
      window.removeEventListener("keydown", onKey, true);
      window.removeEventListener("beforeunload", onBeforeUnload);
    };
  }, [changes]);

  // Closing the window (its close button, ⌘W) is held by the app while a change is unsaved, and asks
  // here; once the changes are saved or discarded the window closes. Leaving Settings releases it.
  const windowClose = platform.windowClose;
  const dirty = changes > 0;
  useEffect(() => {
    windowClose?.setHeld(dirty).catch((e: unknown) => console.error("OpenBox could not hold the window's close", e));
  }, [windowClose, dirty]);
  useEffect(() => {
    if (!windowClose) return;
    let live = true;
    let off: (() => void) | null = null;
    const close = () => void windowClose.close().catch((e: unknown) => console.error("OpenBox could not close the window", e));
    windowClose
      .onCloseRequested(() => {
        if (!latestHold.current(close)) close();
      })
      .then(
        (unlisten) => (live ? (off = unlisten) : unlisten()),
        (e: unknown) => console.error("OpenBox could not listen for the window's close", e),
      );
    return () => {
      live = false;
      off?.();
      windowClose.setHeld(false).catch(() => undefined);
    };
  }, [windowClose]);

  async function saveAndLeave() {
    const move = leaving;
    setLeaving(null);
    if (move && (await onSave())) move.go();
  }

  function discardAndLeave() {
    const move = leaving;
    setLeaving(null);
    discard();
    move?.go();
  }

  async function applyNow() {
    if (!current) return;
    const out = await apply.run(["init", "--provider", current, ...(mode === "standalone" ? ["--standalone"] : [])]);
    if (!out || out.kind !== "result" || !out.ok) return;
    // Rewriting hooks in administrator-owned settings waits for the administrator step.
    const plan = adminPlanOf(out.events) ?? planFromResult(out.body);
    if (plan) applyAdmin.request(plan, adminManualOf(out.events), adminPurposeOf(out.events));
    else applyDone();
  }

  function applyDone() {
    setApplied((a) => a.filter((c) => c.applies !== "reinit"));
  }


  /** Personal: set up every protected agent again in standalone mode. */
  async function switchToStandalone() {
    setDialog(null);
    switchQueue.current = [...governed];
    await switchNext();
  }

  async function switchNext() {
    while (switchQueue.current.length > 0) {
      const p = switchQueue.current.shift()!;
      const out = await account.run(["init", "--provider", p, "--standalone"]);
      if (!out || out.kind !== "result" || !out.ok) {
        switchQueue.current = [];
        return;
      }
      const plan = adminPlanOf(out.events) ?? planFromResult(out.body);
      if (plan) {
        switchAdmin.request(plan, adminManualOf(out.events), adminPurposeOf(out.events));
        return;
      }
    }
    status.reload();
    values.reload();
  }

  function accountDone() {
    setDialog(null);
    status.reload();
    values.reload();
  }

  /** A switch row for one setting; none when the CLI does not list the key. */
  const toggle = (key: string, title: string, description?: string, disabled = false) =>
    specOf(key) && (
      <SettingRow
        key={key}
        className="items-center"
        title={title}
        description={description}
        control={<Switch checked={shownValue(key) === true} aria-label={title} disabled={save.busy || disabled || byKey.get(key)?.read_only === true} onCheckedChange={(v) => change(key, v)} />}
      >
        <Locked value={byKey.get(key)} />
      </SettingRow>
    );

  /** A saved model OpenBox can't use now: kept chosen, with what to do about it. */
  const unavailable = (option?: CheckerOption) => option && !option.available && <UnavailableModelNote option={option} onSignedIn={values.reload} />;

  /** The model and effort rows for a pair of keys: one list across agents, `first`'s models first. */
  const modelRows = (o: { model: string; effortLabel: string; provider: string; modelId: string; effort: string; efforts: string[]; first?: string; disabled: boolean; description?: string; onModel: (provider: string, model: string, efforts: string[]) => void; onEffort: (effort: string) => void }) => {
    const value = o.provider && o.modelId ? choiceOf(o.provider, o.modelId) : NONE;
    const options = o.provider && !optionOf(o.provider) && o.modelId ? [...checkerOptions, { provider: o.provider, available: true, models: modelsOf(o.provider) }] : checkerOptions;
    const items = modelItems(options, { first: o.first, chosen: value === NONE ? "" : value });
    const effortValue = o.efforts.includes(o.effort) ? o.effort : NONE;
    return (
      <>
        <SettingRow
          className="items-center"
          title={o.model === "Default model" ? "Model" : o.model}
          description={o.description}
          control={
            <PopUp
              label={o.model}
              value={value}
              items={withNone(items, value, "Choose a Model")}
              disabled={o.disabled}
              onChange={(v) => {
                const split = splitChoice(v);
                if (!split) return;
                const [p, model] = split;
                o.onModel(p, model, options.find((x) => x.provider === p)?.models.find((m) => m.model === model)?.efforts ?? []);
              }}
            />
          }
        >
          {unavailable(optionOf(o.provider))}
        </SettingRow>
        <SettingRow
          className="items-center"
          title="Effort"
          control={<PopUp label={o.effortLabel} value={effortValue} items={withNone(o.efforts.map((e) => ({ value: e, label: effortLabel(e) })), effortValue, "Choose an Effort")} disabled={o.disabled || o.efforts.length === 0} onChange={o.onEffort} />}
        />
      </>
    );
  };

  let body: ReactNode = null;
  if (shown === "general") {
    const initialBackend = org ? String(byKey.get("backend_url")?.value ?? "") : "";
    body = (
      <>
        <Card title="Account" label="Account">
          <SettingRow className="items-center" title="Mode" control={<span className="text-sm text-muted-foreground">{modeName(typeof mode === "string" ? mode : undefined)}</span>} />
          {org && initialBackend && (
            <SettingRow
              className="items-center"
              title="Control plane"
              control={
                <span data-user-content className="font-mono text-xs break-all text-muted-foreground">
                  {initialBackend}
                </span>
              }
            />
          )}
          <SettingRow
            className="items-center"
            title="Organization"
            control={
              <Button variant="secondary" size="sm" onClick={() => connectCodingTools ? connectCodingTools("org") : setDialog("connect")} disabled={account.busy || (!connectCodingTools && (!values.doc || !status.doc))}>
                {org ? "Sign In…" : "Connect…"}
              </Button>
            }
          />
          {org && governed.size > 0 && (
            <SettingRow
              className="items-center"
              title="Switch to Personal"
              control={
                <Button variant="secondary" size="sm" onClick={() => setDialog("switch")} disabled={account.busy || switchAdmin.busy}>
                  Switch…
                </Button>
              }
            />
          )}
          {(account.events.length > 0 || account.error) && (
            <div className="flex flex-col gap-2 px-6 py-4">
              <StepList events={account.events} />
              <ErrorNote message={account.error} />
            </div>
          )}
        </Card>
        <AdminCard flow={switchAdmin} />
        <Card>
          <AppearanceRow value={shownText(APPEARANCE_KEY)} disabled={save.busy} onChange={(v) => change(APPEARANCE_KEY, v)} />
          <NotifyRow personal={personalOnly} checked={shownValue(NOTIFY_KEY) === true} loadError={notify.error} disabled={save.busy || notify.on === null} onChange={(on) => change(NOTIFY_KEY, on)} />
          {/* Multiplayer: setup offers it and says it can be changed here. On unless turned off. */}
          {specOf("multiplayer") && (
            <SettingRow
              className="items-center"
              title="Multiplayer"
              description="When two of your sessions work in the same repository, show them side by side on Sessions › Live Now and let one hand a task to the other."
              control={<Switch checked={shownValue("multiplayer") !== false && shownValue("multiplayer") !== "false"} aria-label="Multiplayer" disabled={save.busy || byKey.get("multiplayer")?.read_only === true} onCheckedChange={(on) => change("multiplayer", on)} />}
            />
          )}
        </Card>
        {ready && specOf("inference.default.model") && (
          <Card title="Default Model" label="Default Model">
            {modelRows({
              model: "Default model",
              effortLabel: "Default effort",
              provider: defaultProvider,
              modelId: defaultModel,
              effort: defaultEffort,
              efforts: defaultEfforts,
              disabled: save.busy || byKey.get("inference.default.model")?.read_only === true,
              description: defaultProvider ? "Extracts goals and rules from prompts, classifies new rules, and handles FinOps and Work Receipts." : "Choose a model for goal and rule extraction, rule classification, FinOps, and Work Receipts.",
              onModel: (provider, model, list) => changeAll({ "inference.default.provider": provider, "inference.default.model": model, "inference.default.effort": effortFor(list, defaultEffort) }),
              onEffort: (e) => change("inference.default.effort", e),
            })}
          </Card>
        )}
        {ready && specOf(AUTONOMOUS_JUDGING_KEY) && (
          <Card>
            {toggle(AUTONOMOUS_JUDGING_KEY, "Autonomous judging",
              "When Catalyst holds an action for a rule, a goal conflict, outbound personal data or a bundled security finding, your coding agent reviews it and can approve one matching retry. Turn this off to answer those holds yourself in the agent's chat. Protected files and incomplete security scans always need your answer and a system confirmation.")}
          </Card>
        )}
        {dialog === "connect" && (
          <ConnectOrganization
            again={org}
            linkRegistered={org && governed.size > 0 && !status.doc?.tools.some((t) => t.needs_registration)}
            initialBackend={initialBackend}
            initialCore={org ? String(byKey.get("core_url")?.value ?? "") : ""}
            onClose={() => setDialog(null)}
            onSignedIn={() => (org && governed.size > 0 && !status.doc?.tools.some((t) => t.needs_registration) ? accountDone() : setDialog("link"))}
          />
        )}
        {dialog === "link" && <LinkAgents onClose={accountDone} onDone={accountDone} />}
        {dialog === "switch" && (
          <ConfirmDialog title="Switch to Personal?" confirmLabel="Switch" destructive onConfirm={() => void switchToStandalone()} onCancel={() => setDialog(null)}>
            Events stop going to your organization, and its rules stop applying. Each protected agent is set up again.
          </ConfirmDialog>
        )}
      </>
    );
  } else if (shown === "safety") {
    const presetSpec = specOf("safety.preset");
    const presetValue = shownText("safety.preset");
    const custom = presetValue !== "" && differs(presetValue, checkMode);
    const groups = [...CHECK_GROUPS, ["Other Checks", []] as const].map(([title, ids]) => [
      title,
      ids.length > 0 ? ids.flatMap((id) => checks.filter(([key]) => key === CHECK_PREFIX + id)) : checks.filter(([key]) => !GROUPED_CHECKS.has(key)),
    ] as const).filter(([, rows]) => rows.length > 0);
    body = ready && (
      <>
        {presetSpec && (
          <Card>
            <SettingRow
              className="items-center"
              title="Strictness"
              description={personalOnly
                ? "Recommended warns on every check and blocks nothing. Personal mode offers Off and Warn; Block needs Cloud mode."
                : "Recommended warns on every check and blocks nothing. Lockdown blocks every check."}
              control={
                <PopUp
                  label="Strictness"
                  value={custom ? "custom" : presetValue || NONE}
                  items={[...(presetSpec.values ?? []).map((v) => ({ value: v, label: humanize(v) })), ...(custom ? [{ value: "custom", label: "Custom", disabled: true }] : [])]}
                  disabled={save.busy || byKey.get("safety.preset")?.read_only === true}
                  onChange={(v) => change("safety.preset", v)}
                />
              }
            >
              <Locked value={byKey.get("safety.preset")} />
            </SettingRow>
          </Card>
        )}
        {groups.map(([title, rows]) => (
          <Card key={title} title={title} label={title}>
            {rows.map(([key, name]) => {
              const measured = personalOnly ? undefined : checkOf(key)?.measured?.trim();
              const locked = checkLocked(key);
              return (
                <SettingRow
                  key={key}
                  className="items-center"
                  title={name}
                  description={checkOf(key)?.description}
                  control={<PopUp label={name} value={checkMode(key) || NONE} items={(specOf(key)?.values ?? []).map((v) => ({ value: v, label: MODE_LABEL[v] ?? humanize(v), disabled: personalOnly && v === "enforce" && !locked }))} disabled={save.busy || locked} onChange={(v) => change(key, v)} />}
                >
                  <Locked value={byKey.get(key)} />
                  {/* A server lock reaches the engine, not the config: say who set it. */}
                  {locked && !byKey.get(key)?.read_only && <p data-slot="locked-note" className="mt-0.5 text-xs text-muted-foreground">Set by your organization</p>}
                  {/* A mode your own answers moved: say how, and that choosing one yourself pins it. */}
                  {measured && !(key in draft) && <p data-slot="measured-note" className="mt-0.5 max-w-(--width-md) text-xs text-muted-foreground">Moved by your answers: {measured}. Choosing a mode yourself pins it.</p>}
                </SettingRow>
              );
            })}
          </Card>
        ))}
        {!presetSpec && checks.length === 0 && (
          <Card>
            <EmptyState title="Safety checks aren't available">
              <p>Update OpenBox, then check again.</p>
              <Button variant="secondary" size="sm" className="mt-3" onClick={() => { schema.reload(); values.reload(); }}>
                Check Again
              </Button>
            </EmptyState>
          </Card>
        )}
      </>
    );
  } else if (shown === "relay") {
    body = <BrowserChats chats={chats} checked={shownValue(RELAY_KEY) === true} disabled={save.busy} onChange={(on) => change(RELAY_KEY, on)} />;
  } else if (shown === "privacy") {
    const days = shownValue("retention_days");
    body = (
      <>
        <LocalData retention={byKey.get("retention_days")} days={typeof days === "number" ? days : null} disabled={save.busy} onChange={(d) => change("retention_days", d)} />
        <EvidencePrivacy status={status.doc} onOpen={pick} />
        <AnalyticsSettings consent={status.doc?.analytics?.consent} checked={shownValue(ANALYTICS_KEY) === true} disabled={save.busy} onChange={(share) => change(ANALYTICS_KEY, share)} />
      </>
    );
  } else if (shown !== "uninstall" && current && ready) {
    const name = toolName(current);
    const activityTitle = personalOnly ? "Activity settings" : "Sent to OpenBox";
    const goalOn = shownValue("local_constraints.enabled") !== false;
    const autonomousJudgingOn = shownValue(AUTONOMOUS_JUDGING_KEY) === true;
    const extra = keys.filter((k) => k.scope !== "machine" && k.type === "bool" && !KNOWN_TOOL_KEYS.has(k.key));
    body = (
      <>
        {status.doc && !governed.has(current) && (
          <Callout
            tone="warn"
            title={`${name} is not protected`}
            action={
              onOpenAgents && (
                <Button variant="secondary" size="sm" onClick={onOpenAgents}>
                  Protect {name}
                </Button>
              )
            }
          />
        )}
        <Card title={activityTitle} label={activityTitle}>
          {SENT.map(([key, title, description]) =>
            personalOnly && key === "content_capture"
              ? toggle(key, "Capture prompts and command text", "When off, only metadata is saved in your local activity history.")
              : toggle(key, title, description)
          )}
        </Card>
        <Card title="Goal & Session Rules" label="Goal & Session Rules">
          {toggle("local_constraints.enabled", "Remember goals and session rules")}
          {specOf("inference.provider") &&
            modelRows({
              model: "Tool checker model",
              effortLabel: "Tool checker effort",
              provider: checkerProvider,
              modelId: selected,
              effort,
              efforts,
              first: current,
              disabled: save.busy || (!goalOn && !autonomousJudgingOn) || byKey.get("inference.provider")?.read_only === true,
              description: specOf(AUTONOMOUS_JUDGING_KEY)
                ? withDevice("Jev checks each action against your rules and goal on this {device}. This model handles the session's other model checks, such as component reuse and Model Review on scans. The Default model extracts goals and rules from prompts.", platform.strings.device)
                : undefined,
              onModel: (provider, model, list) => changeAll({ "inference.provider": provider === current ? CHECKER_SAME : provider, "inference.model": model, "inference.effort": effortFor(list, effort) }),
              onEffort: (e) => change("inference.effort", e),
            })}
        </Card>
        <Card>
          <div className="px-6 py-4">
            <Disclosure summary="Advanced">
              <div className="-mx-6 mt-3 border-t">
                {ADVANCED.filter(([key]) => key !== "org_constraints" || org).map(([key, title, description]) => toggle(key, title, description && withDevice(description, platform.strings.device)))}
                {extra.map((k) => toggle(k.key, labelOf(k.key)))}
                {specOf("approval_hold_ms") && (personal ? (
                  <SettingRow title="Approval Required" description="Catalyst holds the action. Your coding agent reviews it when Autonomous judging is on; otherwise you answer in the agent's chat." />
                ) : (
                  <ApprovalWait
                    ms={Number(shownValue("approval_hold_ms") ?? 0)}
                    max={specOf("approval_hold_ms")?.max ?? 3_600_000}
                    disabled={save.busy || byKey.get("approval_hold_ms")?.read_only === true}
                    lock={byKey.get("approval_hold_ms")}
                    onChange={(ms) => change("approval_hold_ms", ms)}
                  />
                ))}
              </div>
            </Disclosure>
          </div>
        </Card>
      </>
    );
  }
  if (!body && formLoads && !ready && !(schema.error ?? values.error)) body = <Loading label="Loading settings…" />;
  // Until the status is in, the mode and which agents have tabs are not known yet.
  if (!status.doc && !status.error && !uninstallPending) body = <Loading label="Loading settings…" />;

  const tabs: [string, string][] = [["general", "General"], ...providers.map((p) => [p, toolName(p)] as [string, string]), ["safety", "Safety Checks"], ["relay", "Browser Chats"], ["privacy", "Privacy"]];
  const protective = draft[AUTONOMOUS_JUDGING_KEY] === true || Object.keys(draft).some(isProtective);

  return (
    <Window toolbar={<Toolbar title="Settings" page="settings" views={{ label: "Settings", tabs: uninstallPending ? [["uninstall", "Uninstall"]] : tabs, upcoming: platform.upcoming, current: shown, onChange: pick, idPrefix: "settings", tour: "settings-tabs" }} />}>
      {announcement && <p className="sr-only" role="status" aria-live="polite">{announcement}</p>}
      <div className="flex min-h-full flex-col">
        {/* Each block, not the page, stops at a form's width: capping the page would also cap its
            gutter, so the column narrowed as the window widened. */}
        <Page gap="lg" className="*:max-w-(--width-2xl)">
          <ErrorNote title="Couldn't load settings" message={status.error ?? schema.error ?? values.error} />
          {body}
          {shown === "general" && platform.protectionLifecycle && <ProtectionLifecycle bridge={platform.protectionLifecycle} />}
          {shown === "general" && <BackupSettings onRestored={props.onRestored} canPauseProtection={!connectCodingTools && !uninstallPending} />}
          {/* One slot for General and the unfinished-uninstall view alike, so a run that starts on
              General keeps its progress when the view switches over. */}
          {(shown === "general" || shown === "uninstall") && <Uninstall onOpenHealth={onOpenHealth ?? (() => undefined)} onUninstalled={onUninstalled ?? (() => undefined)} />}
        </Page>
        {/* An opaque card under a brand tint and a brand edge, so the bar stands apart from the cards
            scrolling beneath it in both themes. */}
        {formTab && changes > 0 && (
          <div role="region" aria-label="Unsaved changes" className="sticky bottom-0 z-10 border-t-2 border-primary bg-card shadow-lg">
            <div className="flex flex-col gap-2 bg-tint-brand px-(--page-gutter) py-3">
              <ErrorNote message={save.error} />
              <div className="flex items-center gap-3">
                <span aria-hidden className="size-2 flex-none rounded-full bg-primary" />
                <span className="min-w-0 flex-1 text-sm font-semibold text-foreground">
                  {checking ? "Checking the model…" : unsavedLabel(changes)}
                  {protective && <span className="block text-xs font-normal text-muted-foreground">{platform.strings.systemConfirm}</span>}
                </span>
                <Button variant="secondary" onClick={discard} disabled={save.busy || chats.busy}>
                  Discard
                </Button>
                <Button variant="primary" onClick={() => void onSave()} disabled={save.busy || chats.busy || invalidPair || invalidDefault}>
                  {checking && <Spinner />}
                  {checking ? "Checking…" : "Save"}
                </Button>
              </div>
            </div>
          </div>
        )}
        {formTab && changes === 0 && pendingApply && current && (
          <div role="region" aria-label="Set up again" className="sticky bottom-0 z-10 flex flex-col gap-2 border-t bg-page/95 px-(--page-gutter) py-3 backdrop-blur">
            <ErrorNote message={apply.error} />
            <div className="flex items-center gap-3">
              <span className="min-w-0 flex-1 text-sm text-foreground">{toolName(current)} needs a quick re-setup to apply this.</span>
              <Button variant="primary" onClick={() => void applyNow()} disabled={apply.busy || applyAdmin.busy}>
                {apply.busy && <Spinner />}
                Apply Now
              </Button>
            </div>
          </div>
        )}
        <AdminCard flow={applyAdmin} />
      </div>
      {shorten !== null && <ShortenRetention days={shorten} onConfirm={() => answerShorten(true)} onCancel={() => answerShorten(false)} />}
      {chats.dialog}
      {leaving && (
        <Modal
          label="Save Your Changes?"
          title="Save Your Changes?"
          actions={
            <>
              <Button variant="secondary" className="sm:mr-auto" onClick={discardAndLeave}>
                Discard
              </Button>
              <Button variant="secondary" onClick={() => setLeaving(null)}>
                Cancel
              </Button>
              <Button variant="primary" onClick={() => void saveAndLeave()} disabled={invalidPair || invalidDefault}>
                Save
              </Button>
            </>
          }
        >
          <p className="text-sm text-secondary-foreground">{unsavedLabel(changes)} here. Save or discard {changes === 1 ? "it" : "them"} to continue.</p>
        </Modal>
      )}
    </Window>
  );
}

const unsavedLabel = (n: number) => `${n} unsaved change${n === 1 ? "" : "s"}`;

/**
 * Under a model picker whose saved model OpenBox can't use: why, and what to do. When the model's agent
 * is signed out, Sign In… signs it in there and `onSignedIn` reads the models again.
 */
function UnavailableModelNote({ option, onSignedIn }: { option: CheckerOption; onSignedIn: () => void }) {
  const account = useAgentSignIn({ provider: option.provider, state: signInOf(option.sign_in), onSignedIn });
  const name = toolName(option.provider);
  const signedOut = option.sign_in === "signed_out";
  return (
    <div className="mt-1.5 flex flex-col items-start gap-1">
      <ErrorNote message={signedOut ? `${name} is signed out, so OpenBox can't use it.` : `${name} isn't available, so OpenBox can't use it.`} />
      <p className="text-xs text-secondary-foreground">{signedOut ? `Sign in to ${name}, or choose another model.` : "Choose another model."}</p>
      {!signedOut && option.reason && <p className="text-xs text-muted-foreground">{option.reason}</p>}
      {account.action}
      {account.panel}
    </div>
  );
}

/** Appearance: System, Light or Dark, held for the save bar; the window changes look on Save. */
function AppearanceRow({ value, disabled, onChange }: { value: string; disabled: boolean; onChange: (appearance: Appearance) => void }) {
  return <SettingRow className="items-center" title="Appearance" control={<PopUp label="Appearance" value={value} items={APPEARANCE} disabled={disabled} onChange={(v) => onChange(v as Appearance)} />} />;
}

/** Whether OpenBox posts notifications, as the app keeps it: null until read. Saving rejects with
 *  the reason when the choice could not be written. */
function useNotifySetting() {
  const { platform } = useApp();
  const [on, setOn] = useState<boolean | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    platform.notifications.enabled().then(
      (enabled) => live && setOn(enabled),
      (e: unknown) => live && setError(`OpenBox couldn't read this setting: ${messageOf(e)}`),
    );
    return () => {
      live = false;
    };
  }, [platform]);
  async function save(enabled: boolean) {
    await platform.notifications.setEnabled(enabled);
    setOn(enabled);
  }
  return { on, error, save };
}

/**
 * Whether OpenBox posts notifications, held for the save bar like every setting. Posting is
 * OpenBox's choice; whether a posted notification appears stays macOS's, so the row links there.
 */
function NotifyRow({ personal, checked, disabled, loadError, onChange }: { personal: boolean; checked: boolean; disabled: boolean; loadError: string | null; onChange: (on: boolean) => void }) {
  const { platform } = useApp();
  const [openError, setOpenError] = useState<string | null>(null);
  const title = personal ? "Notify me about connection health" : "Notify me when an agent needs a decision";
  function openSettings() {
    setOpenError(null);
    platform.notifications.openSettings().catch((e: unknown) => setOpenError(`${platform.strings.notificationSettings} couldn't be opened: ${messageOf(e)}`));
  }
  return (
    <SettingRow
      title={title}
      description={platform.strings.notificationsSystem}
      control={<Switch checked={checked} aria-label={title} disabled={disabled} onCheckedChange={onChange} />}
    >
      <Button variant="secondary" size="sm" className="mt-2" onClick={openSettings}>
        Open Notification Settings…
      </Button>
      <div className="mt-2 flex flex-col gap-2 empty:hidden">
        <ErrorNote message={loadError} />
        <ErrorNote message={openError} />
      </div>
    </SettingRow>
  );
}

/** How long a call waits for an approver before it is denied (`approval_hold_ms`), in seconds: a
 *  number field with a −/+ stepper beside it. */
function ApprovalWait({ ms, max, disabled, lock, onChange }: { ms: number; max: number; disabled: boolean; lock?: ConfigValue; onChange: (ms: number) => void }) {
  const seconds = Math.round(ms / 1000);
  const top = Math.floor(max / 1000);
  const set = (n: number) => onChange(Math.min(top, Math.max(0, Math.round(Number.isFinite(n) ? n : 0))) * 1000);
  return (
    <SettingRow
      className="items-center"
      title="Deny if no one answers in"
      description="0 denies at once."
      control={
        <span className="flex items-center gap-2">
          <Input type="number" min={0} max={top} aria-label="Seconds to wait for an approver" className="h-8 w-20 text-right tabular-nums" value={seconds} disabled={disabled} onChange={(e) => set(Number(e.target.value))} />
          <span className="flex">
            <ShadButton variant="outline" size="icon-sm" aria-label="Fewer seconds" className="rounded-r-none" disabled={disabled || seconds <= 0} onClick={() => set(seconds - 5)}>
              <Icon name="minus" size={16} />
            </ShadButton>
            <ShadButton variant="outline" size="icon-sm" aria-label="More seconds" className="-ml-px rounded-l-none" disabled={disabled || seconds >= top} onClick={() => set(seconds + 5)}>
              <Icon name="plus" size={16} />
            </ShadButton>
          </span>
          <span className="text-sm text-muted-foreground">seconds</span>
        </span>
      }
    >
      <Locked value={lock} />
    </SettingRow>
  );
}

/** After signing in to an organization: register each protected agent with it, then link them. */
function LinkAgents({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const agents = useProtectAgents({ standalone: false, link: true, onDone });
  return (
    <Modal
      label="Link Your Agents"
      title="Link Your Agents"
      wide
      actions={
        <>
          <Button variant="secondary" onClick={onClose} disabled={agents.busy}>
            Cancel
          </Button>
          <Button variant="primary" onClick={agents.start} disabled={!agents.canContinue}>
            {agents.busy && <Spinner />}
            Link Agents
          </Button>
        </>
      }
    >
      {agents.picker}
    </Modal>
  );
}
