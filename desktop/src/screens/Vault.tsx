import { type ReactNode, useEffect, useId, useState } from "react";
import { Card as ShadCard } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { useApp, useCli, useDocument } from "../app-context";
import {
  MATERIAL, grantLive, isVaultStatus, isVaultTemplates,
  type VaultAccount, type VaultApproval, type VaultAsk, type VaultGrant, type VaultKind,
} from "../cli/vault-types";
import { Callout } from "../ui/callout";
import { Button, ChoiceGroup, Field, PopUp, RowMenu } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { CardBody, ListRow, Note, Page, Stack } from "../ui/layout";
import { Icon, type IconName } from "../ui/icons";
import { Badge, Card, ConfirmDialog, Drawer, EmptyState, ErrorNote, IconTile, Loading, Spinner, ToolLogo, clock, toolName, when } from "../ui/parts";
import { NeedsTeamPlan, PlanBadge } from "../ui/plan";
import { Toolbar, Window } from "../ui/window";

/**
 * Vault: the accounts agents may use without being handed their secrets, the requests waiting for
 * the developer, and the access already given. Everything here runs the app's own `openbox vault`
 * verbs (the runner starts the bundled CLI for them, the one the resource lane accepts as the app).
 * A secret is typed into the account form, sent once on `vault account save`'s stdin, and dropped:
 * it is never kept in OpenBox's files, the page's storage, argv or a log. Saving and approving each
 * show the macOS prompt (Touch ID or the password).
 */

/** How often the page reads the vault while it is shown, so a new request appears without a click. */
const POLL_MS = 5000;

const KIND_LABEL: Record<VaultKind, string> = { apikey: "API Key", github: "GitHub App", aws: "AWS", password: "Login" };
const KIND_ORDER: VaultKind[] = ["apikey", "github", "aws", "password"];

/** The agent named in a request or grant, as the app names agents elsewhere. */
export function agentLabel(agent: string): string {
  if (agent === "you") return "You";
  if (agent === "claude") return toolName("claude-code");
  return toolName(agent);
}

/** What an account lets an agent ask for, in one line. */
export function accountSummary(a: VaultAccount): string {
  switch (a.kind) {
    case "apikey":
      return `${a.api_url ?? ""}${a.scopes?.includes("read") && !a.scopes.includes("full") ? " · read only" : ""}`;
    case "github": {
      const perms = a.permissions && Object.keys(a.permissions).length > 0
        ? Object.entries(a.permissions).map(([p, l]) => `${p}:${l}`).join(", ")
        : "any permission the app has";
      return `${perms} · ${a.repos && a.repos.length > 0 ? a.repos.join(", ") : "all repositories"}`;
    }
    case "aws":
      return (a.scopes ?? []).map((arn) => arn.split("/").pop() ?? arn).join(", ");
    case "password":
      return [a.username, a.url].filter(Boolean).join(" · ");
  }
}

/** What a request or grant gives, in a few words. */
export function accessSummary(ask: Pick<VaultAsk, "kind" | "scope" | "repos" | "reveal">): string {
  let what = ask.scope;
  if (ask.kind === "apikey") what = ask.scope === "read" ? "Read-only use" : "Full use";
  if (ask.kind === "aws") what = ask.scope.split("/").pop() ?? ask.scope;
  if (ask.kind === "password") what = "Sign-in";
  if (ask.repos?.length) what += ` on ${ask.repos.join(", ")}`;
  if (ask.reveal) what += ", shown to the agent";
  return what;
}

/** A CLI error, without the CLI's own prefix. */
const plainError = (message: string | null) => message?.replace(/^openbox vault:\s*/, "") ?? null;


const KIND_ICON: Record<VaultKind, IconName> = { apikey: "key", github: "branch", aws: "cloud", password: "user" };
const KIND_SUB: Record<VaultKind, string> = {
  apikey: "OpenAI, Anthropic or any HTTP API",
  github: "Scoped to the repositories you pick",
  aws: "Short-lived credentials for a role",
  password: "A username and password",
};

/** How long a grant has left, as "18 min left" or "2 h 5 min left". */
export function timeLeft(expires: string, now: number): string {
  const minutes = Math.max(0, Math.ceil((Date.parse(expires) - now) / 60_000));
  if (minutes < 60) return `${minutes} min left`;
  const h = Math.floor(minutes / 60);
  return `${h} h${minutes % 60 ? ` ${minutes % 60} min` : ""} left`;
}

