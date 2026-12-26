import { type ReactNode, useEffect, useId, useState } from "react";
import { cn } from "cn";
import { Input } from "@/components/ui/input";
import { useApp, useCli, useDevice, useDocument, useScanController } from "../app-context";
import { messageOf } from "../cli/bridge";
import type { ScanDoc, ScanFinding } from "../cli/scan";
import { isVaultStatus, isVaultTemplates, type VaultTemplate } from "../cli/vault-types";
import { Callout } from "../ui/callout";
import { Button, Field } from "../ui/controls";
import { Icon, type IconName } from "../ui/icons";
import { Note, SettingRow } from "../ui/layout";
import { Badge, Card, ErrorNote, IconTile, Spinner, Toggle, toolName } from "../ui/parts";
import { PlanBadge } from "../ui/plan";
import { accountOf, draftOf, ServicePicker } from "./Vault";
import { SetupProgress, type Start } from "./Welcome";

// The steps of a first run after protection is on: the first scan, Vault where supported, and Multiplayer,
// each done right on its page (nothing opens a second window), then what was set up. Team features
// show only to someone setting up for an organization; Just Me sees what Just Me gets.

const SECRETS = "secrets";

/** The scan's findings of secrets in plain files: what the Vault step offers to move. */
export function secretFindings(report: ScanDoc | null): ScanFinding[] {
  return (report?.findings ?? []).filter((f) => f.category === SECRETS);
}

/** Where a finding was seen, for a person: the file and line when the scan names them. */
function whereOf(f: ScanFinding): string {
  const at = f.locations[0];
  if (!at) return "";
  const line = f.evidence?.line ? `:${f.evidence.line}` : "";
  return `${at.path ?? at.label}${line}${at.provider ? ` · ${toolName(at.provider)}` : ""}`;
}

const SEVERITY_TONE = { critical: "err", high: "err", medium: "warn", low: "gray", info: "gray" } as const;

/** The scanner's stages, in order, as the progress card names them. */
const SCAN_STAGES: [string, string][] = [
  ["discover", "Finding your agents’ settings and add-ons"],
  ["evaluate", "Checking what they can do"],
];

/** The running scan's stage: its index in SCAN_STAGES, 0 until the scanner names one. */
function scanStage(activeStep: string | null): number {
  const at = SCAN_STAGES.findIndex(([name]) => name === activeStep);
  return activeStep === "complete" ? SCAN_STAGES.length - 1 : Math.max(0, at);
}

/**
 * The first scan: started when the step opens, unless one is running or done, then what it found.
 * While it runs, the one progress card counts its stages; Continue moves on and the scan finishes
 * in the background.
 */
