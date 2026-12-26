import { type ReactNode, useEffect, useId, useState } from "react";
import { Card as ShadCard } from "@/components/ui/card";
import { Progress } from "@/components/ui/progress";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { useApp, useCli, useDocument } from "../app-context";
import { TeamSuggestion } from "../ui/TeamSuggestion";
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
import { SettingsBlock, SettingsItem, SettingsSection } from "./settings-rows";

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

const KIND_LABEL: Record<VaultKind, string> = { apikey: "API key", github: "GitHub App", aws: "AWS", password: "Login" };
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

type AskFacts = Pick<VaultAsk, "kind" | "scope" | "repos" | "reveal" | "minutes" | "repo">;

/** The permissions a request or grant gives, in full (the CLI's own wording, vault.Describe). */
export function permissionDetail(ask: AskFacts, account?: VaultAccount): string {
  switch (ask.kind) {
    case "github":
      return `${ask.scope} on ${ask.repos?.length ? ask.repos.join(", ") : "every repository the app can reach"}`;
    case "apikey":
      return `${ask.scope === "read" ? "Read-only use" : "Full use"} of ${account?.api_url ?? "the API"}`;
    case "aws":
      return `Whatever the role ${ask.scope} allows`;
    case "password": {
      const who = [account?.username, account?.url].filter(Boolean).join(" at ");
      return who ? `Sign-in as ${who}` : "Sign-in with the saved login";
    }
  }
}

/** How a command run with the grant receives it (internal/resources/vault/mint.go). */
export function deliverySummary(ask: Pick<VaultAsk, "kind" | "reveal">): string {
  const how: Record<VaultKind, string> = {
    apikey: "Catalyst passes the key on for the agent, so the agent never sees it.",
    github: "A temporary GitHub key, given to the command only.",
    aws: "Temporary AWS access, given to the command only.",
    password: "The username and password, given to the command only.",
  };
  return how[ask.kind] + (ask.reveal ? " The agent also asked to see it, so it may end up in the agent’s chat history." : "");
}

/**
 * Whether the grant's time limit holds without anyone's help: the proxy cuts an API key off and AWS
 * ends its session itself, while a GitHub token is revoked by request and a password, once seen,
 * keeps working until it is changed.
 */
export function timeLimit(ask: Pick<VaultAsk, "kind" | "minutes" | "requested_minutes">): { enforced: boolean; text: string } {
  const limit = timeLimitOf(ask);
  // The account's own minimum or maximum changed the time asked for: say so, so the card is not read
  // as the agent's own ask.
  const asked = ask.requested_minutes;
  if (asked && asked !== ask.minutes) limit.text += ` The agent asked for ${asked} min; this account ${asked < ask.minutes ? "gives at least" : "allows at most"} ${ask.minutes}.`;
  return limit;
}

function timeLimitOf(ask: Pick<VaultAsk, "kind" | "minutes">): { enforced: boolean; text: string } {
  const n = ask.minutes;
  switch (ask.kind) {
    case "apikey":
      return { enforced: true, text: `Proxy access ends ${n} min after you allow it.` };
    case "aws":
      return { enforced: true, text: `AWS ends the session ${n} min after you allow it.` };
    case "github":
      return { enforced: false, text: `Catalyst asks GitHub to cancel the key after ${n} min. If GitHub doesn’t, it stops working within an hour.` };
    case "password":
      return { enforced: false, text: `Catalyst stops handing out the login after ${n} min, but the password keeps working until you change it.` };
  }
}

/** Where the access reaches further than the request's own task, said beside the decision. */
export function broaderThanTask(ask: AskFacts, account?: VaultAccount): string[] {
  const out: string[] = [];
  if (ask.kind === "github" && !ask.repos?.length) out.push(`Every repository the app can reach${ask.repo ? `, not only ${ask.repo}` : ""}.`);
  if (ask.kind === "apikey" && ask.scope === "full" && (account?.scopes ?? []).includes("read")) out.push("Full use of the API, including changes. This account also allows read-only use.");
  if (ask.kind === "aws") out.push("Everything the role allows, not only this task.");
  if (ask.kind === "password") out.push("Everything this login can do. A password can’t be limited.");
  if (ask.reveal) out.push("The secret is shown to the agent, not only handed to the command.");
  return out;
}

