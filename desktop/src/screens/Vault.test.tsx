// @vitest-environment jsdom
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { AppProvider } from "../app-context";
import { createBridge } from "../cli/bridge";
import { macosStrings } from "../platform/macos/strings";
import { windowsStrings } from "../platform/windows/strings";
import { isVaultStatus, isVaultTemplates, type VaultStatusDoc } from "../cli/vault-types";
import { fakeCli, fakePlatform, fakeShell, inShell, type Reply } from "../testing/harness";
import { clock, when } from "../ui/parts";
import Vault, { accessSummary, accountOf, afterWithdrawal, agentLabel, broaderThanTask, endedNote, lastUse, leftPercent, missingSecret, timeLeft, timeLimit } from "./Vault";

const golden = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", `vault__${name}.json.golden`), "utf8").trim();

/** The status golden, its times moved so its request is waiting and its first grant live now. */
function statusNow(over: Partial<VaultStatusDoc> = {}): VaultStatusDoc {
  const doc = JSON.parse(golden("status")) as VaultStatusDoc;
  const shift = Date.now() - Date.parse(doc.approvals[0]!.created) - 60_000;
  const move = (ts?: string) => (ts ? new Date(Date.parse(ts) + shift).toISOString() : undefined);
  return {
    ...doc,
    grants: doc.grants.map((g) => ({ ...g, created: move(g.created)!, expires: move(g.expires)!, ended: move(g.ended), last_used: move(g.last_used) })),
    approvals: doc.approvals.map((a) => ({ ...a, created: move(a.created)!, expires: new Date(Date.now() + 240_000).toISOString() })),
    ...over,
  };
}

const line = (d: unknown) => JSON.stringify(d);

function setup(routes: Record<string, Reply | Reply[] | ((stdin: string | undefined) => Reply)>, strings = macosStrings, teamSuggestions?: boolean) {
  const cli = fakeCli({ "vault templates": { lines: [golden("templates")] }, ...routes });
  const bridge = createBridge(cli.transport);
  const platform = fakePlatform(cli, { strings });
  const wrapper = ({ children }: { children: ReactNode }) => <AppProvider runCli={bridge.runCli} platform={platform}>{children}</AppProvider>;
  render(inShell(<Vault embedded />, fakeShell({ section: "vault", teamSuggestions })), { wrapper });
  return Object.assign(cli, { platform });
}

describe("the CLI's vault documents", () => {
  it("read as the page's types, every golden", () => {
    expect(isVaultStatus(JSON.parse(golden("status")))).toBe(true);
    expect(isVaultTemplates(JSON.parse(golden("templates")))).toBe(true);
    expect(isVaultStatus({ ...JSON.parse(golden("status")), via_app: undefined })).toBe(false);
  });

  it("carry no secret field anywhere", () => {
    for (const name of ["status", "saved", "answer", "removed", "revoked"]) {
      expect(golden(name)).not.toMatch(/"(key|private_key|secret_access_key|session_token|password|material)":/);
    }
  });
});

