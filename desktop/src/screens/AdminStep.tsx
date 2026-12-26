import { useState, type ReactNode } from "react";
import { Checkbox } from "@/components/ui/checkbox";
import { useApp } from "../app-context";
import { pinnedRuntime, type StatusTool } from "../cli/types";
import { withDevice } from "../platform/strings";
import type { AdminStepOutcome, PlatformStrings } from "../platform/types";
import { Callout } from "../ui/callout";
import type { IconName } from "../ui/icons";
import { Button } from "../ui/controls";
import { CardBody, Note, SettingRow } from "../ui/layout";
import { Badge, Card, IconTile, Spinner, ToolLogo, toolName } from "../ui/parts";

/** Why the administrator step did not finish, as the page words it. */
export type AdminFailureKind = NonNullable<AdminStepOutcome["kind"]>;

/**
 * The kind of an administrator step's failure, read from its raw text, for a message that carries
 * none (setup's later steps, an older native build). Mirrors admin.rs's failure_kind.
 */
export function adminFailureKind(detail: string): AdminFailureKind {
  if (detail.includes("(-128)") || /prompt was cancelled|closed the administrator prompt|was declined/.test(detail)) return "cancelled";
  if (detail.includes("(-60005)") || detail.includes("(-60007)")) return "not_admin";
  if (/hardened runtime|refusing the engine|does not satisfy|code object is not signed|invalid signature|cannot install its engine/.test(detail)) return "engine_signature";
  return "apply_failed";
}

/** The prefixes the native coordinator puts on an administrator step that failed inside setup: today's, then an earlier build's. */
const ADMIN_STEP_PREFIXES = ["Setup couldn’t finish turning on Catalyst’s checks: ", "The administrator step did not finish changing Catalyst's hooks: "];

/** An administrator step's raw failure inside a setup error, or null for any other error. */
export function adminStepDetailOf(message: string): string | null {
  const prefix = ADMIN_STEP_PREFIXES.find((p) => message.startsWith(p));
  return prefix ? message.slice(prefix.length) : null;
}

/** What each failure says, with this system's own sentences from its platform strings. */
function wordsFor(kind: AdminFailureKind, s: PlatformStrings["adminStep"]): { title: string; body: string; next: string } {
  switch (kind) {
    case "cancelled": return {
      title: s.cancelledTitle,
      body: s.cancelledBody,
      next: "Start setup again when you’re ready.",
    };
    case "not_admin": return {
      title: "This account can’t approve the install",
      body: s.notAdmin,
      next: "Ask an administrator to enter their name and password at the prompt, or ask IT to deploy Catalyst for you.",
    };
    case "engine_signature": return {
      title: "This copy of Catalyst can’t finish setup",
      body: s.engineSignature,
      next: "Download the latest Catalyst, then open setup again. Your choices so far are kept.",
    };
    case "apply_failed": return {
      title: "Catalyst’s checks couldn’t be installed",
      body: s.applyFailed,
      next: "Try again. If it happens again, choose Help › Send feedback… and include the technical details.",
    };
    case "failed": return {
      title: "The administrator step couldn’t start",
      body: "Catalyst couldn’t prepare the install.",
      next: "Try again. If it happens again, choose Help › Send feedback… and include the technical details.",
    };
  }
}

/** The error code shown with the technical details, so a report names the failure exactly. */
const CODES: Record<AdminFailureKind, string> = {
  cancelled: "OBX-ADMIN-CANCELLED",
  not_admin: "OBX-ADMIN-NOT-ADMIN",
  engine_signature: "OBX-ENGINE-SIGNATURE",
  apply_failed: "OBX-ADMIN-APPLY",
  failed: "OBX-ADMIN-START",
};

/**
 * An administrator step that did not finish: what happened, whether anything changed, and what to
 * do, in words. The raw text waits behind Show Technical Details, with a code and a copy button.
 */