/** The share of a grant's time still to run, 0 to 100. */
export function leftPercent(g: Pick<VaultGrant, "created" | "expires">, now: number): number {
  const start = Date.parse(g.created);
  const end = Date.parse(g.expires);
  if (!(end > start)) return 0;
  return Math.round(Math.min(100, Math.max(0, ((end - now) / (end - start)) * 100)));
}

/** When an account was last used and by which agent, from the grants given for it. */
export function lastUse(account: string, grants: VaultGrant[]): string {
  const used = grants.filter((g) => g.account === account && g.uses > 0);
  if (used.length === 0) return "Not used yet";
  const latest = used.reduce((a, b) => (Date.parse(b.last_used ?? b.created) > Date.parse(a.last_used ?? a.created) ? b : a));
  return `Last used ${when(latest.last_used ?? latest.created)} by ${agentLabel(latest.agent)}`;
}

export default function Vault() {
  const { vault } = useApp().platform.strings;
  const status = useDocument(["vault", "status"], isVaultStatus, undefined, POLL_MS);
  const action = useCli();
  const [editing, setEditing] = useState<{ account: VaultAccount | null } | null>(null);
  const [removing, setRemoving] = useState<VaultAccount | null>(null);
  const [answering, setAnswering] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 15_000);
    return () => clearInterval(timer);
  }, []);

  const doc = status.doc;
  const canChange = doc?.via_app === true;
  const pending = (doc?.approvals ?? []).filter((a) => a.state === "pending" && Date.parse(a.expires) > now);
  const ownAccounts = (doc?.accounts ?? []).filter((a) => !a.team);
  const teamAccounts = (doc?.accounts ?? []).filter((a) => a.team);
  const awaiting = (doc?.approvals ?? []).filter((a) => a.state === "awaiting_approver");
  const grants = [...(doc?.grants ?? [])].reverse();
  const live = grants.filter((g) => grantLive(g, now));
  const ended = grants.filter((g) => !grantLive(g, now));
  const soonest = live.length > 0 ? live.reduce((a, b) => (Date.parse(b.expires) < Date.parse(a.expires) ? b : a)) : null;

  async function after(run: Promise<unknown>) {
    const out = await run;
    status.reload();
    return out;
  }

  async function answer(a: VaultApproval, approve: boolean) {
    setAnswering(a.id);
    await after(action.run(["vault", "answer", a.id, approve ? "--approve" : "--deny"]));
    setAnswering(null);
  }

  const toolbar = (
    <Toolbar title="Vault" page="vault" subtitle="Accounts your agents use without seeing the secret">
      <Button variant="primary" size="sm" data-tour="vault-add" disabled={!canChange || action.busy} onClick={() => setEditing({ account: null })}>
        <Icon name="plus" size={16} />
        Add Account…
      </Button>
    </Toolbar>
  );

  if (!doc) {
    return (
      <Window toolbar={toolbar}>
        <Page>
          {status.error ? <LaneDown message={plainError(status.error)} onRetry={status.reload} /> : <Card><CardBody><Loading label="Loading the vault…" /></CardBody></Card>}
        </Page>
      </Window>
    );
  }

  return (
    <Window toolbar={toolbar}>
      <Page>
        {!canChange && (
          <Callout tone="neutral" icon="lock" title={vault.unavailable ?? "Open the OpenBox app to make changes"}>
            {vault.unavailable ? "You can’t approve requests or change accounts on this device." : "Only the OpenBox app installed in Applications can approve requests and change accounts. You can still see and revoke access here."}
          </Callout>
        )}
        <ErrorNote title="The vault couldn't do that" message={plainError(action.error)} />

        <div className="grid gap-3 sm:grid-cols-3" data-vault-stats>
          <Stat icon="key" label="Accounts" value={ownAccounts.length} caption={vault.unavailable ? "Personal accounts" : "Secrets stay in your Keychain"} />
          <Stat icon="clock" label="Live access" value={live.length} caption={soonest ? `Next ends in ${timeLeft(soonest.expires, now).replace(" left", "")}` : "Nothing live"} />
          <Stat icon="bell" label="Requests waiting" value={pending.length} caption={pending.length > 0 ? "Waiting for your answer" : "You're all caught up"} />
        </div>

        {pending.length > 0 && (
          <section aria-label="Requests waiting" data-tour="vault-requests" className="flex flex-col gap-3">
            {pending.map((a) => (
              <Request key={a.id} approval={a} busy={answering === a.id} disabled={!canChange || action.busy} onAnswer={(approve) => void answer(a, approve)} />
            ))}
          </section>
        )}

        <section aria-label="Accounts" data-tour="vault-accounts" className="flex flex-col gap-3">
          {/* Free beside the Team Vault's Team plan: the contrast only means something when both show. */}
          <SectionHead title="Accounts" count={ownAccounts.length} right={doc.team !== undefined ? <PlanBadge plan="free" /> : undefined} />
          {ownAccounts.length === 0 ? (
            <Card>
              <EmptyState title="No accounts yet">
                {vault.unavailable ?? <>Add an API key, a GitHub App, an AWS role or a login. Agents ask for it by name with <code className="font-mono text-xs">openbox vault run</code>, and you approve each use.</>}
              </EmptyState>
            </Card>
          ) : (
            <div className="grid gap-3 lg:grid-cols-2">
              {ownAccounts.map((a) => (
                <AccountCard
                  key={a.name}
                  account={a}
                  usage={lastUse(a.name, grants)}
                  actions={canChange && (
                    <RowMenu label={`More for ${a.name}`} items={[
                      { label: "Edit…", onSelect: () => setEditing({ account: a }) },
                      { label: "Remove…", destructive: true, onSelect: () => setRemoving(a) },
                    ]} />
                  )}
                />
              ))}
            </div>
          )}
        </section>

        {doc.team !== undefined && <TeamVault status={doc.team} upgradeUrl={doc.upgrade_url} accounts={teamAccounts} awaiting={awaiting} />}

        <section aria-label="Live access" data-tour="vault-grants" className="flex flex-col gap-3">
          <SectionHead title="Live access" sub="What agents can use right now" />
          <Card>
            {live.length === 0 && <EmptyState title="No live access">When you approve a request, it shows here with the time it has left.</EmptyState>}
            {live.map((g) => (
              <LiveGrant key={g.id} grant={g} now={now} disabled={action.busy} onRevoke={() => void after(action.run(["vault", "revoke", g.id]))} />
            ))}
            {ended.length > 0 && (
              <CardBody className={live.length === 0 ? "border-t" : undefined}>
                <Disclosure summary={`Ended (${ended.length})`}>
                  <ul className="flex flex-col gap-2 pt-2" aria-label="Ended access">
                    {ended.map((g) => (
                      <li key={g.id} className="text-sm text-muted-foreground" data-ended-grant>
                        <span className="text-foreground">{agentLabel(g.agent)}</span> used <span data-user-content className="font-mono">{g.account}</span> for “<span data-user-content>{g.purpose}</span>” · ended {when(g.ended ?? g.expires)}
                        {g.end_reason && <> · {g.end_reason}</>} · {g.uses} {g.uses === 1 ? "use" : "uses"}
                      </li>
                    ))}
                  </ul>
                </Disclosure>
              </CardBody>
            )}
          </Card>
        </section>
      </Page>

      {editing && (
        <AccountEditor
          account={editing.account}
          taken={ownAccounts.map((a) => a.name)}
          onDone={() => { setEditing(null); status.reload(); }}
          onCancel={() => setEditing(null)}
        />
      )}
      {removing && (
        <ConfirmDialog
          title={`Remove ${removing.name}?`}
          icon="trash"
          confirmLabel="Remove"
          destructive
          busy={action.busy}
          onCancel={() => setRemoving(null)}
          onConfirm={() => void after(action.run(["vault", "account", "remove", removing.name])).then(() => setRemoving(null))}
        >
          {vault.remove}
        </ConfirmDialog>
      )}
    </Window>
  );
}