export function FirstScanBody() {
  const scan = useScanController();
  const device = useDevice();
  useEffect(() => {
    if (scan.status === "idle") void scan.start();
    // Only on entry: a finished or failed scan is not started again behind the developer's back.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  if (scan.status === "running" || scan.status === "idle") {
    const at = scanStage(scan.activeStep);
    return (
      <SetupProgress label={SCAN_STAGES[at]?.[1] ?? "Running Security Check"} value={(at + 0.5) / SCAN_STAGES.length} trailing={`Step ${at + 1} of ${SCAN_STAGES.length}`}>
        Security Check reads your agents’ local settings, skills, hooks and the files they touched. Results stay on this {device}. You can continue while it finishes.
      </SetupProgress>
    );
  }
  if (scan.status === "error" || !scan.report) {
    return (
      <Callout tone="warn" icon="scan" title="Security Check didn’t finish"
        action={<Button size="sm" variant="secondary" onClick={() => void scan.start()}>Retry Security Check</Button>}>
        {scan.error ?? "Security Check could not produce a report."} You can also run it any time from Protection.
      </Callout>
    );
  }
  const findings = scan.report.findings;
  const secrets = secretFindings(scan.report).length;
  return (
    <>
      <dl className="grid grid-cols-3 gap-3">
        {([["Findings", findings.length], ["Secrets in files", secrets], ["Critical", scan.report.summary.severity_counts.critical ?? 0]] as const).map(([label, value]) => (
          // The number on top and the label under it, both from the top of the tile, so the numbers
          // line up however the labels wrap.
          <div key={label} className="flex min-w-0 flex-col gap-1 rounded-xl border bg-card px-4 py-3">
            <dt className="order-2 text-xs text-muted-foreground">{label}</dt>
            <dd className="order-1 font-heading text-2xl font-semibold text-foreground tabular-nums">{value}</dd>
          </div>
        ))}
      </dl>
      {findings.length === 0 ? (
        <Callout tone="brand" icon="check" title="Nothing needs your attention">Security Check found nothing that needs a rule or a change.</Callout>
      ) : (
        <Card>
          {findings.slice(0, 4).map((f, i) => (
            <SettingRow key={`${f.rule_id}-${i}`} className="items-center" title={f.title} description={whereOf(f)}
              control={<Badge tone={SEVERITY_TONE[f.severity] ?? "neutral"}>{f.severity.toUpperCase()}</Badge>} />
          ))}
        </Card>
      )}
      {findings.length > 4 && <Note>{findings.length - 4} more are on the Protection page.</Note>}
    </>
  );
}

const OTHER = "other";
const NAME = /^[a-z0-9][a-z0-9._-]{0,47}$/;

/**
 * Adds an API key to the Vault on the page itself: a service (or any HTTPS API), its key, and a name
 * agents ask for. The key goes once to `vault account save` and is dropped from the form; macOS asks
 * to confirm the Keychain write. Other kinds of account (GitHub App, AWS, password) are on the Vault page.
 * `preset` opens it on a service and name, as "Add to Vault" on a key the scan found does.
 */
function VaultQuickAdd({ taken, templates: list, preset, onAdded }: {
  taken: string[];
  templates: VaultTemplate[];
  preset?: { service: string; name: string };
  onAdded: (name: string) => void;
}) {
  const id = useId();
  const { vault } = useApp().platform.strings;
  const save = useCli();
  const disabled = save.busy;
  const [service, setService] = useState<string | null>(preset?.service ?? null);
  const [name, setName] = useState(preset?.name ?? "");
  const [apiUrl, setApiUrl] = useState("");
  const [key, setKey] = useState("");
  // Until one is picked, the first service not in the Vault already: never open on a name clash.
  const chosen = service ?? list.find((t) => !taken.includes(t.id))?.id ?? OTHER;
  const template = list.find((t) => t.id === chosen);
  const finalName = (name.trim() || template?.id || "").toLowerCase();
  const url = template ? template.api_url : apiUrl.trim();
  const nameTaken = taken.includes(finalName);
  const ready = NAME.test(finalName) && !nameTaken && url.startsWith("https://") && key.trim() !== "" && !disabled;

  async function add() {
    if (!ready) return;
    const draft = {
      ...draftOf(null), kind: "apikey" as const, name: finalName, apiUrl: url,
      ...(template ? { keyEnv: template.key_env, baseEnv: template.base_env, header: template.header ?? "", prefix: template.prefix ?? "", rawKey: template.raw_key ?? false } : {}),
    };
    const out = await save.run(["vault", "account", "save"], { account: accountOf(draft), material: { key: key.trim() } });
    if (out && out.kind === "document") {
      onAdded(finalName);
      setKey("");
      setName("");
      setApiUrl("");
      setService(null);
    }
  }

  return (
    <section aria-labelledby={`${id}-h`} className="flex flex-col gap-2">
      <h2 id={`${id}-h`} className="text-xs font-semibold tracking-wide text-muted-foreground uppercase">Add a key</h2>
      <div className="flex flex-col gap-3.5 rounded-xl border bg-card px-5 py-4 shadow-xs">
        <ServicePicker templates={list} value={chosen} other={OTHER} disabled={disabled} onChange={(v) => { setService(v); setName(""); }} />
        {template?.note && <Note>{template.note}</Note>}
        <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
          <Field label="Name" htmlFor={`${id}-name`} hint={nameTaken ? "Already in your Vault. Choose another name." : "The name your agents use to ask for this key"}>
            <Input id={`${id}-name`} className="font-mono" value={name} placeholder={template?.id ?? "my-api"} autoComplete="off" spellCheck={false}
              disabled={disabled} onChange={(e) => setName(e.target.value)} />
          </Field>
          {!template && (
            <Field label="API address" htmlFor={`${id}-url`}>
              <Input id={`${id}-url`} className="font-mono" value={apiUrl} placeholder="https://api.example.com/v1" autoComplete="off" spellCheck={false}
                disabled={disabled} onChange={(e) => setApiUrl(e.target.value)} />
            </Field>
          )}
          <Field label={template ? `${template.name} API key` : "API key"} htmlFor={`${id}-key`} className={template ? undefined : "sm:col-span-2"}>
            <div className="flex gap-2">
              <Input id={`${id}-key`} type="password" value={key} autoComplete="off" spellCheck={false} className="min-w-0 flex-1 font-mono"
                autoFocus={preset !== undefined} disabled={disabled} onChange={(e) => setKey(e.target.value)}
                onKeyDown={(e) => { if (e.key === "Enter") void add(); }} />
              <Button variant={ready ? "primary" : "secondary"} disabled={!ready} onClick={() => void add()}>{save.busy && <Spinner />}Add to Vault</Button>
            </div>
          </Field>
        </div>
        <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <Icon name="lock" size={14} />{vault.setupHint}
        </span>
        <ErrorNote title="Couldn’t add the key" message={save.error} />
      </div>
    </section>
  );
}

/** The service a found key most likely belongs to: a template whose name the finding names. */
function guessService(f: ScanFinding, templates: { id: string; name: string }[]): string {
  const text = `${f.title} ${f.rule_id}`.toLowerCase();
  return templates.find((t) => text.includes(t.name.toLowerCase()) || text.includes(t.id.toLowerCase()))?.id ?? OTHER;
}

const HOW_IT_WORKS = ["An agent asks for a key", "You approve, for a set time", "Access ends on its own"];

/**
 * The Vault step: how the Vault works, then one list of keys (those the scan found in plain files,
 * those added here and those already in the Vault), then a form to add a key right here. A found key
 * gets its own "Add to Vault", which opens the form on its service. Team Vault shows only to an
 * organization.
 */
export function VaultBody({ mode, added, onAdded }: { mode: Start; added: string[]; onAdded: (name: string) => void }) {
  const { vault } = useApp().platform.strings;
  const scan = useScanController();
  const secrets = secretFindings(scan.report);
  const status = useDocument(["vault", "status"], isVaultStatus);
  const templates = useDocument(["vault", "templates"], isVaultTemplates);
  const accounts = (status.doc?.accounts ?? []).filter((a) => !a.team).map((a) => a.name);
  const inVault = [...new Set([...accounts, ...added])];
  const earlier = accounts.filter((name) => !added.includes(name));
  // Which found key each added account came from, by the finding's place in the list.
  const [movedFrom, setMovedFrom] = useState<Record<number, string>>({});
  const [preset, setPreset] = useState<{ finding: number; service: string; name: string; nonce: number } | null>(null);
  const found = secrets.slice(0, 5);
  const total = found.length + added.filter((name) => !Object.values(movedFrom).includes(name)).length;
  const done = Object.keys(movedFrom).length + added.filter((name) => !Object.values(movedFrom).includes(name)).length;

  function addFound(index: number, f: ScanFinding) {
    const service = guessService(f, templates.doc?.templates ?? []);
    const base = service === OTHER ? "api-key" : service;
    let name = base;
    for (let n = 2; inVault.includes(name); n++) name = `${base}-${n}`;
    setPreset({ finding: index, service, name, nonce: Date.now() });
  }

  return (
    <>
      <ol aria-label="How the Vault works" className="grid gap-2 sm:grid-cols-3">
        {HOW_IT_WORKS.map((text, i) => (
          <li key={text} className="flex items-center gap-2 rounded-lg border bg-card px-3 py-2 text-xs text-secondary-foreground">
            <span className="font-heading font-semibold text-primary">{i + 1}</span>{text}
          </li>
        ))}
      </ol>

      {(found.length > 0 || added.length > 0) && (
        <section aria-label="Your keys" className="flex flex-col gap-2">
          <h2 className="text-xs font-semibold tracking-wide text-muted-foreground uppercase">
            Your keys{total > 0 ? ` · ${done} of ${total} in the Vault` : ""}
          </h2>
          <Card>
            {found.map((f, i) => {
              const moved = movedFrom[i];
              return (
                <SettingRow key={`${f.rule_id}-${i}`} className="items-center" data-found-key
                  icon={<IconTile icon={moved ? "check" : "key"} tone={moved ? "success" : "warning"} />}
                  title={f.title}
                  description={moved ? `Now in the Vault as ${moved}. Remove it from ${whereOf(f)}.` : whereOf(f)}
                  control={moved
                    ? <Badge tone="ok">In the Vault</Badge>
                    : <Button size="sm" variant="secondary" onClick={() => addFound(i, f)}>Add to Vault</Button>} />
              );
            })}
            {secrets.length > 5 && <SettingRow title={`${secrets.length - 5} more`} description="They’re listed on the Protection page." />}
            {added.filter((name) => !Object.values(movedFrom).includes(name)).map((name) => (
              <SettingRow key={name} className="items-center" icon={<IconTile icon="check" tone="success" />} title={name} description="Added just now"
                control={<Badge tone="ok">In the Vault</Badge>} />
            ))}
          </Card>
        </section>
      )}

      <VaultQuickAdd
        key={preset?.nonce ?? 0}
        taken={inVault}
        templates={templates.doc?.templates ?? []}
        preset={preset ? { service: preset.service, name: preset.name } : undefined}
        onAdded={(name) => {
          if (preset) setMovedFrom((m) => ({ ...m, [preset.finding]: name }));
          setPreset(null);
          onAdded(name);
          status.reload();
        }}
      />

      {earlier.length > 0 && <Note>Already in your Vault: <span className="font-mono">{earlier.join(", ")}</span></Note>}
      {mode === "org" && (
        <Card>
          <SettingRow className="items-center" icon={<IconTile icon="org" />} title={<span className="flex items-center gap-2">Team Vault <PlanBadge plan="team" /></span>}
            description="Accounts your organization shares, under your administrator’s approval rules. They’re added on the dashboard." />
        </Card>
      )}
      <Note>{vault.unavailable ? "Review any keys found in files on the Protection page after setup." : "GitHub Apps, AWS roles and logins can be added from the Vault page after setup. You can skip this step."}</Note>
    </>
  );
}

/** One session in the Multiplayer step's picture: an example, not a session of yours. */
function ExampleSession({ provider, branch, lines }: { provider: string; branch: string; lines: string[] }) {
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-2 rounded-lg border bg-card p-3">
      <div className="flex items-center gap-2">
        <span aria-hidden="true" className="size-2 rounded-full bg-tint-success-foreground" />
        <span className="text-sm font-semibold">{toolName(provider)}</span>
        <span className="ml-auto truncate font-mono text-xs text-muted-foreground">{branch}</span>
      </div>
      <div className="flex flex-col gap-1 font-mono text-xs text-secondary-foreground">
        {lines.map((l) => <span key={l} className="truncate">{l}</span>)}
      </div>
    </div>
  );
}

