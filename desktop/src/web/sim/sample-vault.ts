// The simulated Mac's vault: the accounts, a waiting request and the grants of the CLI's status
// golden, moved to the present, answering the Vault page's verbs as the real CLI does. It keeps no
// secret: a saved account's material is read for its shape and dropped, as the real lane never
// sees it either. It plays the OpenBox app (via_app), so every change can be clicked through.
// The vault is the same with or without the sample history: accounts, requests and grants are the
// developer's own setup, not the session history a fresh Mac starts without.
import statusGolden from "../../cli/__fixtures__/vault__status.json.golden?raw";
import templatesGolden from "../../cli/__fixtures__/vault__templates.json.golden?raw";
import type { VaultAccount, VaultApproval, VaultGrant, VaultStatusDoc } from "../../cli/vault-types";

const MINUTE = 60_000;
const at = (ms: number) => new Date(ms).toISOString().replace(/\.\d{3}Z$/, "Z");
const line = (value: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...value });
const fail = (message: string) => ({ code: 1, stderr: `openbox vault: ${message}` });
type Answer = { lines: string[] } | { code: number; stderr: string };

/** The id, name or grant a vault verb names: its first positional after the verb path. */
function positional(args: string[], from: number): string | undefined {
  return args.slice(from).find((a) => !a.startsWith("-"));
}

export function sampleVault() {
  const golden = JSON.parse(statusGolden) as VaultStatusDoc;
  // The golden's times sit on one morning; moved so its live grant is live and its request waiting.
  const shift = Date.now() - Date.parse(golden.approvals[0]?.created ?? golden.grants[0]?.created ?? new Date().toISOString()) - 2 * MINUTE;
  const moved = (ts: string | undefined) => (ts ? at(Date.parse(ts) + shift) : undefined);
  const state: { accounts: VaultAccount[]; grants: VaultGrant[]; approvals: VaultApproval[] } = {
    accounts: golden.accounts,
    grants: golden.grants.map((g) => ({ ...g, created: moved(g.created)!, expires: moved(g.expires)!, ended: moved(g.ended), last_used: moved(g.last_used) })),
    approvals: golden.approvals.map((a) => ({ ...a, created: moved(a.created)!, expires: at(Date.now() + 4 * MINUTE) })),
  };
  let next = 1;

  const status = (): VaultStatusDoc => ({ schema_version: 1, accounts: state.accounts, grants: state.grants, approvals: state.approvals, via_app: true });
  const end = (g: VaultGrant, reason: string) => Object.assign(g, { ended: at(Date.now()), end_reason: reason });

  /** The answer to one `openbox vault …` command, or undefined when it is not a vault verb. */
  return (args: string[], stdin: string | undefined): Answer | undefined => {
    if (args[0] !== "vault") return undefined;
    const verb = args[1] === "account" ? `account ${args[2] ?? ""}` : args[1];
    switch (verb) {
      case "status":
        return { lines: [line(status() as unknown as Record<string, unknown>)] };
      case "templates":
        return { lines: [JSON.stringify(JSON.parse(templatesGolden))] };
      case "answer": {
        const id = positional(args, 2);
        const approval = state.approvals.find((a) => a.id === id);
        if (!approval?.vault) return fail(`no vault request ${id}`);
        if (approval.state !== "pending") return { lines: [line({ approval, grant: null })] };
        const approve = args.includes("--approve");
        approval.state = approve ? "approved" : "denied";
        if (approve) {
          const now = Date.now();
          state.grants.push({ ...approval.vault, id: `g${String(next++).padStart(12, "0")}`, created: at(now), expires: at(now + approval.vault.minutes * MINUTE), uses: 0 });
        }
        return { lines: [line({ approval, grant: null })] };
      }
      case "account save": {
        let saved: { account?: VaultAccount; material?: Record<string, string> };
        try {
          saved = JSON.parse(stdin ?? "") as typeof saved;
        } catch {
          return fail(`expected {"account":{...},"material":{...}} on stdin`);
        }
        const account = saved.account;
        if (!account?.name || !saved.material || Object.keys(saved.material).length === 0) return fail(`no secret given for ${account?.name ?? "the account"}`);
        state.accounts = [account, ...state.accounts.filter((a) => a.name !== account.name)];
        for (const g of state.grants) if (g.account === account.name && !g.ended) end(g, "its account changed");
        return { lines: [line({ account })] };
      }
      case "account remove": {
        const name = positional(args, 3);
        state.accounts = state.accounts.filter((a) => a.name !== name);
        for (const g of state.grants) if (g.account === name && !g.ended) end(g, "its account was removed");
        return { lines: [line({ removed: name })] };
      }
      case "revoke": {
        const id = positional(args, 2);
        const grant = state.grants.find((g) => g.id === id && !g.ended);
        if (!grant) return fail(`no live grant ${id}`);
        end(grant, "revoked by you");
        return { lines: [line({ revoked: 1 })] };
      }
    }
    return undefined;
  };
}