function SectionHead({ title, count, sub, right }: { title: string; count?: number; sub?: string; right?: ReactNode }) {
  return (
    <div className="flex items-baseline gap-2.5">
      <h2 className="font-heading text-base font-semibold">{title}</h2>
      {count !== undefined && <span className="text-sm text-muted-foreground">{count}</span>}
      {sub && <span className="text-sm text-muted-foreground">{sub}</span>}
      {right && <span className="ml-auto self-center">{right}</span>}
    </div>
  );
}

function Stat({ icon, label, value, caption }: { icon: IconName; label: string; value: number; caption: string }) {
  return (
    <ShadCard className="flex-row items-center gap-3.5 px-4 py-4">
      <IconTile icon={icon} />
      <div className="flex min-w-0 flex-col">
        <span className="text-xs text-muted-foreground">{label}</span>
        <b className="font-heading text-2xl leading-8 font-semibold text-foreground">{value}</b>
        <span className="text-xs text-muted-foreground">{caption}</span>
      </div>
    </ShadCard>
  );
}

function AccountCard({ account: a, usage, actions }: { account: VaultAccount; usage: string; actions: ReactNode }) {
  return (
    <ShadCard className="gap-0 py-0" data-tour="vault-account" data-account={a.name}>
      <div className="flex items-start gap-3 px-4 pt-4 pb-3">
        <IconTile icon={KIND_ICON[a.kind]} />
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <span className="flex flex-wrap items-center gap-2">
            <span data-user-content className="font-mono text-sm font-semibold">{a.name}</span>
            <Badge>{KIND_LABEL[a.kind]}</Badge>
          </span>
          <span data-user-content className="text-sm wrap-anywhere text-secondary-foreground">{accountSummary(a)}</span>
          {a.note && <span data-user-content className="text-xs text-muted-foreground">{a.note}</span>}
        </div>
        {actions}
      </div>
      <div className="flex items-center gap-2 border-t px-4 py-2.5 text-xs text-muted-foreground">
        <Icon name="clock" size={14} />
        <span>{usage}</span>
      </div>
    </ShadCard>
  );
}