/** One switch for the selected agents, but config set confirms each provider separately. */
export function useSetupMultiplayer(agents: string[]) {
  const { runCli } = useApp();
  const [on, setOn] = useState(true);
  const [busy, setBusy] = useState(false);
  const [retry, setRetry] = useState<{ providers: string[]; error: string; review: string } | null>(null);

  async function change(next: boolean) {
    if (busy || !agents.length) return;
    setBusy(true);
    const errors = new Map<string, string>();
    // Keep the switch at its last confirmed value until every write succeeds. A retry
    // only needs the agents that have yet to confirm the new value.
    for (const provider of retry?.providers ?? agents) {
      try {
        const out = await runCli(["config", "set"], { provider, changes: { multiplayer: next } }).done;
        if (out.kind === "error") errors.set(provider, out.message || out.code);
        else if (out.kind !== "result" || !out.ok) errors.set(provider, "OpenBox couldn’t confirm the change.");
      } catch (error) {
        errors.set(provider, messageOf(error));
      }
    }
    if (errors.size) {
      const providers = [...errors.keys()];
      const saved = agents.filter((agent) => !errors.has(agent));
      const confirmed = saved.length ? `${next ? "On" : "Off"} for ${saved.map(toolName).join(" and ")}. ` : "";
      setRetry({
        providers,
        error: providers.map((agent) => `${toolName(agent)} — ${errors.get(agent)}`).join(" "),
        review: `${confirmed}Check ${providers.map(toolName).join(" and ")} in Settings.`,
      });
    } else {
      setOn(next);
      setRetry(null);
    }
    setBusy(false);
  }

  const review = agents.length ? retry?.review : "You can change Agent Sync in Settings.";
  return { on, busy, disabled: busy || !agents.length, error: retry?.error ?? null, review, change };
}