/** What still holds after a grant is withdrawn or ends, per method (docs/credentials-and-secrets.md). */
export function afterWithdrawal(g: Pick<VaultGrant, "kind" | "expires" | "credential_expires">): string {
  switch (g.kind) {
    case "apikey":
      return "Revoking ends proxy access at once. The key itself never left Catalyst.";
    case "github":
      return g.credential_expires
        ? `Revoking asks GitHub to revoke the token, and this page says whether it did. If not, the token stops working at ${clock(g.credential_expires)}.`
        : "Revoking asks GitHub to revoke the token. Catalyst can’t confirm GitHub did. If not, the key stops working when it expires.";
    case "aws":
      return `Credentials already issued keep working until ${clock(g.expires)}, even if you revoke.`;
    case "password":
      return "The command saw the password. Revoking stops it being used through Catalyst; change the password to stop it working anywhere.";
  }
}

/** What an ended grant still leaves behind, if anything. */
export function endedNote(g: Pick<VaultGrant, "kind" | "expires" | "ended" | "end_reason" | "revocation" | "credential_expires">, now: number): string | null {
  switch (g.kind) {
    case "password":
      return "The command saw the password: change it to cut off what was seen.";
    case "aws":
      return g.ended && Date.parse(g.expires) > now ? `Credentials already issued keep working until ${clock(g.expires)}.` : null;
    case "github": {
      if (!g.ended) return null;
      const until = g.credential_expires && Date.parse(g.credential_expires) > now ? ` It stops working at ${clock(g.credential_expires)}.` : "";
      switch (g.revocation) {
        case "confirmed":
          return "GitHub revoked the token.";
        case "requested":
          return `Catalyst asked GitHub to revoke the token and is waiting for its answer.${until}`;
        case "failed":
          return `GitHub didn't revoke the token.${until || " It stops working within an hour of approval."}`;
        case "unavailable":
          return `Catalyst restarted before it could revoke the token.${until || " It stops working within an hour of approval."}`;
        default:
          return "Catalyst asks GitHub to revoke the token; this page can't confirm GitHub did. If not, it stops working within an hour of approval.";
      }
    }
    case "apikey":
      return null;
  }
}

/** A CLI error, without the CLI's own prefix. */
const plainError = (message: string | null) => message?.replace(/^openbox vault:\s*/, "") ?? null;