/** The resource lane serves the vault; without it there is nothing to show. */
function LaneDown({ message, onRetry }: { message: string | null; onRetry: () => void }) {
  const { vault } = useApp().platform.strings;
  // The CLI's missing-service advice assumes the service can be installed here.
  const missingService = vault.unavailable && message?.startsWith("the resource lane is not running");
  return (
    <Callout tone="warn" icon="lock" title={vault.unavailable ?? "The vault isn't running"} action={<Button size="sm" onClick={onRetry}>Try Again</Button>}>
      {vault.unavailable ? "You can continue using OpenBox without Vault." : "The vault runs in OpenBox's resource service. Reopen OpenBox or run setup again to start it."}
      {message && !missingService && <span className="mt-1 block text-xs text-muted-foreground" data-user-content>{message}</span>}
    </Callout>
  );
}

function Request({ approval, busy, disabled, onAnswer }: { approval: VaultApproval; busy: boolean; disabled: boolean; onAnswer: (approve: boolean) => void }) {
  const { vault } = useApp().platform.strings;
  const ask = approval.vault;
  return (
    <ShadCard className="flex-row flex-wrap items-center gap-4 border-primary px-5 py-4 ring-3 ring-primary/10" data-tour="vault-request" data-request={approval.id}>
      {ask ? <ToolLogo provider={ask.agent === "claude" ? "claude-code" : ask.agent} /> : <IconTile icon="key" />}
      <div className="flex min-w-60 flex-1 flex-col gap-1.5">
        <span className="text-base font-medium">
          {ask ? <>{agentLabel(ask.agent)} wants <span data-user-content className="font-mono font-semibold">{ask.account}</span></> : <span data-user-content>{approval.what}</span>}
        </span>
        {ask && (
          <>
            <span className="text-sm text-secondary-foreground">
              “<span data-user-content className="wrap-anywhere">{ask.purpose}</span>” · asked {clock(approval.created)}{ask.repo ? <> in <span data-user-content>{ask.repo}</span></> : null}
            </span>
            <span className="flex flex-wrap gap-1.5">
              <Badge><span data-user-content>{accessSummary(ask)}</span></Badge>
              <Badge>for {ask.minutes} min</Badge>
            </span>
          </>
        )}
        {busy && <span role="status" className="text-xs text-muted-foreground">{vault.approve}</span>}
      </div>
      <span className="flex gap-2">
        <Button disabled={disabled} onClick={() => onAnswer(false)}>Deny</Button>
        <Button variant="primary" disabled={disabled} onClick={() => onAnswer(true)}>
          {busy && <Spinner />}
          Approve…
        </Button>
      </span>
    </ShadCard>
  );
}