/** The Multiplayer step also shows what the Team plan adds for an organization. */
export function MultiplayerBody({ mode, multiplayer }: { mode: Start; multiplayer: ReturnType<typeof useSetupMultiplayer> }) {
  const { on, busy, disabled, error, review, change } = multiplayer;
  return (
    <>
      <figure aria-label="Example: two chats in the same project, side by side" className="flex flex-col gap-2.5 rounded-xl border bg-muted/40 p-4">
        <figcaption className="flex items-center gap-2 text-xs text-muted-foreground">
          <Icon name="folder" size={14} /><span className="font-mono">~/work/api-service</span><span className="ml-auto">Example · Workspace</span>
        </figcaption>
        <div className={cn("flex flex-col gap-2.5 transition-opacity md:flex-row md:items-center", !on && "opacity-50")}>
          <ExampleSession provider="claude-code" branch="feat/login" lines={["edit src/auth/session.ts", "run npm test"]} />
          <span aria-hidden="true" className="flex flex-none items-center justify-center gap-1 text-xs text-muted-foreground md:flex-col md:gap-0.5">
            <Icon name="handoff" size={18} className="rotate-90 text-primary md:rotate-0" />hand over
          </span>
          <ExampleSession provider="codex" branch="feat/login" lines={["read src/auth/*.ts", "waiting for a task"]} />
        </div>
      </figure>
      <Card>
        <SettingRow className="items-center" title="Agent Sync"
          description="When two of your chats work in the same project, see them side by side and let one hand a task to the other."
          control={<>{busy && <Spinner />}<Toggle label="Agent Sync" on={on} disabled={disabled} onChange={(next) => void change(next)} /></>} />
        {mode === "org" && (
          <SettingRow className="items-center" icon={<IconTile icon="org" />} title={<span className="flex items-center gap-2">See teammates’ agents <PlanBadge plan="team" /></span>}
            description="See when a teammate’s agent is working in the same repository." />
        )}
      </Card>
      <Note role="status">{busy ? "Saving Agent Sync…" : review ?? (on
        ? "On. It works right away, and you can turn it off in Settings."
        : "Off. Your sessions run on their own. You can turn it on in Settings.")}</Note>
      <ErrorNote title="Couldn’t change Agent Sync" message={busy ? null : error} />
    </>
  );
}