describe("Vault", () => {
  it("shows the waiting request, the accounts with their last use, the live access with its time left and, folded, what ended", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    const requests = await screen.findByRole("region", { name: "Requests waiting" });
    expect(requests.textContent).toContain("Claude Code wants github-openbox");
    expect(requests.textContent).toContain("“push the release branch”");
    expect(requests.textContent).toContain("after 30 min");
    const accounts = screen.getByRole("region", { name: "Personal accounts" });
    for (const name of ["github-openbox", "openai", "aws-staging", "staging-admin"]) expect(accounts.textContent).toContain(name);
    // Each account says when an agent last used it, from the grants given for it.
    expect(accounts.querySelector("[data-account=openai]")!.textContent).toMatch(/Last used .* by Claude Code/);
    expect(accounts.querySelector("[data-account=staging-admin]")!.textContent).toContain("Not used yet");
    const live = screen.getByRole("region", { name: "Live access" });
    expect(live.textContent).toContain("run the eval suite against gpt-5");
    expect(live.textContent).toMatch(/\d+ (min|h).* left/);
    expect(within(live).getByRole("progressbar", { name: /Time left for openai/ })).toBeTruthy();
    expect(within(live).getByRole("button", { name: "Revoke" })).toBeTruthy();
    expect(within(live).getByRole("button", { name: "Ended (2)" })).toBeTruthy();
    expect(accounts.querySelector("[data-account=openai]")!.textContent).toContain("In the Vault");
    expect(screen.getByRole("list", { name: "How the Vault works" }).textContent).toContain("1 An agent asks for a key");
  });

  it("approves a request with the request's id, then reads the vault again", async () => {
    const cli = setup({
      "vault status": { lines: [line(statusNow())] },
      "vault answer 3c4d5e6f7a8b --approve": { lines: [golden("answer")] },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Allow…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("vault answer 3c4d5e6f7a8b --approve"));
    await waitFor(() => expect(cli.argsOf().filter((a) => a === "vault status").length).toBeGreaterThan(1));
  });

  it("shows the request's account, session, reason, permissions, expiry and delivery, and what reaches beyond the task", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    const card = await screen.findByRole("region", { name: "Requests waiting" });
    const fact = (label: string) => card.querySelector(`[data-fact="${label}"] dd`)!.textContent;
    expect(fact("Account")).toContain("github-openbox · GitHub App · contents:write, pull_requests:write");
    expect(fact("Chat")).toContain("Claude Code · claude:4242 in example-workspace");
    expect(fact("Reason")).toContain("push the release branch");
    expect(fact("Permissions")).toBe("contents:write on example-co/example-workspace");
    expect(fact("Expiry")).toContain("Catalyst asks GitHub to cancel the key after 30 min");
    expect(fact("Delivery")).toBe("A temporary GitHub key, given to the command only.");
    expect(card.textContent).toMatch(/Answer by/);
    // A GitHub token's time limit is a revocation request, so the button promises no minutes.
    expect(within(card).getByRole("button", { name: "Allow…" })).toBeTruthy();
    expect(card.querySelector("[data-broader]")).toBeNull();
  });

  it("offers a time-limited allow only where the limit holds, and says when access is broader than asked", async () => {
    const doc = statusNow();
    const base = doc.approvals[0]!;
    doc.approvals = [
      { ...base, id: "r-key", vault: { account: "openai", kind: "apikey", scope: "full", minutes: 20, purpose: "eval", session: "codex:1", agent: "codex" } },
      { ...base, id: "r-login", vault: { account: "staging-admin", kind: "password", scope: "use", minutes: 15, purpose: "sign in", session: "claude:2", agent: "claude" } },
    ];
    setup({ "vault status": { lines: [line(doc)] } });
    const key = await screen.findByText((_, el) => el?.getAttribute("data-request") === "r-key");
    expect(within(key).getByRole("button", { name: "Allow for 20 minutes…" })).toBeTruthy();
    expect(key.textContent).toContain("Catalyst passes the key on for the agent, so the agent never sees it.");
    expect(key.querySelector("[data-broader]")!.textContent).toContain("This account also allows read-only use.");
    const login = document.querySelector("[data-request=r-login]") as HTMLElement;
    expect(within(login).getByRole("button", { name: "Allow…" })).toBeTruthy();
    expect(login.textContent).toContain("Sign-in as ci-bot at https://staging.example.com/login");
    expect(login.textContent).toContain("the password keeps working until you change it");
    expect(login.querySelector("[data-broader]")!.textContent).toContain("A password can’t be limited.");
  });

  it("after a cancelled Touch ID and a separate time-limited approval, never shows a grant live past its expiry when the Mac wakes", async () => {
    const doc = statusNow();
    const base = doc.approvals[0]!;
    doc.grants = [];
    doc.approvals = [base, { ...base, id: "r-key", vault: { account: "openai", kind: "apikey", scope: "read", minutes: 15, purpose: "eval", session: "codex:1", agent: "codex" } }];
    let current: VaultStatusDoc = doc;
    const cli = setup({
      "vault status": () => ({ lines: [line(current)] }),
      "vault answer 3c4d5e6f7a8b --approve": { lines: [], code: 1, stderr: "openbox vault: not confirmed: nothing was given" },
      "vault answer r-key --approve": () => {
        const created = new Date().toISOString();
        current = {
          ...doc,
          approvals: [base, { ...doc.approvals[1]!, state: "approved" }],
          grants: [{ ...doc.approvals[1]!.vault!, id: "g-key", created, expires: new Date(Date.now() + 15 * 60_000).toISOString(), uses: 0 }],
        };
        return { lines: [golden("answer")] };
      },
    });
    const github = await screen.findByText((_, el) => el?.getAttribute("data-request") === "3c4d5e6f7a8b");
    fireEvent.click(within(github).getByRole("button", { name: "Allow…" }));
    expect(await screen.findByText("not confirmed: nothing was given")).toBeTruthy();
    // The cancelled request still waits; nothing was given for it.
    expect(document.querySelector("[data-request='3c4d5e6f7a8b']")).toBeTruthy();
    fireEvent.click(within(document.querySelector("[data-request=r-key]") as HTMLElement).getByRole("button", { name: "Allow for 15 minutes…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("vault answer r-key --approve"));
    const live = screen.getByRole("region", { name: "Live access" });
    await waitFor(() => expect(live.querySelector("[data-grant=g-key]")).toBeTruthy());
    // The Mac sleeps past the grant's expiry; the lane has not refreshed its record yet.
    const later = Date.now() + 20 * 60_000;
    const clockSpy = vi.spyOn(Date, "now").mockReturnValue(later);
    fireEvent(document, new Event("visibilitychange"));
    fireEvent(window, new Event("focus"));
    await waitFor(() => expect(live.querySelector("[data-grant=g-key]")).toBeNull());
    expect(within(live).getByRole("button", { name: "Ended (1)" })).toBeTruthy();
    expect(live.textContent).toContain("Nothing live.");
    clockSpy.mockRestore();
  });

  it("revokes a live grant by its id", async () => {
    const cli = setup({
      "vault status": { lines: [line(statusNow())] },
      "vault revoke g0a1b2c3d4e5f": { lines: [golden("revoked")] },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Revoke" }));
    await waitFor(() => expect(cli.argsOf()).toContain("vault revoke g0a1b2c3d4e5f"));
  });

  it("saves an API key account with its secret on stdin only, and forgets the secret after", async () => {
    let sent: string | undefined;
    const cli = setup({
      "vault status": { lines: [line(statusNow({ accounts: [] }))] },
      "vault account save": (stdin) => { sent = stdin; return { lines: [golden("saved")] }; },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Add a key" }));
    const dialog = await screen.findByRole("dialog", { name: "Add an account" });
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "openai" } });
    fireEvent.change(within(dialog).getByLabelText("API address"), { target: { value: "https://api.openai.com/v1" } });
    const save = within(dialog).getByRole("button", { name: "Add account…" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText("API key"), { target: { value: "sk-synthetic-not-real" } });
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const call = cli.calls.find((c) => c.args.join(" ") === "vault account save")!;
    expect(call.args).not.toContain("sk-synthetic-not-real");
    expect(JSON.parse(sent!)).toEqual({
      account: { name: "openai", kind: "apikey", api_url: "https://api.openai.com/v1", scopes: ["full", "read"] },
      material: { key: "sk-synthetic-not-real" },
    });
    expect(JSON.stringify({ ...localStorage })).not.toContain("sk-synthetic");
    expect(document.body.innerHTML).not.toContain("sk-synthetic");
  });

  it("shows the common services as choices and the rest in a menu", async () => {
    setup({ "vault status": { lines: [line(statusNow({ accounts: [] }))] } });
    fireEvent.click(await screen.findByRole("button", { name: "Add a key" }));
    const dialog = await screen.findByRole("dialog", { name: "Add an account" });
    const services = await within(dialog).findByRole("radiogroup", { name: "Service" });
    expect(within(services).getAllByRole("radio")).toHaveLength(7);
    expect(within(services).getByRole("radio", { name: "Other API…" })).toBeTruthy();
    expect(within(dialog).getByRole("combobox", { name: "More services" })).toBeTruthy();
  });

  it("keeps the form open with the CLI's reason when the save fails", async () => {
    setup({
      "vault status": { lines: [line(statusNow({ accounts: [] }))] },
      "vault account save": { lines: [], code: 1, stderr: "openbox vault: not confirmed: nothing was given" },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Add a key" }));
    const dialog = await screen.findByRole("dialog", { name: "Add an account" });
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "openai" } });
    fireEvent.change(within(dialog).getByLabelText("API address"), { target: { value: "https://api.openai.com/v1" } });
    fireEvent.change(within(dialog).getByLabelText("API key"), { target: { value: "sk-synthetic" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add account…" }));
    expect(await within(dialog).findByText("not confirmed: nothing was given")).toBeTruthy();
  });

  it("removes an account only after the question is answered", async () => {
    const cli = setup({
      "vault status": { lines: [line(statusNow())] },
      "vault account remove staging-admin": { lines: [golden("removed")] },
    });
    fireEvent.pointerDown(await screen.findByRole("button", { name: "More for staging-admin" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(await screen.findByRole("menuitem", { name: "Remove…" }));
    expect(cli.argsOf()).not.toContain("vault account remove staging-admin");
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(cli.argsOf()).toContain("vault account remove staging-admin"));
  });

  it("outside the Catalyst app, shows the vault but offers no change it would refuse", async () => {
    setup({ "vault status": { lines: [line(statusNow({ via_app: false }))] } });
    expect(await screen.findByText("Open the Catalyst app to make changes")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Add a key" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Allow…" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("button", { name: "More for openai" })).toBeNull();
  });

  it("says the vault isn't running when the resource lane is down", async () => {
    setup({ "vault status": { lines: [], code: 3, stderr: "openbox vault: the resource lane is not running; run `openbox init` to install it" } });
    expect(await screen.findByText("Vault isn’t running")).toBeTruthy();
    expect(screen.getByText("Reopen Catalyst to start Vault. If that doesn’t work, run setup again.")).toBeTruthy();
    expect(screen.getByText("Catalyst couldn’t read this right now. Try again.")).toBeTruthy();
    expect(screen.queryByText(/the resource lane is not running/)).toBeNull();
  });

  it("explains the Windows limit without sending users through setup again", async () => {
    setup({ "vault status": { lines: [], code: 3, stderr: "openbox vault: the resource lane is not running; run `openbox init` to install it" } }, windowsStrings);
    expect(await screen.findByText("Vault isn’t available on Windows.")).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/openbox init|run setup again|Keychain|Touch ID/);
  });
});

describe("account form", () => {
  const blank = { name: "x", note: "", maxMinutes: "", apiUrl: "", keyEnv: "", baseEnv: "", header: "", prefix: "", rawKey: false, readOnly: false,
    appId: "", installationId: "", repos: "", permissions: "", region: "", roles: "", externalId: "", username: "", url: "" };

  it("builds each kind's account from only its own fields", () => {
    expect(accountOf({ ...blank, kind: "github", appId: "1", installationId: "2", repos: "a/b, c/d", permissions: "contents:write pull_requests:read", region: "ignored" }))
      .toEqual({ name: "x", kind: "github", app_id: "1", installation_id: "2", repos: ["a/b", "c/d"], permissions: { contents: "write", pull_requests: "read" } });
    expect(accountOf({ ...blank, kind: "aws", roles: "arn:aws:iam::1:role/a\narn:aws:iam::1:role/b", maxMinutes: "15" }))
      .toEqual({ name: "x", kind: "aws", max_minutes: 15, scopes: ["arn:aws:iam::1:role/a", "arn:aws:iam::1:role/b"] });
    expect(accountOf({ ...blank, kind: "apikey", apiUrl: "https://api.x.com", readOnly: true }).scopes).toEqual(["read"]);
    expect(accountOf({ ...blank, kind: "password", username: "u" })).toEqual({ name: "x", kind: "password", username: "u", scopes: ["use"] });
  });

  it("needs each kind's secret, an AWS session token aside", () => {
    expect(missingSecret("aws", { access_key_id: "a" })).toEqual(["Secret access key"]);
    expect(missingSecret("aws", { access_key_id: "a", secret_access_key: "b" })).toEqual([]);
    expect(missingSecret("github", { private_key: "  " })).toEqual(["Private key (PEM)"]);
  });

  it("says how long a grant has left, how much of its time remains, and when an account was last used", () => {
    const now = Date.parse("2026-12-12T10:00:00Z");
    expect(timeLeft("2026-12-12T10:18:00Z", now)).toBe("18 min left");
    expect(timeLeft("2026-12-12T12:05:00Z", now)).toBe("2 h 5 min left");
    expect(timeLeft("2026-12-12T12:00:00Z", now)).toBe("2 h left");
    expect(timeLeft("2026-12-12T09:00:00Z", now)).toBe("0 min left");
    expect(leftPercent({ created: "2026-12-12T09:30:00Z", expires: "2026-12-12T10:30:00Z" }, now)).toBe(50);
    expect(leftPercent({ created: "2026-12-12T09:00:00Z", expires: "2026-12-12T09:30:00Z" }, now)).toBe(0);
    const grant = (account: string, uses: number, last_used?: string) => ({ id: account + uses, account, kind: "apikey" as const, scope: "full", minutes: 30, purpose: "p", session: "s", agent: "claude", created: "2026-12-12T08:00:00Z", expires: "2026-12-12T08:30:00Z", uses, last_used });
    expect(lastUse("openai", [])).toBe("Not used yet");
    expect(lastUse("openai", [grant("openai", 0)])).toBe("Not used yet");
    expect(lastUse("openai", [grant("openai", 3, "2026-12-11T08:10:00Z"), grant("openai", 1, "2026-12-12T08:20:00Z"), grant("aws", 9, "2026-12-12T09:59:00Z")]))
      .toBe(`Last used ${when("2026-12-12T08:20:00Z")} by Claude Code`);
  });

  it("says what still holds after withdrawal, per method", () => {
    const now = Date.parse("2026-12-12T10:00:00Z");
    const expires = "2026-12-12T10:30:00Z";
    expect(afterWithdrawal({ kind: "apikey", expires })).toContain("ends proxy access at once");
    expect(afterWithdrawal({ kind: "github", expires })).toContain("Catalyst can’t confirm GitHub did");
    expect(afterWithdrawal({ kind: "aws", expires })).toMatch(/keep working until .+, even if you revoke/);
    expect(afterWithdrawal({ kind: "password", expires })).toContain("change the password");
    // A login withdrawn still says to rotate the password; an AWS session revoked early still runs to its expiry.
    expect(endedNote({ kind: "password", expires, ended: "2026-12-12T09:50:00Z", end_reason: "revoked by you" }, now)).toContain("change it");
    expect(endedNote({ kind: "aws", expires, ended: "2026-12-12T09:50:00Z" }, now)).toMatch(/keep working until/);
    expect(endedNote({ kind: "aws", expires: "2026-12-12T09:55:00Z", ended: "2026-12-12T09:50:00Z" }, now)).toBeNull();
    expect(endedNote({ kind: "apikey", expires, ended: "2026-12-12T09:50:00Z" }, now)).toBeNull();
    // GitHub: what happened to the revocation, and when the token ends on its own if it was not revoked.
    const github = { kind: "github" as const, expires, ended: "2026-12-12T09:50:00Z", credential_expires: "2026-12-12T10:40:00Z" };
    expect(endedNote({ ...github, revocation: "confirmed" }, now)).toBe("GitHub revoked the token.");
    expect(endedNote({ ...github, revocation: "failed" }, now)).toBe(`GitHub didn't revoke the token. It stops working at ${clock("2026-12-12T10:40:00Z")}.`);
    expect(endedNote({ ...github, revocation: "unavailable" }, now)).toMatch(/^Catalyst restarted before it could revoke the token\. It stops working at /);
    expect(endedNote({ ...github, revocation: "requested" }, now)).toMatch(/^Catalyst asked GitHub to revoke the token and is waiting/);
    expect(endedNote({ ...github, revocation: "failed", credential_expires: "2026-12-12T09:00:00Z" }, now)).toBe("GitHub didn't revoke the token. It stops working within an hour of approval.");
    expect(endedNote({ kind: "github", expires, ended: "2026-12-12T09:50:00Z" }, now)).toContain("can't confirm GitHub did");
    expect(afterWithdrawal({ kind: "github", expires, credential_expires: "2026-12-12T10:40:00Z" })).toContain("this page says whether it did");
    expect(timeLimit({ kind: "github", minutes: 15, requested_minutes: 5 }).text).toContain("The agent asked for 5 min; this account gives at least 15.");
    expect(timeLimit({ kind: "apikey", minutes: 60, requested_minutes: 240 }).text).toContain("The agent asked for 240 min; this account allows at most 60.");
    expect(timeLimit({ kind: "apikey", minutes: 30, requested_minutes: 30 }).text).not.toContain("asked for");
    expect(timeLimit({ kind: "aws", minutes: 15 }).enforced).toBe(true);
    expect(timeLimit({ kind: "github", minutes: 15 }).enforced).toBe(false);
    expect(broaderThanTask({ kind: "github", scope: "contents:read", minutes: 5, repo: "a" })).toEqual(["Every repository the app can reach, not only a."]);
    expect(broaderThanTask({ kind: "apikey", scope: "read", minutes: 5, reveal: true })).toEqual(["The secret is shown to the agent, not only handed to the command."]);
  });

  it("names agents and access as the rest of the app does", () => {
    expect(agentLabel("claude")).toBe("Claude Code");
    expect(agentLabel("you")).toBe("You");
    expect(accessSummary({ kind: "apikey", scope: "read" })).toBe("Read-only use");
    expect(accessSummary({ kind: "github", scope: "contents:write", repos: ["a/b"] })).toBe("contents:write on a/b");
  });
});

describe("the Team Vault on the Vault page", () => {
  it("avoids Mac enrollment and storage instructions for a Windows preview", async () => {
    setup({ "vault status": { lines: [line(statusNow({ team: "connected" }))] } }, windowsStrings);
    const team = await screen.findByRole("region", { name: "Team Vault" });
    expect(team.textContent).toContain("Vault isn’t available on Windows.");
    expect(document.body.textContent).not.toMatch(/\bMac\b|macOS|Keychain|Touch ID|openbox vault team enroll/);
  });

  it("lists team accounts apart, without edit actions, and what waits for an approver", async () => {
    const doc = statusNow();
    doc.accounts = [
      ...doc.accounts,
      { name: "team.aws-dev", kind: "aws", scopes: ["arn:aws:iam::123456789012:role/dev"], team: { id: "a3", sensitive: true } },
    ];
    doc.approvals = [
      ...doc.approvals,
      { id: "t1", what: "Codex session 12ab wants team.aws-dev. Why: deploy", created: doc.approvals[0]!.created, expires: doc.approvals[0]!.expires,
        state: "awaiting_approver", team_grant: "g1" },
    ];
    doc.team = "connected";
    expect(isVaultStatus(doc)).toBe(true);
    setup({ "vault status": { lines: [line(doc)] } });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    expect(team.textContent).toContain("team.aws-dev");
    expect(team.textContent).toContain("Needs approval");
    expect(team.textContent).toContain("Waiting for approval from your organization");
    expect(within(team).queryByRole("button", { name: /More for/ })).toBeNull();
    expect(screen.getByRole("region", { name: "Personal accounts" }).textContent).not.toContain("team.aws-dev");
  });

  it("says how to enrol when there are no team accounts, and why it is unreachable", async () => {
    setup({ "vault status": [{ lines: [line(statusNow({ team: "connected" }))] }] });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    expect(team.textContent).toContain("openbox vault team enroll");
  });

  it("marks your own accounts Personal and the Team Vault as Team", async () => {
    setup({ "vault status": { lines: [line(statusNow({ team: "connected" }))] } });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    expect(within(team).getByText("Team")).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Personal accounts" })).getByText("Personal")).toBeTruthy();
  });

  it("shows Just Me no plan badge on its own accounts", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    const accounts = await screen.findByRole("region", { name: "Personal accounts" });
    expect(within(accounts).queryByText("Personal")).toBeNull();
  });

  it("says when a self-hosted organization's plan does not include the Team Vault, and sends it to its administrator", async () => {
    const doc = statusNow({ team: "needs_plan" });
    expect(isVaultStatus(doc)).toBe(true);
    setup({ "vault status": { lines: [line(doc)] } });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    const note = within(team).getByRole("region", { name: "The Team Vault needs the Team plan" });
    expect(note.textContent).toContain("Your own accounts above stay free");
    expect(note.textContent).toContain("Ask your administrator to turn on the Team plan.");
    expect(within(note).queryByRole("button", { name: "See plans" })).toBeNull();
    expect(team.textContent).not.toContain("Unreachable");
    expect(team.textContent).not.toContain("openbox vault team enroll");
  });

  it("opens the plans the CLI names for a hosted organization", async () => {
    const upgradeUrl = "https://platform.openbox.ai/billing";
    const doc = statusNow({ team: "needs_plan", upgrade_url: upgradeUrl });
    expect(isVaultStatus(doc)).toBe(true);
    const { platform } = setup({ "vault status": { lines: [line(doc)] } });
    const note = await screen.findByRole("region", { name: "The Team Vault needs the Team plan" });
    expect(note.textContent).toContain("An administrator can upgrade the organization’s plan.");
    fireEvent.click(within(note).getByRole("button", { name: "See plans" }));
    expect(platform.openUrl).toHaveBeenCalledWith(upgradeUrl);
  });

  it("shows nothing of the Team Vault when the lane has none", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    await screen.findByRole("region", { name: "Personal accounts" });
    expect(screen.queryByRole("region", { name: "Team Vault" })).toBeNull();
  });
});

describe("the team suggestion on the Vault", () => {
  const TITLE = "Need access to a team account?";
  const quiet = () => statusNow({ approvals: [] });

  it("asks about team accounts on a Personal overview with nothing waiting, and calls nothing more", async () => {
    localStorage.clear();
    const cli = setup({ "vault status": { lines: [line(quiet())] } }, macosStrings, true);
    const card = await screen.findByRole("region", { name: TITLE });
    expect(card.textContent).toContain("an administrator approves sensitive requests.");
    expect(cli.argsOf().every((a) => a === "vault status")).toBe(true);
  });

  it("is never shown while a grant request waits", async () => {
    localStorage.clear();
    setup({ "vault status": { lines: [line(statusNow())] } }, macosStrings, true);
    await screen.findByRole("region", { name: "Requests waiting" });
    expect(screen.queryByRole("region", { name: TITLE })).toBeNull();
  });

  it("is not shown where the Team Vault already has a state", async () => {
    localStorage.clear();
    setup({ "vault status": { lines: [line({ ...quiet(), team: "needs_plan" })] } }, macosStrings, true);
    await screen.findByRole("region", { name: "Personal accounts" });
    expect(screen.queryByRole("region", { name: TITLE })).toBeNull();
  });
});