function LiveGrant({ grant: g, now, disabled, onRevoke }: { grant: VaultGrant; now: number; disabled: boolean; onRevoke: () => void }) {
  const left = timeLeft(g.expires, now);
  return (
    <div className="flex flex-wrap items-center gap-4 border-b px-5 py-3.5" data-tour="vault-grant" data-grant={g.id}>
      <ToolLogo provider={g.agent === "claude" ? "claude-code" : g.agent} small />
      <div className="flex min-w-60 flex-1 flex-col gap-0.5">
        <span className="text-sm">
          <span className="font-medium">{agentLabel(g.agent)}</span> can use <span data-user-content className="font-mono font-semibold">{g.account}</span> · <span data-user-content>{accessSummary(g)}</span>
        </span>
        <span className="text-xs text-muted-foreground">
          “<span data-user-content className="wrap-anywhere">{g.purpose}</span>” · {g.uses} {g.uses === 1 ? "use" : "uses"} · until {clock(g.expires)}
          {g.note && <> · {g.note}</>}
        </span>
      </div>
      <div className="flex w-44 flex-col gap-1.5">
        <span className="text-xs text-secondary-foreground">{left}</span>
        <Progress value={leftPercent(g, now)} aria-label={`Time left for ${g.account}`} className="h-1.5 bg-muted" />
      </div>
      <Button size="sm" variant="danger-secondary" disabled={disabled} onClick={onRevoke}>Revoke</Button>
    </div>
  );
}

/* ---------- adding and editing an account ---------- */

/** How many services show as pills; the rest are one menu away. The CLI lists the common ones first. */
const SHOWN_SERVICES = 6;
const MORE = "openbox:more";

/**
 * Picks the service an API key is for: the common services as pills, the rest in a "More services"
 * menu, and "Other API…" (`other`) for any HTTPS API. A service picked from the menu joins the pills
 * so the choice stays in sight.
 */
export function ServicePicker({ templates, value, other, onChange, disabled }: { templates: readonly { id: string; name: string }[]; value: string; other: string; onChange: (value: string) => void; disabled?: boolean }) {
  const shown = templates.slice(0, SHOWN_SERVICES);
  const rest = templates.slice(SHOWN_SERVICES);
  const picked = rest.find((t) => t.id === value);
  const pills = [...shown, ...(picked ? [picked] : [])].map((t) => ({ value: t.id, label: t.name }));
  return (
    <div className="flex flex-col gap-2">
      {/* The heading row carries the long tail, so the pills keep one tidy block under it. */}
      <div className="flex items-center justify-between gap-3">
        <span className="text-sm font-medium">Service</span>
        {rest.length > 0 && (
          <PopUp label="More services" value={MORE} disabled={disabled} onChange={(v) => { if (v !== MORE) onChange(v); }}
            items={[{ value: MORE, label: `More services (${rest.length})`, disabled: true }, ...rest.map((t) => ({ value: t.id, label: t.name }))]} />
        )}
      </div>
      <ChoiceGroup label="Service" value={value} disabled={disabled} onChange={onChange} options={[...pills, { value: other, label: "Other API…" }]} />
    </div>
  );
}

/** The form's text fields, as typed; built into an account on save. */
export interface Draft {
  kind: VaultKind;
  name: string;
  note: string;
  maxMinutes: string;
  apiUrl: string;
  keyEnv: string;
  baseEnv: string;
  header: string;
  prefix: string;
  rawKey: boolean;
  readOnly: boolean;
  appId: string;
  installationId: string;
  repos: string;
  permissions: string;
  region: string;
  roles: string;
  externalId: string;
  username: string;
  url: string;
}

export function draftOf(a: VaultAccount | null): Draft {
  return {
    kind: a?.kind ?? "apikey",
    name: a?.name ?? "",
    note: a?.note ?? "",
    maxMinutes: a?.max_minutes ? String(a.max_minutes) : "",
    apiUrl: a?.api_url ?? "",
    keyEnv: a?.key_env ?? "",
    baseEnv: a?.base_env ?? "",
    header: a?.header ?? "",
    prefix: a?.prefix ?? "",
    rawKey: a?.raw_key ?? false,
    readOnly: a?.kind === "apikey" && (a.scopes ?? []).length > 0 && !(a.scopes ?? []).includes("full"),
    appId: a?.app_id ?? "",
    installationId: a?.installation_id ?? "",
    repos: (a?.repos ?? []).join(", "),
    permissions: Object.entries(a?.permissions ?? {}).map(([p, l]) => `${p}:${l}`).join(", "),
    region: a?.region ?? "",
    roles: (a?.kind === "aws" ? a.scopes ?? [] : []).join("\n"),
    externalId: a?.external_id ?? "",
    username: a?.username ?? "",
    url: a?.url ?? "",
  };
}

const list = (text: string, by: RegExp) => text.split(by).map((s) => s.trim()).filter(Boolean);