const KIND_ICON: Record<VaultKind, IconName> = { apikey: "key", github: "branch", aws: "cloud", password: "user" };
const KIND_SUB: Record<VaultKind, string> = {
  apikey: "OpenAI, Anthropic or another online service",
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

export default function Vault({ embedded = false }: { /** Shown as Settings › Vault: the body only, without a window of its own. */ embedded?: boolean }) {
  const { platform } = useApp();
  const { vault } = platform.strings;
  const status = useDocument(["vault", "status"], isVaultStatus, undefined, POLL_MS);
  const action = useCli();
  const [editing, setEditing] = useState<{ account: VaultAccount | null } | null>(null);
  const [removing, setRemoving] = useState<VaultAccount | null>(null);
  const [answering, setAnswering] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const reload = status.reload;
  // Expiry is judged by this Mac's clock, never by the CLI's record alone: after the Mac sleeps, a
  // grant past its time must not look live while the lane catches up. Waking, focusing or a tick
  // that comes late (the Mac slept through it) reads the clock and the vault again.
  useEffect(() => {
    let last = Date.now();
    const tick = () => {
      const t = Date.now();
      if (t - last > 30_000) reload();
      last = t;
      setNow(t);
    };
    const wake = () => {
      if (document.visibilityState !== "visible") return;
      last = Date.now();
      setNow(last);
      reload();
    };
    const timer = setInterval(tick, 15_000);
    window.addEventListener("focus", wake);
    document.addEventListener("visibilitychange", wake);
    return () => {
      clearInterval(timer);
      window.removeEventListener("focus", wake);
      document.removeEventListener("visibilitychange", wake);
    };
  }, [reload]);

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

  const addKey = (
    <Button variant="secondary" size="sm" data-tour="vault-add" disabled={!canChange || action.busy} onClick={() => setEditing({ account: null })}>
      Add a key
    </Button>
  );
  const frame = (content: ReactNode) => embedded ? content : (
    <Window toolbar={<Toolbar title="Vault" page="vault" />}>
      <Page>{content}</Page>
    </Window>
  );

  if (!doc) {
    return frame(
      <div className="flex flex-col gap-7">
        <p className="text-sm text-muted-foreground">Accounts your agents use without seeing the secret.{vault.unavailable ? "" : " Secrets stay in your Keychain."}</p>
        {status.error ? <LaneDown message={plainError(status.error)} onRetry={status.reload} /> : <Loading label="Loading the vault…" />}
      </div>,
    );
  }

  return frame(
    <>
      <div className="flex flex-col gap-7">
        <p className="text-sm text-muted-foreground">Accounts your agents use without seeing the secret.{vault.unavailable ? "" : " Secrets stay in your Keychain."}</p>
        {!canChange && (
          <Callout tone="neutral" icon="lock" title={vault.unavailable ?? "Open the Catalyst app to make changes"}>
            {vault.unavailable ? "You can’t approve requests or change accounts on this device." : "Only the installed Catalyst app can approve requests and change accounts. You can still see and revoke access here."}
          </Callout>
        )}
        <ErrorNote title="Vault couldn’t do that" message={plainError(action.error)} />

        {pending.length > 0 && (
          <section aria-label="Requests waiting" data-tour="vault-requests" className="flex flex-col gap-3">
            {pending.map((a) => (
              <Request key={a.id} approval={a} account={doc.accounts.find((x) => x.name === a.vault?.account)} busy={answering === a.id} disabled={!canChange || action.busy} onAnswer={(approve) => void answer(a, approve)} />
            ))}
          </section>
        )}

        <SettingsSection title="Personal accounts" data-tour="vault-accounts"
          right={<>{doc.team !== undefined && <PlanBadge plan="free" />}{addKey}</>}>
          {ownAccounts.length === 0 && (
            <SettingsBlock>
              {vault.unavailable ?? "No accounts yet. Add an API key, a GitHub app, an AWS role or a login. Agents ask for it by name, and you approve each use."}
            </SettingsBlock>
          )}
          {ownAccounts.map((a) => (
            <AccountRow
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
        </SettingsSection>

        <TeamSuggestion topic="vault" when={canChange && !vault.unavailable && !platform.upcoming?.has("vault") && doc.team === undefined
          && !status.error && !action.error && !action.busy && pending.length === 0 && awaiting.length === 0 && editing === null && removing === null} />
        {doc.team !== undefined && <TeamVault status={doc.team} upgradeUrl={doc.upgrade_url} accounts={teamAccounts} awaiting={awaiting} />}

        <SettingsSection title="Live access" data-tour="vault-grants" right={soonest ? `Next ends in ${timeLeft(soonest.expires, now).replace(" left", "")}` : "What agents can use right now"}>
          {live.length === 0 && <SettingsBlock>Nothing live. When you approve a request, it shows here with the time it has left.</SettingsBlock>}
          {live.map((g) => (
            <LiveGrant key={g.id} grant={g} now={now} disabled={action.busy} onRevoke={() => void after(action.run(["vault", "revoke", g.id]))} />
          ))}
          {ended.length > 0 && (
            <SettingsBlock>
              <Disclosure summary={`Ended (${ended.length})`}>
                <ul className="flex flex-col gap-2 pt-2" aria-label="Ended access">
                  {ended.map((g) => (
                    <li key={g.id} className="text-sm text-muted-foreground" data-ended-grant>
                      <span className="text-foreground">{agentLabel(g.agent)}</span> used <span data-user-content className="font-mono">{g.account}</span> for “<span data-user-content>{g.purpose}</span>” · ended {when(g.ended ?? g.expires)}
                      {g.end_reason ? <> · {g.end_reason}</> : !g.ended && <> · expired</>} · {g.uses} {g.uses === 1 ? "use" : "uses"}
                      {endedNote(g, now) && <span className="block text-xs" data-ended-note>{endedNote(g, now)}</span>}
                    </li>
                  ))}
                </ul>
              </Disclosure>
            </SettingsBlock>
          )}
        </SettingsSection>

        <ol aria-label="How the Vault works" className="grid gap-2.5 sm:grid-cols-3">
          {["An agent asks for a key", "You approve, for a set time", "Access ends on its own"].map((step, i) => (
            <li key={step} className="rounded-lg border px-3 py-2.5 text-sm text-foreground">
              <strong className="font-mono text-primary">{i + 1}</strong> {step}
            </li>
          ))}
        </ol>
      </div>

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
    </>,
  );
}

function AccountRow({ account: a, usage, actions }: { account: VaultAccount; usage: string; actions: ReactNode }) {
  return (
    <SettingsItem
      data-tour="vault-account"
      data-account={a.name}
      title={<span className="flex flex-wrap items-center gap-2"><span data-user-content className="font-mono">{a.name}</span><Badge>{KIND_LABEL[a.kind]}</Badge></span>}
      description={<span data-user-content>{accountSummary(a)}</span>}
      control={<><Badge tone="ok">In the Vault</Badge>{actions}</>}
    >
      {a.note && <div data-user-content className="text-xs text-muted-foreground">{a.note}</div>}
      <div className="text-xs text-muted-foreground">{usage}</div>
    </SettingsItem>
  );
}

/** What a failed read says: the CLI's own text is not written for people. */
const LOAD_ERROR = "Catalyst couldn’t read this right now. Try again.";

/** The resource lane serves the vault; without it there is nothing to show. */
function LaneDown({ message, onRetry }: { message: string | null; onRetry: () => void }) {
  const { vault } = useApp().platform.strings;
  // The CLI's missing-service advice assumes the service can be installed here.
  const missingService = vault.unavailable && message?.startsWith("the resource lane is not running");
  return (
    <Callout tone="warn" icon="lock" title={vault.unavailable ?? "Vault isn’t running"} action={<Button size="sm" onClick={onRetry}>Try again</Button>}>
      {vault.unavailable ? "You can continue using Catalyst without Vault." : "Reopen Catalyst to start Vault. If that doesn’t work, run setup again."}
      {message && !missingService && <span className="mt-1 block text-xs text-muted-foreground" data-user-content>{LOAD_ERROR}</span>}
    </Callout>
  );
}

/** One fact of a request, as a labelled row. */
function Fact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex gap-3 text-sm" data-fact={label}>
      <dt className="w-28 shrink-0 text-muted-foreground">{label}</dt>
      <dd className="min-w-0 flex-1 wrap-anywhere text-secondary-foreground">{children}</dd>
    </div>
  );
}

function Request({ approval, account, busy, disabled, onAnswer }: { approval: VaultApproval; account?: VaultAccount; busy: boolean; disabled: boolean; onAnswer: (approve: boolean) => void }) {
  const { vault } = useApp().platform.strings;
  const ask = approval.vault;
  const limit = ask ? timeLimit(ask) : null;
  const broader = ask ? broaderThanTask(ask, account) : [];
  return (
    <ShadCard className="gap-3 border-primary px-5 py-4 ring-3 ring-primary/10" data-tour="vault-request" data-request={approval.id}>
      <div className="flex items-center gap-4">
        {ask ? <ToolLogo provider={ask.agent === "claude" ? "claude-code" : ask.agent} /> : <IconTile icon="key" />}
        <span className="min-w-0 flex-1 text-base font-medium">
          {ask ? <>{agentLabel(ask.agent)} wants <span data-user-content className="font-mono font-semibold">{ask.account}</span></> : <span data-user-content>{approval.what}</span>}
        </span>
        <span className="text-xs text-muted-foreground">Answer by {clock(approval.expires)}</span>
      </div>
      {ask && limit && (
        <dl className="flex flex-col gap-1.5" aria-label="What is asked">
          <Fact label="Account">
            <span data-user-content className="font-mono">{ask.account}</span> · {KIND_LABEL[ask.kind]}
            {account ? <> · <span data-user-content>{accountSummary(account) || "No details saved"}</span></> : <> · Account details unknown</>}
          </Fact>
          <Fact label="Chat">
            {agentLabel(ask.agent)} · <span data-user-content className="font-mono">{ask.session || "Unknown"}</span>
            {ask.repo && <> in <span data-user-content>{ask.repo}</span></>} · asked {clock(approval.created)}
          </Fact>
          <Fact label="Reason">“<span data-user-content>{ask.purpose}</span>”</Fact>
          <Fact label="Permissions"><span data-user-content>{permissionDetail(ask, account)}</span></Fact>
          <Fact label="Expiry">{limit.text}</Fact>
          <Fact label="Delivery">{deliverySummary(ask)}</Fact>
        </dl>
      )}
      <div className="flex flex-wrap items-end gap-4">
        <div className="flex min-w-60 flex-1 flex-col gap-1">
          {broader.length > 0 && (
            <div className="flex flex-col gap-0.5 text-xs text-secondary-foreground" role="note" aria-label="Broader than the task" data-broader>
              <span className="font-medium text-foreground">Broader than the task</span>
              {broader.map((b) => <span key={b}>{b}</span>)}
            </div>
          )}
          {busy && <span role="status" className="text-xs text-muted-foreground">{vault.approve}</span>}
        </div>
        <span className="flex gap-2">
          <Button disabled={disabled} onClick={() => onAnswer(false)}>Deny</Button>
          <Button variant="primary" disabled={disabled} onClick={() => onAnswer(true)}>
            {busy && <Spinner />}
            {ask && limit?.enforced ? `Allow for ${ask.minutes} ${ask.minutes === 1 ? "minute" : "minutes"}…` : "Allow…"}
          </Button>
        </span>
      </div>
    </ShadCard>
  );
}

function LiveGrant({ grant: g, now, disabled, onRevoke }: { grant: VaultGrant; now: number; disabled: boolean; onRevoke: () => void }) {
  const left = timeLeft(g.expires, now);
  return (
    <div className="flex flex-wrap items-center gap-4 border-t py-3" data-tour="vault-grant" data-grant={g.id}>
      <ToolLogo provider={g.agent === "claude" ? "claude-code" : g.agent} small />
      <div className="flex min-w-60 flex-1 flex-col gap-0.5">
        <span className="text-sm">
          <span className="font-medium">{agentLabel(g.agent)}</span> can use <span data-user-content className="font-mono font-semibold">{g.account}</span> · <span data-user-content>{accessSummary(g)}</span>
        </span>
        <span className="text-xs text-muted-foreground">
          “<span data-user-content className="wrap-anywhere">{g.purpose}</span>” · chat <span data-user-content className="font-mono">{g.session || "Unknown"}</span> · {g.uses} {g.uses === 1 ? "use" : "uses"} · until {clock(g.expires)}
        </span>
        <span className="text-xs text-secondary-foreground" data-withdrawal>{afterWithdrawal(g)}</span>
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
  const title = editing ? `Edit ${account.name}` : "Add an account";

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
            {editing ? "Save…" : "Add account…"}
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
        {draft.kind === "apikey" && (template === "" || editing) && field("apiUrl", "API address", "Requests go here through Catalyst's local proxy, which adds the key.", "https://api.example.com/v1", true)}
        {draft.kind === "apikey" && template !== "" && !editing && (
          <Note>Requests go to <span className="font-mono" data-user-content>{draft.apiUrl}</span> through Catalyst&apos;s local proxy, which adds the key.</Note>
        )}
        {draft.kind === "github" && (
          <>
            <div className="grid gap-4 sm:grid-cols-2">
              {field("appId", "App ID", undefined, undefined, true)}
              {field("installationId", "Installation ID", undefined, undefined, true)}
            </div>
            {field("repos", "Repositories", "Comma-separated. Leave empty for every repository the app is installed on.", "owner/repo", true)}
          </>
        )}
        {draft.kind === "aws" && (
          <>
            <Field label="Roles agents may assume" htmlFor={`${id}-roles`} hint="One AWS role ARN per line. Each approval gives short-lived access to one role.">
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
          <Field key={f.key} label={f.optional ? `${f.label} (optional)` : f.label} htmlFor={`${id}-secret-${f.key}`} hint={editing ? "Enter the secret again to save changes. It replaces the saved one." : undefined}>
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

        <Disclosure summary="Advanced" defaultOpen={editing && Boolean(draft.note || draft.maxMinutes || (draft.kind === "github" && draft.permissions))}>
          <Stack className="pt-3">
            {draft.kind === "github" && field("permissions", "Most an agent may ask for", "Such as contents:write, pull_requests:write. Leave empty for whatever the app has.", undefined, true)}
            {draft.kind === "apikey" && (
              <div className="grid gap-4 sm:grid-cols-2">
                {field("keyEnv", "Key variable", "Where the agent's tool looks for its key.", "OPENBOX_VAULT_API_KEY", true)}
                {field("baseEnv", "Address variable", undefined, "OPENBOX_VAULT_API_BASE", true)}
              </div>
            )}
            {field("note", "Note for agents", "Shown when an agent lists the accounts it may ask for.")}
            {field("maxMinutes", "Longest access, in minutes", "Default 60. Up to 720 (12 hours).", "60")}
          </Stack>
        </Disclosure>
        <ErrorNote title="Couldn’t save the account" message={plainError(save.error)} />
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
            Your organization’s plan doesn’t include shared accounts. Your own accounts above stay free.
          </NeedsTeamPlan>
        </CardBody>
      )}
      {unreachable && (
        <CardBody>
          <Note role="status"><span data-user-content>{status.replace(/^unreachable:\s*/, "")}</span></Note>
        </CardBody>
      )}
      {awaiting.map((a) => (
        <ListRow key={a.id} mark="…" tone="warn" title="Waiting for approval from your organization">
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
              {a.team?.sensitive && <Badge tone="warn">Needs approval</Badge>}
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