export function AdminStepFailure({ kind, detail, changed, action }: { kind: AdminFailureKind; detail?: string; changed: boolean; action?: ReactNode }) {
  const [open, setOpen] = useState(false);
  const [copied, setCopied] = useState(false);
  const { strings } = useApp().platform;
  const words = wordsFor(kind, strings.adminStep);
  const report = `${CODES[kind]}\n${detail ?? ""}`.trim();
  return (
    <div role="alert" className="flex flex-col gap-3">
      <Callout tone={kind === "cancelled" ? "neutral" : "warn"} icon="lock" title={words.title} action={action}>
        <p>{words.body}</p>
        <p>{changed ? "Some changes may already be in place. Try again to finish." : withDevice("The administrator step made no changes on your {device}.", strings.device)}</p>
        <p>{words.next}</p>
      </Callout>
      {detail && (
        <div className="flex flex-col gap-2">
          <Button variant="tertiary" className="self-start" aria-expanded={open} onClick={() => setOpen(!open)}>
            {open ? "Hide technical details" : "Show technical details"}
          </Button>
          {open && (
            <div className="flex flex-col gap-2 rounded-lg bg-muted p-3">
              <code className="font-mono text-xs wrap-anywhere whitespace-pre-wrap">{detail}</code>
              <div className="flex items-center gap-3">
                <span className="font-mono text-xs text-muted-foreground">{CODES[kind]}</span>
                <Button size="sm" variant="secondary" onClick={() => {
                  void navigator.clipboard?.writeText(report).then(() => setCopied(true), () => undefined);
                }}>{copied ? "Copied" : "Copy details"}</Button>
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}

/** What the administrator step puts on this computer, shown before the administrator prompt. `agents`
 *  names the agents being set up ("Claude Code and Codex"). */
const installs = (enginePath: string, agents = "your agents"): [IconName, string, string][] => [
  ["shield", "A background helper", `Runs Catalyst’s checks. Details: ${enginePath}`],
  ["lock", `A setting in ${agents} so Catalyst sees each action`, "Only an administrator can change it."],
  ["check", "An approval prompt", "Asks you before a held action goes ahead."],
];

/** What turning on changes on this computer, shown before the password prompt so the person knows
 *  what they are approving. Its dialog's title is the one heading. Existing agent settings are kept;
 *  Remove Catalyst undoes all of it. */
export function WhatChanges({ agents }: { agents?: string }) {
  const { strings } = useApp().platform;
  return (
    <Card label="What turning on changes">
      {installs(strings.adminStep.enginePath, agents || undefined).map(([icon, title, description]) => (
        <SettingRow key={title} className="items-center" icon={<IconTile icon={icon} />} title={title} description={description} />
      ))}
      <SettingRow title="Your agents’ own settings" description="Kept as they are. Catalyst adds its checks beside them." />
      <CardBody><Note>You can remove it from Settings › General.</Note></CardBody>
    </Card>
  );
}

/** Whether setup can offer an agent here: installed, or one OpenBox downloads for you later in setup. */
export function offerable(tool: StatusTool): boolean {
  return tool.installed || pinnedRuntime(tool.runtime_source);
}

/** What the agent's row says: found, downloaded later, or missing and how to fix that. */
function agentLine(t: StatusTool, strings: PlatformStrings): string {
  if (!offerable(t)) return `We didn’t find ${toolName(t.provider)}. Install it, then choose Check again, or add it later in Settings.`;
  if (!t.installed) return "Catalyst will download its own checked copy in the next step";
  return t.provider === "muse" ? strings.adminStep.museFound : withDevice("Found on this {device}", strings.device);
}

/**
 * The administrator step's page body: every agent OpenBox can protect, each found, downloaded later
 * or missing (a missing one says so and how to add it, rather than disappearing), what gets installed
 * for them, and where it can be removed. The administrator prompt is shown once, for all of them.
 */
export function AdminStepBody({ tools, selected, onSelect, busy, onRecheck, checking = false }: {
  tools: StatusTool[];
  selected: string[];
  onSelect: (provider: string, on: boolean) => void;
  busy: boolean;
  /** Looks for agents again, for one installed while setup was open. */
  onRecheck?: () => void;
  checking?: boolean;
}) {
  const { strings } = useApp().platform;
  const found = tools.filter(offerable);
  // Agents found first: the ones this setup can protect, then the ones it can't yet.
  const rows = [...found, ...tools.filter((t) => !offerable(t))];
  return (
    <>
      <Card>
        {found.length === 0 && <SettingRow title="No agents found" description="Install Claude Code, Codex or Muse Code, then choose Check again." />}
        {rows.map((t) => (
          <SettingRow key={t.provider} className={offerable(t) ? "items-center" : "items-center bg-muted/40"}
            icon={offerable(t) ? <ToolLogo provider={t.provider} /> : <span className="opacity-60"><ToolLogo provider={t.provider} /></span>}
            title={<span className="flex items-center gap-2">{toolName(t.provider)}{!offerable(t) && <Badge tone="gray">Not installed</Badge>}</span>}
            description={agentLine(t, strings)}
            control={offerable(t)
              ? <Checkbox aria-label={`Use with ${toolName(t.provider)}`} disabled={busy} checked={selected.includes(t.provider)}
                  onCheckedChange={(on) => onSelect(t.provider, on === true)} />
              : onRecheck && <Button size="sm" variant="secondary" disabled={busy || checking} onClick={onRecheck}>
                  {checking && <Spinner />}Check again
                </Button>} />
        ))}
      </Card>
      <Card>
        {installs(strings.adminStep.enginePath).map(([icon, title, description]) => (
          <SettingRow key={title} className="items-center" icon={<IconTile icon={icon} />} title={title} description={description} />
        ))}
      </Card>
      <Note>You can remove all of it later in Settings › General › Remove Catalyst.</Note>
    </>
  );
}
