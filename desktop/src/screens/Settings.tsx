import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { WhatIsSentDialog } from "../ui/what-is-sent";
import { RestoredSetupChoices } from "./RestoredSetupChoices";
import { Button as ShadButton } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { withDevice } from "../platform/strings";
import { messageOf } from "../cli/bridge";
import { isConfigGet, isConfigSchema, isSafetyShow, isStatus, signInOf, type CheckerOption, type ConfigGetDoc, type ConfigValue } from "../cli/types";
import { retentionOf } from "../cli/coverage-types";
import { setAppearance, useAppearance, useTheme, type Appearance } from "../theme";
import { Callout } from "../ui/callout";
import { Button, PopUp, SegmentedControl, type PopUpItem } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Icon } from "../ui/icons";
import { Page } from "../ui/layout";
import { AdminCard, Badge, ConfirmDialog, EmptyState, ErrorNote, Loading, Modal, Spinner, StepList, adminManualOf, adminPlanOf, adminPurposeOf, humanize, planFromResult, toolName, useAdminFlow } from "../ui/parts";
import { Toolbar, Window, useShell } from "../ui/window";
import AnalyticsSettings from "./Analytics";
import { BackupButton } from "./BackupData";
import { choiceOf, effortLabel, modelItems, splitChoice } from "./DefaultModel";
import EvidencePrivacy, { isPersonalOnly } from "./EvidencePrivacy";
import LocalData, { ShortenRetention } from "./LocalData";
import BrowserChats, { useBrowserChats } from "./Relay";
import { useAgentSignIn, useRecheckOnFocus } from "./AgentSignIn";
import { Locked } from "./Locked";
import { ConnectOrganization, type SignedInOrganization } from "./SignIn";
import { OrganizationReview } from "./OrganizationReview";
import UpgradeToOpenBox from "./UpgradeToOpenBox";
import { useTeamSuggestionPrefs } from "../ui/TeamSuggestion";
import Uninstall from "./Uninstall";
import { ProtectionLifecycle, useProtectionLifecycleStatus } from "./ProtectionLifecycle";
import { ProviderSession } from "./ProviderSession";
import Resources from "./Resources";
import Storage from "./Storage";
import Vault from "./Vault";
import { SettingsBlock, SettingsItem, SettingsSection } from "./settings-rows";
import { SwitchToPersonal, modeLockOf } from "./SwitchToPersonal";

const CHECK_PREFIX = "safety.checks.";
const AUTONOMOUS_JUDGING_KEY = "local_constraints.autonomous_judging";
/** The tabs that are not a coding tool's own. */
const FIXED_TABS = new Set(["general", "safety", "relay", "privacy", "resources", "storage", "vault"]);
/** Tabs that show another screen's body (Resources, Storage, Vault): no save bar, nothing of Settings' own to load. */
const EMBEDDED_TABS = new Set(["resources", "storage", "vault"]);
/** Tabs that no longer exist, and the tab that took their content. Remove Catalyst is General's last
 *  section now; while an uninstall is unfinished it is the only view. */
const MOVED_TABS: Record<string, string> = { account: "general", upgrade: "general", uninstall: "general", checks: "safety" };
/** What each safety preset does, in a sentence: under the preset picker and as General's Built-in checks. */
const PRESET_TEXT: Record<string, string> = {
  relaxed: "Fewer interruptions. Some checks are off, and the rest warn.",
  recommended: "Catalyst warns about risky actions and about private data leaving your device.",
  lockdown: "Catalyst blocks what its checks find.",
};
/** General's Built-in checks line while the preset is not known yet. */
const BUILT_IN_CHECKS = "Catalyst warns about risky actions and about private data leaving your device. Agents can’t change protected files.";
/** The one check Personal mode can block with: the clear harms. */
const CLEAR_HARM = "safety.checks.clear_harm";
/** A preset's sentence; Personal mode blocks clear harms only, so Lockdown warns on the rest there. */
function presetSentence(preset: string, personalOnly: boolean): string | null {
  if (preset === "lockdown" && personalOnly) return "Catalyst blocks clear harms. Every other check warns, because blocking needs an organization.";
  if (preset === "recommended" && personalOnly) return "Catalyst blocks clear harms, and warns about other risky actions and about private data leaving your device.";
  return PRESET_TEXT[preset] ?? null;
}
/** The company behind an agent's model, for Privacy's What is sent. */
function vendorOf(provider: string): string | null {
  return provider === "claude-code" ? "Anthropic" : provider === "codex" ? "OpenAI" : null;
}
/** Privacy's What is sent line: who reads a request, and through which agent. */
function sentTo(tool: string, vendor: string | null): string {
  return `To understand your requests, Catalyst sends them to ${vendor ? `${vendor} through ${tool}` : tool}, using your plan. Passwords and keys are hidden first.`;
}
/** Safety checks' three switches, each over the engine's checks it stands for. A switch is on while
 *  any of them is not Off; turning it on gives each the preset's mode (Warn when the preset has it off). */
const CHECK_SWITCHES: readonly (readonly [string, string, readonly string[]])[] = [
  ["Risky commands", "Warns when a command could delete files or reach outside this project.", ["threat_in_tool_call"]],
  ["Hidden instructions", "Warns when a file or web page tries to give your agent orders.", ["threat_in_prompt", "threat_in_tool_result"]],
  ["Secret detection", "Warns when passwords, keys or tokens show up in what your agent reads or writes.", ["secret_in_prompt", "secret_in_tool_call", "secret_in_tool_result", "proxy_secret_hold"]],
];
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
/** Show team suggestions (Personal only): kept in this window's storage beside Appearance. */
const SUGGESTIONS_KEY = "app:team-suggestions";
const APP_KEYS = new Set([APPEARANCE_KEY, NOTIFY_KEY, ANALYTICS_KEY, RELAY_KEY, SUGGESTIONS_KEY]);

/** A key that reloads the page where the browser would (⌘R is the app's own Refresh, which keeps
 *  unsaved input): F5, Ctrl+R, and ⌘⇧R or Ctrl+Shift+R. */
function isReloadKey(e: KeyboardEvent): boolean {
  if (e.key === "F5") return true;
  if (e.key.toLowerCase() !== "r" || e.altKey) return false;
  return (e.ctrlKey && !e.metaKey) || (e.metaKey && e.shiftKey);
}

/** The agent tab's rows, in order; any other tool key the CLI adds is listed under Advanced by name.
 *  Each privacy row says what it covers, who receives it and what turning it off changes, as
 *  docs/data-and-privacy.md establishes; {tool} and {device} are filled in. */