/** The account the CLI saves, from the form: only the kind's own fields, empty ones left out. */
export function accountOf(d: Draft): VaultAccount {
  const a: VaultAccount = { name: d.name.trim(), kind: d.kind };
  if (d.note.trim()) a.note = d.note.trim();
  const max = Number(d.maxMinutes);
  if (d.maxMinutes.trim() && Number.isInteger(max) && max > 0) a.max_minutes = max;
  const set = <K extends keyof VaultAccount>(key: K, value: string) => { if (value.trim()) a[key] = value.trim() as VaultAccount[K]; };
  switch (d.kind) {
    case "apikey":
      set("api_url", d.apiUrl);
      set("key_env", d.keyEnv);
      set("base_env", d.baseEnv);
      set("header", d.header);
      if (d.prefix) a.prefix = d.prefix;
      if (d.rawKey) a.raw_key = true;
      a.scopes = d.readOnly ? ["read"] : ["full", "read"];
      break;
    case "github": {
      set("app_id", d.appId);
      set("installation_id", d.installationId);
      const repos = list(d.repos, /[\s,]+/);
      if (repos.length) a.repos = repos;
      const perms = Object.fromEntries(list(d.permissions, /[\s,]+/).map((p) => p.split(":").map((s) => s.trim()) as [string, string]));
      if (Object.keys(perms).length) a.permissions = perms;
      break;
    }
    case "aws":
      set("region", d.region);
      set("external_id", d.externalId);
      a.scopes = list(d.roles, /[\s,]+/);
      break;
    case "password":
      set("username", d.username);
      set("url", d.url);
      a.scopes = ["use"];
      break;
  }
  return a;
}