/**
 * What a first run set up, each row in its real state: done, something to look at, skipped, or not
 * protected. A finding to review opens Protection; an agent that wasn't installed points to Settings.
 */
export function ReadyBody({ agents, missing = [], findings, vault, multiplayer, onReview }: {
  agents: string[];
  missing?: string[];
  findings: number | null;
  vault?: string[];
  multiplayer: Pick<ReturnType<typeof useSetupMultiplayer>, "on" | "review">;
  onReview?: () => void;
}) {
  const scan = useScanController();
  const { device, vault: vaultStrings } = useApp().platform.strings;
  type Row = { title: string; description: string; icon: IconName; tone: "success" | "warning" | "brand"; right: ReactNode };
  const done = <Badge tone="ok">Done</Badge>;
  const rows: Row[] = [
    { title: `Checks are on for ${agents.length ? agents.map(toolName).join(" and ") : "your agents"}`, description: "Catalyst checks each action before it runs.", icon: "shield", tone: "success", right: done },
    findings !== null && findings > 0
      ? { title: `Security Check: ${findings} to review`, description: "Its findings are on the Protection page.", icon: "scan", tone: "warning", right: onReview && <Button size="sm" variant="secondary" onClick={onReview}>Review</Button> }
      : findings === 0
        ? { title: "Security Check: nothing to review", description: "Run it again any time from Protection.", icon: "scan", tone: "success", right: done }
        : { title: "First scan", description: scan.status === "running" ? "Still running. Its results appear on Protection." : "Not finished. Run it any time from Protection.", icon: "scan", tone: "brand", right: <Badge>{scan.status === "running" ? "Running" : "Not run"}</Badge> },
  ];
  if (vault) rows.push(
    vaultStrings.unavailable
      ? { title: "Vault", description: vaultStrings.unavailable, icon: "key", tone: "brand", right: <Badge>Unavailable</Badge> }
      : vault.length
        ? { title: "Vault", description: `${vault.join(", ")} stored in your Keychain`, icon: "key", tone: "success", right: done }
        : { title: "Vault", description: "Ready when an agent needs an account. Add keys any time from the Vault page.", icon: "key", tone: "brand", right: <Badge>Skipped</Badge> },
  );
  rows.push(
    multiplayer.review
      ? { title: "Agent Sync", description: multiplayer.review, icon: "sessions", tone: "warning", right: <Badge tone="warn">Check settings</Badge> }
      : { title: "Agent Sync", description: multiplayer.on ? "On for your sessions" : "Off. Turn it on any time in Settings.", icon: "sessions", tone: multiplayer.on ? "success" : "brand", right: <Badge tone={multiplayer.on ? "ok" : "gray"}>{multiplayer.on ? "On" : "Off"}</Badge> },
    ...missing.map((p): Row => ({ title: `${toolName(p)} isn’t checked`, description: `It isn’t installed on this ${device}. Add it any time from Settings.`, icon: "tools", tone: "brand", right: <Badge>Not installed</Badge> })),
  );
  return (
    <Card>
      {rows.map((r) => (
        <SettingRow key={r.title} className="items-center" icon={<IconTile icon={r.icon} tone={r.tone} />} title={r.title} description={r.description} control={r.right} />
      ))}
    </Card>
  );
}