const SENT: [string, string][] = [
  ["content_capture", "Send prompts and command text"],
  ["telemetry", "Send activity to OpenBox"],
  ["finops", "Send token usage"],
];
const SENT_ABOUT: Record<"org" | "personal", Record<string, string>> = {
  org: {
    content_capture: "On: your prompts, the agent’s replies and the commands it runs are sent to your organization’s OpenBox dashboard and kept on this {device}. Passwords and keys are hidden first, though Catalyst may miss some. A command your organization’s rules check is sent as written unless Catalyst finds a secret in it. Off: only which files were touched, and when, is kept, so your organization’s rules can’t check what a command or file says. Ask your administrator first.",
    telemetry: "How much {tool} uses its AI model, so Costs can show what you spend. Off: Costs won’t include {tool}.",
    finops: "How much each reply cost and which model wrote it is sent to your organization’s OpenBox dashboard. Off: it’s still kept on this {device} for Costs.",
  },
  personal: {
    content_capture: "Eligible prompts, replies, commands, tool output and file text are saved in local history on this {device}, with recognised secrets redacted. Off: new events keep only paths, event types and timing. Local checks still inspect actions.",
    telemetry: "How much {tool} uses its AI model, so Costs can show what you spend. Off: Costs won’t include {tool}.",
    // Not shown on the personal plan: it reports to an organization only.
    finops: "",
  },
};
const ADVANCED: [string, string, string?][] = [
  ["findings", "Show findings in the chat"],
  ["secret_detection", "Hide passwords and keys", "Catalyst hides them on this {device} before anything is saved or sent. It may miss some."],
  ["realtime_flush", "Send activity straight away"],
  ["org_constraints", "Apply organization rules"],
];
const KNOWN_TOOL_KEYS = new Set([...SENT, ...ADVANCED].map(([k]) => k).concat(["local_constraints.enabled", "local_constraints.action", "approval_hold_ms", ...CHECKER_KEYS, "mode", "backend_url", "core_url", "organization"]));
const MODE_LABEL: Record<string, string> = { off: "Off", monitor: "Warn", enforce: "Block" };
const APPEARANCE: PopUpItem[] = [{ value: "system", label: "System" }, { value: "light", label: "Light" }, { value: "dark", label: "Dark" }];