/** The secret fields a kind needs that are still empty; an empty list means the form can save. */
export function missingSecret(kind: VaultKind, secret: Record<string, string>): string[] {
  return MATERIAL[kind].filter((f) => !f.optional && !secret[f.key]?.trim()).map((f) => f.label);
}
function AccountEditor({ account, taken, onDone, onCancel }: { account: VaultAccount | null; taken: string[]; onDone: () => void; onCancel: () => void }) {
  const editing = account !== null;
  const { vault } = useApp().platform.strings;
  const id = useId();
  const save = useCli();
  const templates = useDocument(["vault", "templates"], isVaultTemplates);
  const [draft, setDraft] = useState<Draft>(() => draftOf(account));
  // The secret lives only in this form's memory, and is dropped when the form closes.
  const [secret, setSecret] = useState<Record<string, string>>({});
  const [template, setTemplate] = useState("");
  const change = (patch: Partial<Draft>) => setDraft((d) => ({ ...d, ...patch }));
  const close = (done: boolean) => {
    setSecret({});
    if (done) onDone();
    else onCancel();
  };

  const nameTaken = !editing && taken.includes(draft.name.trim());
  const nameValid = /^[a-z0-9][a-z0-9._-]{0,47}$/.test(draft.name.trim());
  const missing = missingSecret(draft.kind, secret);
  const kindReady =
    draft.kind === "apikey" ? draft.apiUrl.trim().startsWith("https://")
      : draft.kind === "github" ? Boolean(draft.appId.trim() && draft.installationId.trim())
        : draft.kind === "aws" ? list(draft.roles, /[\s,]+/).length > 0
          : true;
  const ready = nameValid && !nameTaken && kindReady && missing.length === 0;

  function pickTemplate(value: string) {
    setTemplate(value);
    const t = templates.doc?.templates.find((x) => x.id === value);
    if (!t) {
      change({ apiUrl: "", keyEnv: "", baseEnv: "", header: "", prefix: "", rawKey: false });
      return;
    }
    change({ apiUrl: t.api_url, keyEnv: t.key_env, baseEnv: t.base_env, header: t.header ?? "", prefix: t.prefix ?? "", rawKey: t.raw_key ?? false, ...(draft.name ? {} : { name: t.id }) });
  }

  async function submit() {
    const material = Object.fromEntries(Object.entries(secret).filter(([, v]) => v.trim()));
    const out = await save.run(["vault", "account", "save"], { account: accountOf(draft), material });
    if (out && out.kind === "document") close(true);
  }

  const field = (key: keyof Draft, label: string, hint?: string, placeholder?: string, mono = false) => (
    <Field label={label} htmlFor={`${id}-${key}`} hint={hint}>
      <Input id={`${id}-${key}`} className={mono ? "font-mono" : undefined} value={String(draft[key])} placeholder={placeholder} autoComplete="off" spellCheck={false} onChange={(e) => change({ [key]: e.target.value } as Partial<Draft>)} />
    </Field>
  );
  const chosenTemplate = templates.doc?.templates.find((t) => t.id === template);
  const title = editing ? `Edit ${account.name}` : "Add an Account";

  return (
    <Drawer
      label={title}
      modal
      wide
      onClose={() => close(false)}
      head={
        <div className="flex flex-col gap-1">
          <h2 className="font-heading text-lg font-semibold">{title}</h2>
          <p className="text-sm text-muted-foreground">Agents ask for it by name. They never see the secret.</p>
        </div>
      }
      foot={
        <>
          <span className="flex flex-1 items-center gap-1.5 text-xs text-muted-foreground"><Icon name="lock" size={14} />{vault.accountHint}</span>
          <Button onClick={() => close(false)} disabled={save.busy}>Cancel</Button>
          <Button variant="primary" disabled={!ready || save.busy} onClick={() => void submit()}>
            {save.busy && <Spinner />}
            {editing ? "Save…" : "Add Account…"}
          </Button>
        </>
      }
    >
      <Stack>
        {!editing && (
          <fieldset className="flex flex-col gap-2">
            <legend className="mb-2 text-sm font-medium">What kind of account?</legend>
            <ChoiceGroup label="Kind" look="card" value={draft.kind}
              onChange={(k) => { if (k !== draft.kind) { change({ kind: k }); setSecret({}); } }}
              options={KIND_ORDER.map((k) => ({ value: k, label: KIND_LABEL[k], description: KIND_SUB[k], icon: KIND_ICON[k] }))} />
          </fieldset>
        )}
        {draft.kind === "apikey" && !editing && templates.doc && (
          <div className="flex flex-col gap-2">
            <ServicePicker templates={templates.doc.templates} value={template} other="" onChange={pickTemplate} />
            {chosenTemplate?.note && <span className="text-xs text-muted-foreground">{chosenTemplate.note}</span>}
          </div>
        )}
        {!editing && field("name", "Name", "What agents ask for: lowercase letters, digits, dot, dash or underscore.", "openai", true)}
        {nameTaken && <Note role="alert">An account with this name already exists. Edit it instead.</Note>}
        {draft.kind === "apikey" && (template === "" || editing) && field("apiUrl", "API address", "Requests go here through OpenBox's local proxy, which adds the key.", "https://api.example.com/v1", true)}
        {draft.kind === "apikey" && template !== "" && !editing && (
          <Note>Requests go to <span className="font-mono" data-user-content>{draft.apiUrl}</span> through OpenBox&apos;s local proxy, which adds the key.</Note>
        )}
        {draft.kind === "github" && (
          <>
            <div className="grid gap-4 sm:grid-cols-2">
              {field("appId", "App ID", undefined, undefined, true)}
              {field("installationId", "Installation ID", undefined, undefined, true)}
            </div>
            {field("repos", "Repositories", "Comma-separated. Leave empty for every repository the app is installed on.", "owner/repo", true)}
            {field("permissions", "Most an agent may ask for", "Such as contents:write, pull_requests:write. Leave empty for whatever the app has.", undefined, true)}
          </>
        )}
        {draft.kind === "aws" && (
          <>
            <Field label="Roles agents may assume" htmlFor={`${id}-roles`} hint="One role ARN per line. Each grant is a short STS session for one role.">
              <Textarea id={`${id}-roles`} className="font-mono" value={draft.roles} rows={3} spellCheck={false} onChange={(e) => change({ roles: e.target.value })} />
            </Field>
            <div className="grid gap-4 sm:grid-cols-2">
              {field("region", "Region", undefined, "us-east-1", true)}
              {field("externalId", "External ID", "Only if the role requires one.", undefined, true)}
            </div>
          </>
        )}
        {draft.kind === "password" && (
          <div className="grid gap-4 sm:grid-cols-2">
            {field("username", "Username")}
            {field("url", "Sign-in address")}
          </div>
        )}

        {MATERIAL[draft.kind].map((f) => (
          <Field key={f.key} label={f.optional ? `${f.label} (optional)` : f.label} htmlFor={`${id}-secret-${f.key}`} hint={editing ? "Enter the secret again to save changes; it replaces the one saved." : undefined}>
            {f.multiline ? (
              <Textarea id={`${id}-secret-${f.key}`} rows={4} className="font-mono text-xs" autoComplete="off" spellCheck={false} value={secret[f.key] ?? ""} onChange={(e) => setSecret((s) => ({ ...s, [f.key]: e.target.value }))} />
            ) : (
              <Input id={`${id}-secret-${f.key}`} type="password" className="font-mono" autoComplete="off" spellCheck={false} value={secret[f.key] ?? ""} onChange={(e) => setSecret((s) => ({ ...s, [f.key]: e.target.value }))} />
            )}
          </Field>
        ))}

        {draft.kind === "apikey" && (
          <label className="flex items-center gap-3 rounded-lg border px-3.5 py-3 text-sm">
            <Checkbox checked={draft.readOnly} onCheckedChange={(on) => change({ readOnly: on === true })} />
            <span className="flex flex-col">
              <span className="font-medium">Read only</span>
              <span className="text-xs text-muted-foreground">Agents can read with it, never change anything.</span>
            </span>
          </label>
        )}

        <Disclosure summary="Advanced: variable names, a note for agents and the longest access" defaultOpen={editing && Boolean(draft.note || draft.maxMinutes)}>
          <Stack className="pt-3">
            {draft.kind === "apikey" && (
              <div className="grid gap-4 sm:grid-cols-2">
                {field("keyEnv", "Key variable", "Where the agent's tool looks for its key.", "OPENBOX_VAULT_API_KEY", true)}
                {field("baseEnv", "Address variable", undefined, "OPENBOX_VAULT_API_BASE", true)}
              </div>
            )}
            {field("note", "Note for agents", "Shown when an agent lists the accounts it may ask for.")}
            {field("maxMinutes", "Longest access, in minutes", "60 unless set; at most 720.", "60")}
          </Stack>
        </Disclosure>
        <ErrorNote title="Couldn't save the account" message={plainError(save.error)} />
      </Stack>
    </Drawer>
  );
}

