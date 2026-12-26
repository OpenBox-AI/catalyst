import type { Versioned } from "./types";

/**
 * The documents `openbox vault … --json` prints for the Vault page (cmd/openbox/vault.go, pinned
 * by cmd/openbox/testdata/vault/*.json.golden). None carries a secret: an account is its settings,
 * a grant its record. The secret only ever travels the other way, on `vault account save`'s stdin.
 */

export type VaultKind = "github" | "apikey" | "aws" | "password";

export interface VaultAccount {
  name: string;
  kind: VaultKind;
  note?: string;
  max_minutes?: number;
  scopes?: string[];
  app_id?: string;
  installation_id?: string;
  repos?: string[];
  permissions?: Record<string, string>;
  api_url?: string;
  header?: string;
  prefix?: string;
  raw_key?: boolean;
  key_env?: string;
  base_env?: string;
  region?: string;
  external_id?: string;
  username?: string;
  url?: string;
  user_env?: string;
  pass_env?: string;
  /** Set on an account of the organization's Team Vault: its secret stays with the platform. */
  team?: { id: string; sensitive?: boolean };
}

/** What an agent asked for: the part of a request, or of a grant, the developer is shown. */
export interface VaultAsk {
  account: string;
  kind: VaultKind;
  scope: string;
  repos?: string[];
  minutes: number;
  purpose: string;
  reveal?: boolean;
  session: string;
  agent: string;
  repo?: string;
  cwd?: string;
  /** The time the agent asked for, before the account's minimum or maximum changed it. */
  requested_minutes?: number;
}

/** How taking an ended GitHub grant's token back went; absent from an older CLI. */
export type VaultRevocation = "requested" | "confirmed" | "failed" | "unavailable";

export interface VaultGrant extends VaultAsk {
  id: string;
  created: string;
  expires: string;
  ended?: string;
  end_reason?: string;
  uses: number;
  last_used?: string;
  note?: string;
  /** When the credential itself stops working at its provider (a GitHub token's hour). */
  credential_expires?: string;
  revocation?: VaultRevocation;
}

export interface VaultApproval {
  id: string;
  what: string;
  created: string;
  expires: string;
  state: "pending" | "approved" | "denied" | "expired" | "failed" | string;
  vault?: VaultAsk;
  error?: string;
  /** The Team Vault grant an approved request waits on (state "awaiting_approver"). */
  team_grant?: string;
}

export interface VaultStatusDoc extends Versioned {
  accounts: VaultAccount[];
  grants: VaultGrant[];
  approvals: VaultApproval[];
  proxy_base?: string;
  /** The lane saw the OpenBox app calling: only then can the page approve or change accounts. */
  via_app: boolean;
  /** The Team Vault: absent when this lane has none, "connected", "needs_plan" when the organization's
   *  plan does not include it (it is part of Catalyst's team plan), or why it could not be listed. */
  team?: string;
  /** Where the organization changes its plan, while `team` is "needs_plan": the hosted billing page,
   *  and absent for a self-hosted organization, whose administrator changes it. */
  upgrade_url?: string;
}

export interface VaultTemplate {
  id: string;
  name: string;
  category: string;
  api_url: string;
  header?: string;
  prefix?: string;
  raw_key?: boolean;
  key_env: string;
  base_env: string;
  key_url?: string;
  note?: string;
}

export interface VaultTemplatesDoc extends Versioned {
  templates: VaultTemplate[];
}

const isObject = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
const KINDS: readonly string[] = ["github", "apikey", "aws", "password"];

const isAccount = (v: unknown): v is VaultAccount => isObject(v) && typeof v.name === "string" && typeof v.kind === "string" && KINDS.includes(v.kind);
const isAsk = (v: unknown): v is VaultAsk =>
  isObject(v) && typeof v.account === "string" && typeof v.scope === "string" && typeof v.minutes === "number" && typeof v.purpose === "string" && typeof v.agent === "string";
const isGrant = (v: unknown): v is VaultGrant => isAsk(v) && isObject(v) && typeof v.id === "string" && typeof v.expires === "string";
const isApproval = (v: unknown): v is VaultApproval => isObject(v) && typeof v.id === "string" && typeof v.state === "string" && (v.vault === undefined || isAsk(v.vault));

export function isVaultStatus(v: unknown): v is VaultStatusDoc {
  if (!isObject(v) || v.schema_version !== 1 || typeof v.via_app !== "boolean") return false;
  return Array.isArray(v.accounts) && v.accounts.every(isAccount)
    && Array.isArray(v.grants) && v.grants.every(isGrant)
    && Array.isArray(v.approvals) && v.approvals.every(isApproval);
}

export function isVaultTemplates(v: unknown): v is VaultTemplatesDoc {
  return isObject(v) && v.schema_version === 1 && Array.isArray(v.templates)
    && v.templates.every((t) => isObject(t) && typeof t.id === "string" && typeof t.name === "string" && typeof t.api_url === "string");
}

/** A grant still in use at `now`: not ended, not expired. */
export function grantLive(g: Pick<VaultGrant, "ended" | "expires">, now: number): boolean {
  return !g.ended && Date.parse(g.expires) > now;
}

/** The secret fields each kind keeps in the Keychain (the CLI's `material` keys). */
export const MATERIAL: Readonly<Record<VaultKind, readonly { key: string; label: string; optional?: boolean; multiline?: boolean }[]>> = {
  apikey: [{ key: "key", label: "API key" }],
  github: [{ key: "private_key", label: "Private key (PEM)", multiline: true }],
  aws: [
    { key: "access_key_id", label: "Access key ID" },
    { key: "secret_access_key", label: "Secret access key" },
    { key: "session_token", label: "Session token", optional: true },
  ],
  password: [{ key: "password", label: "Password" }],
};