// Row names for the checks that had them before `safety show` carried titles; every other check uses its own.
const CHECK_TITLES: Readonly<Record<string, string>> = {
  [CHECK_PREFIX + "secret_in_prompt"]: "Secret in prompt",
  [CHECK_PREFIX + "secret_in_tool_call"]: "Secret in an agent action",
  [CHECK_PREFIX + "secret_in_tool_result"]: "Secret in what the agent got back",
  [CHECK_PREFIX + "personal_data"]: "Personal data",
};
// Safety Checks groups every check the engine reports, in this order; one the app does not know yet goes last.
const CHECK_GROUPS: readonly (readonly [string, readonly string[]])[] = [
  ["Secrets and data", ["secret_in_prompt", "secret_in_tool_call", "secret_in_tool_result", "proxy_secret_hold", "personal_data", "personal_data_transfer"]],
  ["Threats", ["clear_harm", "threat_in_prompt", "threat_in_tool_call", "threat_in_tool_result"]],
  ["Organization", ["org_block_list"]],
  ["Catalyst checks", ["self_protection"]],
  ["Production systems", ["cloud_production", "database_destruction", "infrastructure_destruction", "kubernetes_production"]],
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

/** Where Settings keeps the name of the organization it last connected, beside that control plane. */
const ORGANIZATION_KEY = "openbox.organization";

/**
 * The organization name saved when this control plane was connected here, for a CLI that does not
 * report one in `config get`; shown only while the configured control plane is still the one it was
 * saved with.
 */
function savedOrganization(storage: Storage, backend: string): string | null {
  try {
    const saved = JSON.parse(storage.getItem(ORGANIZATION_KEY) ?? "null") as { name?: unknown; backend_url?: unknown } | null;
    return saved && typeof saved.name === "string" && saved.name !== "" && saved.backend_url === backend ? saved.name : null;
  } catch {
    return null;
  }
}

/** Per-agent switches Settings shows once for every selected agent (Agent Sync on General, Save session
 *  content on Privacy): each agent's saved value. */
const SHARED_TOOL_KEYS = ["multiplayer", "content_capture"] as const;
type SharedKey = (typeof SHARED_TOOL_KEYS)[number];
/** Each selected agent's saved value of each shared key: provider → key → value. */
type SharedValues = Readonly<Record<string, Partial<Record<SharedKey, ConfigValue>>>>;

/** Reads one agent's saved values of the shared keys, and hands them up; draws nothing. */
function AgentValues({ provider, generation, onRead }: { provider: string; generation: number; onRead: (provider: string, values: Partial<Record<SharedKey, ConfigValue>>) => void }) {
  const doc = useDocument(["config", "get", "--provider", provider], isConfigGet);
  const { reload } = doc;
  const first = useRef(true);
  useEffect(() => {
    if (first.current) { first.current = false; return; }
    reload();
  }, [generation, reload]);
  useEffect(() => {
    if (!doc.doc) return;
    onRead(provider, Object.fromEntries(doc.doc.values.filter((v) => (SHARED_TOOL_KEYS as readonly string[]).includes(v.key)).map((v) => [v.key, v])));
  }, [doc.doc, provider, onRead]);
  return null;
}

/** Whether a boolean setting is on: on unless turned off. */
const isOn = (v: unknown) => v !== false && v !== "false";

/**
 * A boolean per-agent setting across the selected agents: "on" or "off" when they agree, "mixed" with
 * each agent's state when they differ, null until every agent has been read.
 */
export function sharedState(key: SharedKey, providers: readonly string[], values: SharedValues): { state: "on" | "off" | "mixed"; on: string[]; off: string[] } | null {
  const on: string[] = [];
  const off: string[] = [];
  for (const p of providers) {
    const v = values[p]?.[key];
    if (!v) return null;
    (isOn(v.value) ? on : off).push(p);
  }
  return { state: off.length === 0 ? "on" : on.length === 0 ? "off" : "mixed", on, off };
}

/** A pop-up's items with a disabled placeholder first while nothing is chosen. */
const withNone = (items: PopUpItem[], value: string, label: string) => (value === NONE ? [{ value: NONE, label, disabled: true }, ...items] : items);

/**
 * Settings, a place in the main window: underline tabs for General, each selected agent, Safety
 * Checks, Browser Chats and Privacy, from `config schema` and `config get`, saved with `config set`.
 * Every setting on every tab is held for the save bar until Save (which checks a new model, and
 * confirms a shorter record-keeping time and a Browser Chats change, first); only actions act at
 * once: Connect…, Open notification settings…, Clear all… and Uninstall…. With unsaved changes, switching tabs, leaving
 * Settings or reloading the window asks to save or discard them first.
 */
/** Backup and restore, as one row: Export backup and Restore backup. Nothing where this build has no backup. */
function BackupRow({ onRestored, canPauseProtection }: { onRestored: () => void; canPauseProtection?: boolean }) {
  const { platform } = useApp();
  if (!platform.backupTransfer) return null;
  return (
    <SettingsItem
      title="Backup and restore"
      description={withDevice("Export history, rules and settings with a passphrase, or restore them on this {device}.", platform.strings.device)}
      control={<>
        <BackupButton size="sm" action="export" />
        <BackupButton size="sm" action="import" onRestored={onRestored} canPauseProtection={canPauseProtection} />
      </>}
    />
  );
}

/** Backup and restore on its own, for setup's Settings before Catalyst is set up. */
export function BackupSettings({ onRestored, canPauseProtection }: { onRestored?: () => void; canPauseProtection?: boolean }) {
  const { platform } = useApp();
  const [restoreRevision, setRestoreRevision] = useState(0);
  if (!platform.backupTransfer) return null;
  return <>
    <SettingsSection title="Catalyst">
      <BackupRow onRestored={onRestored ?? (() => setRestoreRevision((previous) => previous + 1))} canPauseProtection={canPauseProtection} />
    </SettingsSection>
    <RestoredSetupChoices key={restoreRevision} />
  </>;
}

export default function Settings(props: { /** Show only this pane, inside another page (Protection → Built-in checks), with its save bar and no window of its own. */ section?: "safety"; /** The tab to open on: General by default; an agent's provider, "safety", "privacy", "resources", "storage" or "vault". */ initialTab?: string; /** A tab to show now, after the page opened. */ showTab?: string; onOpenAgents?: () => void; onOpenHealth?: () => void; onUninstalled?: () => void; onRestored?: () => void }) {
  const { onOpenAgents, onOpenHealth, onUninstalled } = props;
  const { platform, uninstallPending, storage, documents } = useApp();
  const { guardLeave, connectCodingTools, navigate } = useShell();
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
  // Remove Catalyst is a tab of its own; while an uninstall is unfinished it is the only one, so a
  // relaunch resumes it there.
  const available = tab && !platform.upcoming?.has(tab) && (FIXED_TABS.has(tab) || providers.includes(tab));
  const shown = props.section ?? (uninstallPending ? "uninstall" : available ? tab : "general");
  const schema = useDocument(uninstallPending ? null : ["config", "schema"], isConfigSchema);
  const safety = useDocument(uninstallPending ? null : ["safety", "show"], isSafetyShow);
  const values = useDocument(!uninstallPending && status.doc ? (current ? ["config", "get", "--provider", current] : ["config", "get"]) : null, isConfigGet);
  // A tab asked for while the page is open (a tour step about that tab) is shown as if it were chosen.
  useEffect(() => {
    if (props.showTab) pick(MOVED_TABS[props.showTab] ?? props.showTab);
    if (props.showTab === "upgrade") setDialog("upgrade");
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
  const suggestions = useTeamSuggestionPrefs();
  // Every selected agent's own Multiplayer, read again after each save.
  const [shared, setShared] = useState<SharedValues>({});
  const [sharedGeneration, setSharedGeneration] = useState(0);
  const onAgentValues = useCallback((provider: string, v: Partial<Record<SharedKey, ConfigValue>>) => setShared((prev) => ({ ...prev, [provider]: v })), []);
  const [verifying, setVerifying] = useState(false);
  const [applied, setApplied] = useState<Applied[]>([]);
  // The sidebar's Upgrade to OpenBox opens General with the comparison.
  const [dialog, setDialog] = useState<"connect" | "switch" | "upgrade" | "sent" | null>(props.initialTab === "upgrade" ? "upgrade" : null);
  // The organization's name Upgrade to OpenBox asked for, handed to the sign-in.
  const [organizationDraft, setOrganizationDraft] = useState("");
  // The server address it was given, for an organization that hosts OpenBox itself.
  const [serverDraft, setServerDraft] = useState("");
  const [restoreRevision, setRestoreRevision] = useState(0);
  // The agent whose connection is being checked with a fresh chat.
  const [checkingTool, setCheckingTool] = useState<string | null>(null);
  const paused = useProtectionLifecycleStatus(platform.protectionLifecycle).state?.phase === "paused";
  const showAllChecks = props.section === "safety";
  // Let my agent decide, chosen and waiting on its confirmation.
  const [confirmAgent, setConfirmAgent] = useState(false);
  // The organization last connected from here, with the agents a fresh status confirmed it governs.
  const [connected, setConnected] = useState<{ name: string; providers: string[] } | null>(null);
  // A shorter record-keeping time waiting on its confirmation, and the move held for unsaved changes.
  const [shorten, setShorten] = useState<number | null>(null);
  const shortenAnswer = useRef<((yes: boolean) => void) | null>(null);
  const [leaving, setLeaving] = useState<{ go: () => void } | null>(null);
  const unloading = useRef(false);
  // What the last Save read back differently from what it wrote, or that it could not read back.
  const [readBack, setReadBack] = useState<string[]>([]);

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
  // The organization's policy could not be reached on the last delivery: the engine denies what needs its
  // decision (fail closed). Said as is; never read as a fall back to Personal.
  const policyUnreachable = status.doc?.health_reasons?.find((r) => r.code.endsWith(".policy_unreachable"));
  const governed = new Set(status.doc?.tools.filter((t) => t.selected && t.governed).map((t) => t.provider) ?? []);
  const changes = Object.keys(draft).length;
  const pendingApply = applied.some((c) => c.applies === "reinit");
  // Every tab is a form with the save bar, but the unfinished-uninstall view and the tabs that show
  // another screen, which act at once.
  const formTab = shown !== "uninstall" && !EMBEDDED_TABS.has(shown);
  // The agent and Safety Checks tabs wait for their documents; General, Browser Chats and Privacy show as they load.
  const formLoads = formTab && shown !== "relay" && shown !== "privacy";
  const ready = schema.doc !== null && values.doc !== null;

  /** A setting's saved value: the CLI's, or for the app's own settings where the app keeps it. */
  const savedOf = (key: string): unknown => {
    if (key === APPEARANCE_KEY) return appearance;
    if (key === NOTIFY_KEY) return notify.on;
    if (key === ANALYTICS_KEY) return status.doc?.analytics?.consent === "granted";
    if (key === RELAY_KEY) return chats.on;
    if (key === SUGGESTIONS_KEY) return !suggestions.hidden;
    if (key === AUTONOMOUS_JUDGING_KEY) return byKey.get(key)?.value === true;
    return byKey.get(key)?.value;
  };
  /** A shared setting across the selected agents, this tab's agent read with the rest of its values. */
  const sharedAcross = (key: SharedKey) => sharedState(key, providers, current ? { ...shared, [current]: Object.fromEntries(SHARED_TOOL_KEYS.flatMap((k) => (byKey.get(k) ? [[k, byKey.get(k)]] : []))) } : {});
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

  // The default model is machine-wide: it runs Costs classification, Work Receipts and rule checks.
  const defaultProvider = shownText("inference.default.provider");
  const defaultModel = shownText("inference.default.model");
  const defaultEffort = shownText("inference.default.effort");
  const defaultEfforts = optionOf(defaultProvider)?.models.find((m) => m.model === defaultModel)?.efforts ?? [];
  // A chosen model whose agent is signed out shows Sign in…; coming back to the window reads again.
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
  // Personal mode offers Off and Warn only, except for clear harms: a saved Block warns there. A lock is the administrator's and shows as set.
  const effectiveCheckMode = (key: string, value: string) => personalOnly && key !== CLEAR_HARM && value === "enforce" ? "monitor" : value;
  const checkMode = (key: string) => {
    const lockedMode = checkLocked(key) ? checkOf(key)?.mode : undefined;
    return lockedMode ?? effectiveCheckMode(key, key in draft ? String(draft[key]) : fromPreset(key)?.mode ?? String(byKey.get(key)?.value ?? ""));
  };
  /** True while a check differs from what `level` gives it, read with `modeOf`. */
  const differs = (level: string, modeOf: (key: string) => string) => checks.some(([key]) => {
    const want = checkOf(key)?.presets?.[level]?.mode;
    return want !== undefined && effectiveCheckMode(key, modeOf(key)) !== effectiveCheckMode(key, want);
  });
  const savedPreset = String(byKey.get("safety.preset")?.value ?? "");
  // Saving the level the checks already differ from clears their overrides, so picking it is a change.
  const savedCustom = differs(savedPreset, (key) => String(byKey.get(key)?.value ?? ""));

  function change(key: string, v: unknown) {
    changeAll({ [key]: v });
  }

  function changeAll(updates: Record<string, unknown>) {
    save.setError(null);
    setReadBack([]);
    setDraft((d) => {
      const next = { ...d, ...updates };
      for (const [key, v] of Object.entries(updates)) {
        // A new strictness is a fresh starting point: it drops unsaved edits to the checks it sets.
        if (key === "safety.preset") for (const c of safety.doc?.checks ?? []) if (c.presets) delete next[CHECK_PREFIX + c.check];
        // Saving a value read from a damaged file rewrites the file, so even the same value is a change.
        // A shared setting the agents disagree on is a change whichever way it is set.
        const disagreed = (SHARED_TOOL_KEYS as readonly string[]).includes(key) && sharedAcross(key as SharedKey)?.state === "mixed";
        if (v === savedOf(key) && !(key === "safety.preset" && savedCustom) && !disagreed && byKey.get(key)?.source !== "invalid") delete next[key];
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
    setReadBack([]);
    const off: string[] = [];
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
      // A per-agent setting General shows once goes to every selected agent, not only the one read.
      const sharedChanges = Object.fromEntries(Object.entries(config).filter(([key]) => (SHARED_TOOL_KEYS as readonly string[]).includes(key)));
      if (Object.keys(sharedChanges).length > 0) {
        for (const p of providers) {
          if (p === current) continue;
          const writable = Object.fromEntries(Object.entries(sharedChanges).filter(([key]) => shared[p]?.[key as SharedKey]?.read_only !== true));
          if (Object.keys(writable).length === 0) continue;
          const other = await save.run(["config", "set"], { provider: p, changes: writable });
          if (!other || other.kind !== "result" || !other.ok) {
            const names = Object.keys(writable).map(titleOf);
            save.setError(`${names.join(" and ")} ${names.length === 1 ? "was" : "were"} saved for ${toolName(current ?? "")} but not for ${toolName(p)}. Save again to try again.`);
            setSharedGeneration((g) => g + 1);
            values.reload();
            return false;
          }
        }
        setSharedGeneration((g) => g + 1);
      }
      settle(Object.keys(config));
      // Read the values back: the rows then show what the tool now holds, and a value that did not
      // take is named with who set it.
      const fresh = await documents.load(current ? ["config", "get", "--provider", current] : ["config", "get"], isConfigGet);
      safety.reload();
      off.push(...mismatches(fresh, config));
    }
    if (APPEARANCE_KEY in held) {
      setAppearance(held[APPEARANCE_KEY] as Appearance, storage);
      settle([APPEARANCE_KEY]);
    }
    if (NOTIFY_KEY in held) {
      try {
        await notify.save(held[NOTIFY_KEY] === true);
      } catch {
        save.setError("Couldn’t save notification settings. Try again.");
        return false;
      }
      settle([NOTIFY_KEY]);
    }
    if (ANALYTICS_KEY in held) {
      const share = held[ANALYTICS_KEY] === true;
      const out = await save.run(["analytics", share ? "enable" : "disable"]);
      if (!out || out.kind !== "result" || !out.ok) return false;
      settle([ANALYTICS_KEY]);
      const fresh = await documents.load(STATUS_SUMMARY_ARGS, isStatus);
      if (!fresh) off.push("Catalyst couldn’t confirm the change to Share app analytics.");
      else if ((fresh.analytics?.consent === "granted") !== share) off.push(`Catalyst couldn’t confirm the change to Share app analytics. It’s still ${share ? "off" : "on"}.`);
    }
    if (RELAY_KEY in held) {
      if (!(await chats.change(held[RELAY_KEY] === true ? "enable" : "disable"))) return false;
      settle([RELAY_KEY]);
    }
    if (SUGGESTIONS_KEY in held) {
      suggestions.setShown(held[SUGGESTIONS_KEY] === true);
      settle([SUGGESTIONS_KEY]);
    }
    setReadBack(off);
    return true;
  }

  /** The saved settings `fresh` reads differently from what was written, each with who set it. */
  function mismatches(fresh: ConfigGetDoc | null, wrote: Record<string, unknown>): string[] {
    if (!fresh) return ["Catalyst couldn’t read the settings back to confirm the change. Reopen Settings to check them."];
    const read = new Map(fresh.values.map((v) => [v.key, v]));
    return Object.entries(wrote).flatMap(([key, want]) => {
      const now = read.get(key);
      if (!now || String(now.value) === String(want)) return [];
      const by = now.source === "env" ? ` Another program on this ${platform.strings.device} controls this setting.` : now.source === "managed" ? " Your organization controls this setting." : "";
      return [`${titleOf(key)} reads ${shownAs(now.value)} after saving.${by}`];
    });
  }

  function discard() {
    setDraft({});
    save.setError(null);
    setReadBack([]);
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
    windowClose?.setHeld(dirty).catch((e: unknown) => console.error("Catalyst could not hold the window's close", e));
  }, [windowClose, dirty]);
  useEffect(() => {
    if (!windowClose) return;
    let live = true;
    let off: (() => void) | null = null;
    const close = () => void windowClose.close().catch((e: unknown) => console.error("Catalyst could not close the window", e));
    windowClose
      .onCloseRequested(() => {
        if (!latestHold.current(close)) close();
      })
      .then(
        (unlisten) => (live ? (off = unlisten) : unlisten()),
        (e: unknown) => console.error("Catalyst could not listen for the window's close", e),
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

  /** Linked and confirmed: remember the organization's name for this control plane, and say the rules apply. */
  function organizationConnected(signedIn: SignedInOrganization, linked: string[]) {
    if (signedIn.organization) {
      try {
        storage.setItem(ORGANIZATION_KEY, JSON.stringify({ name: signedIn.organization, backend_url: signedIn.backendUrl }));
      } catch {
        // The name is only shown; a storage failure leaves it out.
      }
    }
    setConnected({ name: signedIn.organization, providers: linked });
    accountDone();
  }

  /** A switch row for one setting; none when the CLI does not list the key. */
  const toggle = (key: string, title: string, description?: string, note?: ReactNode) =>
    specOf(key) && (
      <SettingsItem
        key={key}
        className="items-center"
        title={title}
        description={description}
        control={<Switch checked={shownValue(key) === true} aria-label={title} disabled={save.busy || byKey.get(key)?.read_only === true} onCheckedChange={(v) => change(key, v)} />}
      >
        {note}
        <Locked value={byKey.get(key)} />
      </SettingsItem>
    );

  /** A saved model OpenBox can't use now: kept chosen, with what to do about it. */
  const unavailable = (option?: CheckerOption) => option && !option.available && <UnavailableModelNote option={option} onSignedIn={values.reload} />;

  /** The model and effort rows for a pair of keys: one list across agents, `first`'s models first. */
  const modelRows = (o: { model: string; /** The row's title, when not the model's own label. */ title?: string; effortLabel: string; provider: string; modelId: string; effort: string; efforts: string[]; first?: string; disabled: boolean; description?: string; onModel: (provider: string, model: string, efforts: string[]) => void; onEffort: (effort: string) => void }) => {
    const value = o.provider && o.modelId ? choiceOf(o.provider, o.modelId) : NONE;
    const options = o.provider && !optionOf(o.provider) && o.modelId ? [...checkerOptions, { provider: o.provider, available: true, models: modelsOf(o.provider) }] : checkerOptions;
    const items = modelItems(options, { first: o.first, chosen: value === NONE ? "" : value });
    const effortValue = o.efforts.includes(o.effort) ? o.effort : NONE;
    return (
      <>
        <SettingsItem
          className="items-center"
          title={o.title ?? o.model}
          description={o.description}
          control={
            <PopUp
              label={o.model}
              value={value}
              items={withNone(items, value, "Choose a model")}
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
        </SettingsItem>
        <SettingsItem
          className="items-center"
          title="Effort"
          control={<PopUp label={o.effortLabel} value={effortValue} items={withNone(o.efforts.map((e) => ({ value: e, label: effortLabel(e) })), effortValue, "Choose effort")} disabled={o.disabled || o.efforts.length === 0} onChange={o.onEffort} />}
        />
      </>
    );
  };

  const delegateOn = shownValue(AUTONOMOUS_JUDGING_KEY) === true;
  const savedPresetName = safety.doc?.preset ?? savedPreset;
  /** A shared per-agent switch shown once (Agent Sync, Save session content): every agent's value. */
  const sharedSwitch = (key: SharedKey, title: string, description: ReactNode, note?: ReactNode) => {
    if (!specOf(key)) return null;
    const across = sharedAcross(key);
    const mixed = !(key in draft) && across?.state === "mixed";
    const locked = byKey.get(key)?.read_only === true;
    const list = (ps: string[]) => ps.map(toolName).join(", ");
    return (
      <SettingsItem
        key={key}
        title={title}
        description={<>
          {description}
          {providers.length > 1 && " Applies to every agent."}
          {mixed && across && <span className="mt-1 block text-foreground" data-mixed="">Mixed: on for {list(across.on)}, off for {list(across.off)}. Saving sets it for every agent.</span>}
        </>}
        control={<Switch checked={mixed ? false : isOn(shownValue(key))} aria-label={title} aria-description={mixed ? "Mixed" : undefined} disabled={save.busy || locked} onCheckedChange={(on) => change(key, on)} />}
      >
        {note}
        <Locked value={byKey.get(key)} />
      </SettingsItem>
    );
  };
  const defaultModelRows = (title?: string) => ready && specOf("inference.default.model") && modelRows({
    model: "Default model",
    title,
    effortLabel: "Default effort",
    provider: defaultProvider,
    modelId: defaultModel,
    effort: defaultEffort,
    efforts: defaultEfforts,
    disabled: save.busy || byKey.get("inference.default.model")?.read_only === true,
    description: defaultProvider ? "Reads your requests and writes rules from them." : "Choose the model that reads your requests and writes rules from them.",
    onModel: (provider, model, list) => changeAll({ "inference.default.provider": provider, "inference.default.model": model, "inference.default.effort": effortFor(list, defaultEffort) }),
    onEffort: (e) => change("inference.default.effort", e),
  });

  let body: ReactNode = null;
  if (shown === "general") {
    const initialBackend = org ? String(byKey.get("backend_url")?.value ?? "") : "";
    const connectBlocked = account.busy || (!connectCodingTools && (!values.doc || !status.doc));
    // A managed or environment mode wins over a switch, so none is offered while one is set.
    const modeLock = modeLockOf(byKey.get("mode"));
    // The CLI's own record of the login wins; the app's copy covers an older CLI that has none.
    const reported = byKey.get("organization");
    const organizationName = !org ? null
      : reported && reported.source !== "invalid" && reported.source !== "unset" && typeof reported.value === "string" && reported.value !== "" ? reported.value
      : reported?.source === "unset" ? null
      : savedOrganization(storage, initialBackend);
    const relink = org && governed.size > 0 && !status.doc?.tools.some((t) => t.needs_registration);
    const connectOrganization = (name = "", server = "") => {
      if (connectBlocked) return setDialog(null);
      if (connectCodingTools) {
        setDialog(null);
        connectCodingTools("org");
      } else {
        setOrganizationDraft(name);
        setServerDraft(server);
        setDialog("connect");
      }
    };
    body = (
      <>
        <SettingsSection title="Who decides">
          <SettingsItem
            title="Built-in checks"
            description={presetSentence(savedPresetName, personalOnly) ?? BUILT_IN_CHECKS}
            control={<Button variant="secondary" size="sm" onClick={() => navigate("rules")}>Change in Rules</Button>}
          />
          {ready && specOf(AUTONOMOUS_JUDGING_KEY) && (
            <SettingsItem
              title="Let my agent decide"
              description={delegateOn ? "If Catalyst stops an action, the agent can let itself try once more. It can still leave a decision to you." : "You decide whether a paused action can be tried again."}
              control={
                <Switch
                  checked={delegateOn}
                  aria-label="Let my agent decide"
                  disabled={save.busy || byKey.get(AUTONOMOUS_JUDGING_KEY)?.read_only === true}
                  // Giving answers away is confirmed first; taking them back is not.
                  onCheckedChange={(on) => (on ? setConfirmAgent(true) : change(AUTONOMOUS_JUDGING_KEY, false))}
                />
              }
            >
              <Locked value={byKey.get(AUTONOMOUS_JUDGING_KEY)} />
            </SettingsItem>
          )}
          {/* Agent Sync: setup offers it and says it can be changed here. On unless turned off. It is each
              agent's own setting: General shows it once and saves it to every selected agent. */}
          {sharedSwitch("multiplayer", "Agent Sync", withDevice("Let chats in the same project see what each other is editing on this {device}.", platform.strings.device))}
        </SettingsSection>
        {providers.filter((p) => p !== current).map((p) => <AgentValues key={p} provider={p} generation={sharedGeneration} onRead={onAgentValues} />)}

        {(platform.protectionLifecycle || platform.backupTransfer) && (
          <SettingsSection title="Catalyst">
            {platform.protectionLifecycle && <ProtectionLifecycle bridge={platform.protectionLifecycle} />}
            <BackupRow onRestored={props.onRestored ?? (() => setRestoreRevision((r) => r + 1))} canPauseProtection={!connectCodingTools && !uninstallPending} />
          </SettingsSection>
        )}
        {platform.backupTransfer && <RestoredSetupChoices key={restoreRevision} />}

        <SettingsSection title="Your plan">
          <SettingsItem
            title={org ? <>Team{organizationName && <> · <span data-user-content>{organizationName}</span></>}</> : "Personal"}
            description={org ? "Your organization’s rules apply." : "Use Security Check and personal rules for free."}
            control={
              <Button variant="secondary" size="sm" onClick={() => setDialog("upgrade")}>
                {org ? "Manage" : "Upgrade to the Team plan"}
              </Button>
            }
          >
            {org && policyUnreachable && <div className="mt-1"><ErrorNote message={policyUnreachable.summary} /></div>}
          </SettingsItem>
          {org && initialBackend && (
            <SettingsItem
              title="Dashboard address"
              description={<span data-user-content className="font-mono text-xs break-all">{initialBackend}</span>}
              control={
                <Button variant="secondary" size="sm" onClick={() => connectOrganization()} disabled={connectBlocked}>
                  Sign in again…
                </Button>
              }
            />
          )}
          {personal && (
            <SettingsItem
              title="Show team suggestions"
              description="Show tips about team features as you work."
              control={<Switch checked={shownValue(SUGGESTIONS_KEY) === true} aria-label="Show team suggestions" disabled={save.busy} onCheckedChange={(on) => change(SUGGESTIONS_KEY, on)} />}
            />
          )}
          {org && connected && (
            <SettingsBlock role="status" className="text-foreground">
              {connected.name ? <>Connected to <span data-user-content>{connected.name}</span>. </> : "Connected. "}
              {`Your organization’s rules apply to ${connected.providers.map(toolName).join(", ")}.`}
            </SettingsBlock>
          )}
          {(account.events.length > 0 || account.error) && (
            <SettingsBlock className="flex flex-col gap-2">
              <StepList events={account.events} />
              <ErrorNote message={account.error} />
            </SettingsBlock>
          )}
        </SettingsSection>
        <AdminCard flow={switchAdmin} />

        {providers.length === 0 && ready && specOf("inference.default.model") && (
          <SettingsSection title="Model">{defaultModelRows()}</SettingsSection>
        )}

        <SettingsSection title="Appearance and notifications">
          <AppearanceRow value={shownText(APPEARANCE_KEY)} disabled={save.busy} onChange={(v) => change(APPEARANCE_KEY, v)} />
          <NotifyRow personal={personalOnly} checked={shownValue(NOTIFY_KEY) === true} loadError={notify.error} disabled={save.busy || notify.on === null} onChange={(on) => change(NOTIFY_KEY, on)} />
        </SettingsSection>

        {confirmAgent && (
          <ConfirmDialog title="Let your agent decide?" confirmLabel="Let my agent decide" onCancel={() => setConfirmAgent(false)}
            onConfirm={() => { setConfirmAgent(false); change(AUTONOMOUS_JUDGING_KEY, true); }}>
            <p>When Catalyst stops an action, the agent can allow it once without asking you. It can still leave a decision to you.</p>
            <p>You can see what it decided in the chat. Rules set to Block still block, and the agent can never approve changes to protected files or skip an unfinished Security Check.</p>
          </ConfirmDialog>
        )}
        {dialog === "connect" && (
          <ConnectOrganization
            again={org}
            linkRegistered={relink}
            initialBackend={serverDraft || initialBackend}
            initialCore={org ? String(byKey.get("core_url")?.value ?? "") : ""}
            initialOrganization={organizationDraft}
            onClose={() => setDialog(null)}
            onSignedIn={accountDone}
            review={relink ? undefined : (signedIn, back) => <OrganizationReview signedIn={signedIn} onBack={back} onConnected={organizationConnected} />}
          />
        )}
        {dialog === "upgrade" && (
          <UpgradeToOpenBox
            onClose={() => setDialog(null)}
            onConnect={(name, server) => connectOrganization(name, server)}
            connected={org ? { name: organizationName } : undefined}
            onDisconnect={governed.size > 0 && !account.busy && !switchAdmin.busy ? () => setDialog("switch") : undefined}
            disconnectNote={modeLock}
          />
        )}
        {dialog === "switch" && !modeLock && (
          <SwitchToPersonal agents={[...governed]} controlPlane={initialBackend || undefined} onConfirm={() => void switchToStandalone()} onCancel={() => setDialog(null)} />
        )}
      </>
    );
  } else if (shown === "safety") {
    const presetSpec = specOf("safety.preset");
    const presetValue = shownText("safety.preset");
    const custom = presetValue !== "" && differs(presetValue, checkMode);
    const groups = [...CHECK_GROUPS, ["Other checks", []] as const].map(([title, ids]) => [
      title,
      ids.length > 0 ? ids.flatMap((id) => checks.filter(([key]) => key === CHECK_PREFIX + id)) : checks.filter(([key]) => !GROUPED_CHECKS.has(key)),
    ] as const).filter(([, rows]) => rows.length > 0);
    const presetLocked = byKey.get("safety.preset")?.read_only === true;
    body = ready && (
      <>
        {presetSpec && (
          <SettingsSection title="Safety preset">
            <SettingsBlock className="flex flex-col gap-2">
              <SegmentedControl
                label="Safety preset"
                options={(presetSpec.values ?? []).map((v) => ({ value: v, label: humanize(v) }))}
                value={custom ? null : presetValue || null}
                disabled={save.busy || presetLocked}
                onChange={(v) => change("safety.preset", v)}
              />
              <p className="text-sm text-muted-foreground" data-slot="preset-text">
                {custom
                  ? "Custom: you’ve changed some checks. Choose a preset to reset them."
                  : presetSentence(presetValue, personalOnly) ?? ""}
                {checks.some(([key]) => key === CHECK_PREFIX + "cloud_production") && " Production systems checks stay off until you turn them on."}
                {" "}{withDevice("Checks run on this {device}, and Catalyst keeps a short record of each finding here. Turn a check off to stop its warnings.", platform.strings.device)}
              </p>
              <Locked value={byKey.get("safety.preset")} />
            </SettingsBlock>
          </SettingsSection>
        )}
        {CHECK_SWITCHES.some(([, , ids]) => ids.some((id) => checks.some(([key]) => key === CHECK_PREFIX + id))) && (
          <SettingsSection title="Checks">
            {CHECK_SWITCHES.map(([title, description, ids]) => {
              const keys = ids.map((id) => CHECK_PREFIX + id).filter((key) => checks.some(([k]) => k === key));
              if (keys.length === 0) return null;
              const open = keys.filter((key) => !checkLocked(key));
              const on = keys.some((key) => checkMode(key) !== "off");
              const set = (next: boolean) => changeAll(Object.fromEntries(open.map((key) => {
                const want = checkOf(key)?.presets?.[presetValue]?.mode;
                return [key, next ? (want && want !== "off" ? want : "monitor") : "off"];
              })));
              return (
                <SettingsItem key={title} title={title} description={description}
                  control={<Switch checked={on} aria-label={title} disabled={save.busy || open.length === 0} onCheckedChange={set} />} />
              );
            })}
          </SettingsSection>
        )}
        {groups.length > 0 && (
          <Disclosure summary="Every check" defaultOpen={showAllChecks}>
            <div className="flex flex-col gap-7 pt-3">
              {groups.map(([title, rows]) => (
                <SettingsSection key={title} title={title}>
                  {rows.map(([key, name]) => {
                    const measured = personalOnly ? undefined : checkOf(key)?.measured?.trim();
                    const locked = checkLocked(key);
                    return (
                      <SettingsItem
                        key={key}
                        title={name}
                        description={checkOf(key)?.description}
                        control={<PopUp label={name} value={checkMode(key) || NONE} items={(specOf(key)?.values ?? []).filter((v) => !(personalOnly && key !== CLEAR_HARM && v === "enforce" && !locked && checkMode(key) !== "enforce")).map((v) => ({ value: v, label: MODE_LABEL[v] ?? humanize(v) }))} disabled={save.busy || locked} onChange={(v) => change(key, v)} />}
                      >
                        <Locked value={byKey.get(key)} />
                        {/* A server lock reaches the engine, not the config: say who set it. */}
                        {locked && !byKey.get(key)?.read_only && <p data-slot="locked-note" className="mt-0.5 text-xs text-muted-foreground">Set by your organization</p>}
                        {/* A mode your own answers moved: say how, and that choosing one yourself pins it. */}
                        {measured && !(key in draft) && <p data-slot="measured-note" className="mt-0.5 max-w-(--width-md) text-xs text-muted-foreground">Changed by your answers: {measured}. If you set it yourself, Catalyst won’t change it again.</p>}
                      </SettingsItem>
                    );
                  })}
                </SettingsSection>
              ))}
            </div>
          </Disclosure>
        )}
        {!presetSpec && checks.length === 0 && (
          <EmptyState title="Safety checks aren’t available">
            <p>Update Catalyst, then check again.</p>
            <Button variant="secondary" size="sm" className="mt-3" onClick={() => { schema.reload(); values.reload(); }}>
              Check again
            </Button>
          </EmptyState>
        )}
      </>
    );
  } else if (shown === "relay") {
    body = <BrowserChats chats={chats} checked={shownValue(RELAY_KEY) === true} disabled={save.busy} onChange={(on) => change(RELAY_KEY, on)} />;
  } else if (shown === "privacy") {
    const days = shownValue("retention_days");
    const model = toolName(defaultProvider || providers[0] || "claude-code");
    const when = specOf("content_capture")?.applies === "reinit"
      ? "Applies after each agent is set up again."
      : "Applies from now on. Older records, and your agents’ own chat history, are kept.";
    body = (
      <>
        {/* Never "your activity stays on this device" alone: the model provider sees what it needs. */}
        <SettingsSection title="Your data">
          <SettingsItem
            title="What is sent"
            description={<>
              {sentTo(model, vendorOf(defaultProvider || providers[0] || "claude-code"))}
              {!personalOnly && withDevice(" Everything else stays on this {device} unless you send it to your organization below.", platform.strings.device)}{" "}
              <Button variant="link" size="sm" className="h-auto p-0 align-baseline" onClick={() => setDialog("sent")}>What is sent?</Button>
            </>}
          />
          {providers.length > 0 && sharedSwitch(
            "content_capture",
            "Save chat content",
            personalOnly ? "Keep prompts and action details in local history." : SENT_ABOUT.org.content_capture,
            <p data-slot="applies-note" className="mt-0.5 text-xs text-muted-foreground">{when}</p>,
          )}
          <AnalyticsSettings consent={status.doc?.analytics?.consent} checked={shownValue(ANALYTICS_KEY) === true} disabled={save.busy} onChange={(share) => change(ANALYTICS_KEY, share)} />
        </SettingsSection>
        <LocalData retention={byKey.get("retention_days")} days={typeof days === "number" ? days : null} effectiveDays={retentionOf(status.doc?.retention)?.retain_days} disabled={save.busy} onChange={(d) => change("retention_days", d)} />
        <EvidencePrivacy status={status.doc} onOpen={pick} />
        {dialog === "sent" && <WhatIsSentDialog provider={model} organization={!personalOnly} analytics={shownValue(ANALYTICS_KEY) === true} onClose={() => setDialog(null)} />}
      </>
    );
  } else if (shown === "resources") {
    body = <Resources embedded />;
  } else if (shown === "storage") {
    body = <Storage embedded />;
  } else if (shown === "vault") {
    body = <Vault embedded />;
  } else if (shown !== "uninstall" && current && ready) {
    const name = toolName(current);
    const activityTitle = personalOnly ? "Activity settings" : "Sent to your organization";
    const goalOn = shownValue("local_constraints.enabled") !== false;
    const autonomousJudgingOn = shownValue(AUTONOMOUS_JUDGING_KEY) === true;
    const extra = keys.filter((k) => k.scope !== "machine" && k.type === "bool" && !KNOWN_TOOL_KEYS.has(k.key));
    const protectedHere = governed.has(current);
    const sent = SENT.filter(([key]) => key !== "content_capture" && !(personalOnly && key === "finops")).filter(([key]) => specOf(key));
    body = (
      <>
        {status.doc && !protectedHere && (
          <Callout
            tone="warn"
            title={`${name} isn’t checked yet`}
            action={
              onOpenAgents && (
                <Button variant="secondary" size="sm" onClick={onOpenAgents}>
                  Set up {name}
                </Button>
              )
            }
          />
        )}
        <SettingsSection title={name}>
          <SettingsItem
            title="Connection"
            description={paused ? "Catalyst is paused. Your agents are running without checks." : protectedHere ? `Catalyst checks ${name}’s actions on this ${platform.strings.device}.` : `${name} isn’t set up for Catalyst yet.`}
            control={paused ? <Badge tone="warn">Paused</Badge> : protectedHere ? <Badge tone="ok">Checks on</Badge> : <Badge>Not set up</Badge>}
          />
          {defaultModelRows("Model for understanding your requests")}
          {platform.bundledSessions && protectedHere && (
            <SettingsItem
              title="Check the connection"
              description={`Start a fresh chat to confirm Catalyst can see ${name} at work.`}
              control={<Button variant="secondary" size="sm" onClick={() => setCheckingTool(current)}>Open {name}</Button>}
            />
          )}
        </SettingsSection>
        {sent.length > 0 && (
          <SettingsSection title={activityTitle}>
            {/* Personal mode sends nothing to an organization: token usage reporting is not shown, and
                activity reads as what it is on this device, a record of token usage. */}
            {sent.map(([key, title]) => {
              const about = withDevice(SENT_ABOUT[personalOnly ? "personal" : "org"][key] ?? "", platform.strings.device).replaceAll("{tool}", name) || undefined;
              if (key === "telemetry" && personalOnly) return toggle(key, "Record token usage", about);
              return toggle(key, title, about);
            })}
          </SettingsSection>
        )}
        <SettingsSection title="Goal and chat rules">
          {toggle("local_constraints.enabled", "Remember goals and chat rules")}
          {specOf("inference.provider") &&
            modelRows({
              model: "Checking model",
              title: "Model for checking actions",
              effortLabel: "Checking effort",
              provider: checkerProvider,
              modelId: selected,
              effort,
              efforts,
              first: current,
              disabled: save.busy || (!goalOn && !autonomousJudgingOn) || byKey.get("inference.provider")?.read_only === true,
              description: "Checks each action against your goal and rules.",
              onModel: (provider, model, list) => changeAll({ "inference.provider": provider === current ? CHECKER_SAME : provider, "inference.model": model, "inference.effort": effortFor(list, effort) }),
              onEffort: (e) => change("inference.effort", e),
            })}
        </SettingsSection>
        <Disclosure summary="Advanced">
          <div className="mt-2 flex flex-col">
            {ADVANCED.filter(([key]) => key !== "org_constraints" || org).map(([key, title, description]) => toggle(key, title, description && withDevice(description, platform.strings.device)))}
            {extra.map((k) => toggle(k.key, labelOf(k.key)))}
            {specOf("approval_hold_ms") && (personal ? (
              <SettingsItem title="Ask" description={`Catalyst pauses the action. You answer in ${name}’s chat, unless you’ve let your agent decide.`} />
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
        {checkingTool === current && platform.bundledSessions && (
          <ProviderSession provider={current} sessions={platform.bundledSessions} onClose={() => { setCheckingTool(null); status.reload(); }} />
        )}
      </>
    );
  }
  if (!body && formLoads && !ready && !(schema.error ?? values.error)) body = <Loading label="Loading settings…" />;
  // Until the status is in, the mode and which agents have tabs are not known yet.
  if (!status.doc && !status.error && !uninstallPending && !EMBEDDED_TABS.has(shown)) body = <Loading label="Loading settings…" />;

  // Browser Chats is outside this release: its tab stays only while it is on, so it can be turned off.
  const relayOn = byKey.get(RELAY_KEY)?.value === true || shown === "relay";
  const tabs: [string, string][] = [
    ["general", "General"],
    ...providers.map((p) => [p, toolName(p)] as [string, string]),
    ["safety", "Safety checks"],
    ...(relayOn ? [["relay", "Browser chats"] as [string, string]] : []),
    ["privacy", "Privacy"],
    ["resources", "Resources"],
    ["storage", "Storage"],
    ["vault", "Vault"],
  ];
  const protective = draft[AUTONOMOUS_JUDGING_KEY] === true || Object.keys(draft).some(isProtective);

  const content = (
    <>
      {announcement && <p className="sr-only" role="status" aria-live="polite">{announcement}</p>}
      <div className="flex min-h-full flex-col">
        {/* Each block, not the page, stops at a form's width: capping the page would also cap its
            gutter, so the column narrowed as the window widened. */}
        <Page className="gap-7 *:max-w-(--width-2xl)">
          {!EMBEDDED_TABS.has(shown) && <ErrorNote title="Couldn’t load settings" message={status.error ?? schema.error ?? values.error} />}
          {readBack.length > 0 && (
            <Callout tone="warn" title="A saved setting didn’t take effect">
              {readBack.map((line) => <p key={line}>{line}</p>)}
            </Callout>
          )}
          {body}
          {/* General's last section, and the whole page while a removal is unfinished. One element in one
              place, so starting a removal from General (which switches to the removal view) keeps it mounted
              with its progress and administrator step. */}
          {(shown === "uninstall" || shown === "general") && <SettingsSection title="Remove Catalyst"><Uninstall onOpenHealth={onOpenHealth ?? (() => undefined)} onUninstalled={onUninstalled ?? (() => undefined)} /></SettingsSection>}
        </Page>
        {/* An opaque card under a brand tint and a brand edge, so the bar stands apart from the cards
            scrolling beneath it in both themes. */}
        {formTab && changes > 0 && (
          <div role="region" aria-label="Unsaved changes" className="sticky bottom-0 z-10 border-t-2 border-primary bg-card shadow-lg">
            <div className="flex flex-col gap-2 bg-tint-brand px-(--page-gutter) py-3">
              <ErrorNote message={save.error} />
              {save.error && <p className="text-xs text-secondary-foreground">These changes weren’t saved. Choose Save to try again, or Discard to drop them.</p>}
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
                Apply now
              </Button>
            </div>
          </div>
        )}
        <AdminCard flow={applyAdmin} />
      </div>
      {shorten !== null && <ShortenRetention days={shorten} backup={!!platform.backupTransfer} onConfirm={() => answerShorten(true)} onCancel={() => answerShorten(false)} />}
      {chats.dialog}
      {leaving && (
        <Modal
          label="Save your changes?"
          title="Save your changes?"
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
    </>
  );
  if (props.section) return content;
  return (
    <Window toolbar={<Toolbar title="Settings" page="settings" views={{ label: "Settings", tabs: uninstallPending ? [["uninstall", "Remove Catalyst"]] : tabs, upcoming: platform.upcoming, current: shown, onChange: pick, idPrefix: "settings", tour: "settings-tabs" }} />}>
      {content}
    </Window>
  );
}

const unsavedLabel = (n: number) => `${n} unsaved change${n === 1 ? "" : "s"}`;

/** A setting's row name, for a read-back note. */
const ROW_TITLES: Record<string, string> = {
  ...Object.fromEntries([...SENT, ...ADVANCED].map(([key, title]) => [key, title])),
  multiplayer: "Agent Sync",
  content_capture: "Save chat content",
  retention_days: "Keep detailed records for",
  [AUTONOMOUS_JUDGING_KEY]: "Let my agent decide",
  "local_constraints.enabled": "Remember goals and chat rules",
  approval_hold_ms: "Block if no one answers within",
  "safety.preset": "Safety preset",
};
const titleOf = (key: string) => ROW_TITLES[key] ?? CHECK_TITLES[key] ?? labelOf(key.startsWith(CHECK_PREFIX) ? key.slice(CHECK_PREFIX.length) : key);
/** A read value as a row shows it. */
const shownAs = (v: unknown) => (v === true || v === "true" ? "On" : v === false || v === "false" ? "Off" : MODE_LABEL[String(v)] ?? String(v));

/**
 * Under a model picker whose saved model OpenBox can't use: why, and what to do. When the model's agent
 * is signed out, Sign in… signs it in there and `onSignedIn` reads the models again.
 */
function UnavailableModelNote({ option, onSignedIn }: { option: CheckerOption; onSignedIn: () => void }) {
  const account = useAgentSignIn({ provider: option.provider, state: signInOf(option.sign_in), onSignedIn });
  const name = toolName(option.provider);
  const signedOut = option.sign_in === "signed_out";
  return (
    <div className="mt-1.5 flex flex-col items-start gap-1">
      <ErrorNote message={signedOut ? `${name} is signed out, so Catalyst can’t use it.` : `${name} isn’t available, so Catalyst can’t use it.`} />
      <p className="text-xs text-secondary-foreground">{signedOut ? `Sign in to ${name}, or choose another model.` : "Choose another model."}</p>
      {!signedOut && option.reason && <p className="text-xs text-muted-foreground">{option.reason}</p>}
      {account.action}
      {account.panel}
    </div>
  );
}

/** Appearance: System, Light or Dark, held for the save bar; the window changes look on Save. */
function AppearanceRow({ value, disabled, onChange }: { value: string; disabled: boolean; onChange: (appearance: Appearance) => void }) {
  return <SettingsItem className="items-center" title="Appearance" control={<PopUp label="Appearance" value={value} items={APPEARANCE} disabled={disabled} onChange={(v) => onChange(v as Appearance)} />} />;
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
      (e: unknown) => live && setError(`Catalyst couldn’t read this setting: ${messageOf(e)}`),
    );
    return () => {
      live = false;
    };
  }, [platform]);
  /** Writes the choice and reads it back; the shown value is what was read, and a choice that did
   *  not take is an error. */
  async function save(enabled: boolean) {
    await platform.notifications.setEnabled(enabled);
    const read = await platform.notifications.enabled();
    setOn(read);
    if (read !== enabled) throw new Error(`it still reads ${read ? "on" : "off"}`);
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
  const title = personal ? "Tell me when an agent stops being checked" : "Notify me when an agent needs a decision";
  function openSettings() {
    setOpenError(null);
    platform.notifications.openSettings().catch((e: unknown) => setOpenError(`${platform.strings.notificationSettings} couldn’t be opened: ${messageOf(e)}`));
  }
  return (
    <SettingsItem
      title={title}
      description={platform.strings.notificationsSystem}
      control={<Switch checked={checked} aria-label={title} disabled={disabled} onCheckedChange={onChange} />}
    >
      <Button variant="secondary" size="sm" className="mt-2" onClick={openSettings}>
        Open notification settings…
      </Button>
      <div className="mt-2 flex flex-col gap-2 empty:hidden">
        <ErrorNote message={loadError} />
        <ErrorNote message={openError} />
      </div>
    </SettingsItem>
  );
}

/** How long a call waits for an approver before it is denied (`approval_hold_ms`), in seconds: a
 *  number field with a −/+ stepper beside it. */
function ApprovalWait({ ms, max, disabled, lock, onChange }: { ms: number; max: number; disabled: boolean; lock?: ConfigValue; onChange: (ms: number) => void }) {
  const seconds = Math.round(ms / 1000);
  const top = Math.floor(max / 1000);
  const set = (n: number) => onChange(Math.min(top, Math.max(0, Math.round(Number.isFinite(n) ? n : 0))) * 1000);
  return (
    <SettingsItem
      className="items-center"
      title="Block if no one answers within"
      description="0 blocks straight away."
      control={
        <span className="flex items-center gap-2">
          <Input type="number" min={0} max={top} aria-label="Seconds to wait for an answer" className="h-8 w-20 text-right tabular-nums" value={seconds} disabled={disabled} onChange={(e) => set(Number(e.target.value))} />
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
    </SettingsItem>
  );
}