/**
 * The organization's Team Vault: accounts kept on the platform, listed by the resource lane
 * as team.NAME. They are changed on the dashboard, not here; approving a request for one
 * asks Touch ID and then the platform, which may also need an organization approver.
 */
function TeamVault({ status, upgradeUrl, accounts, awaiting }: { status: string; upgradeUrl?: string; accounts: VaultAccount[]; awaiting: VaultApproval[] }) {
  const { device, vault } = useApp().platform.strings;
  const needsPlan = status === "needs_plan";
  const unreachable = status !== "connected" && !needsPlan;
  return (
    <Card title="Team Vault" tour="vault-team" label="Team Vault"
      right={<span className="flex items-center gap-2">{unreachable && <Badge tone="warn">Unreachable</Badge>}<PlanBadge plan="team" /></span>}>
      {needsPlan && (
        <CardBody>
          <NeedsTeamPlan feature="The Team Vault" upgradeUrl={upgradeUrl}>
            Your organization's plan doesn't include shared accounts. Your own accounts above stay free.
          </NeedsTeamPlan>
        </CardBody>
      )}
      {unreachable && (
        <CardBody>
          <Note role="status"><span data-user-content>{status.replace(/^unreachable:\s*/, "")}</span></Note>
        </CardBody>
      )}
      {awaiting.map((a) => (
        <ListRow key={a.id} mark="…" tone="warn" title="Waiting for an organization approver">
          <span data-user-content className="wrap-anywhere">{a.what}</span>
        </ListRow>
      ))}
      {accounts.length === 0 && !unreachable && !needsPlan && (
        <EmptyState title="No team accounts">
          Your organization keeps shared accounts on the dashboard. {vault.unavailable ?? <>
            To use them from this {device}, run <code className="font-mono text-xs">openbox vault team enroll</code> in Terminal.
          </>}
        </EmptyState>
      )}
      {accounts.map((a) => (
        <ListRow
          key={a.name}
          mark={KIND_LABEL[a.kind].charAt(0)}
          tone="info"
          title={
            <span className="flex items-center gap-2">
              <span data-user-content>{a.name}</span>
              <Badge>{KIND_LABEL[a.kind]}</Badge>
              {a.team?.sensitive && <Badge tone="warn">Needs an approver</Badge>}
            </span>
          }
        >
          <span data-user-content className="wrap-anywhere">{accountSummary(a)}</span>
          {a.note && <span data-user-content>{a.note}</span>}
        </ListRow>
      ))}
    </Card>
  );
}
