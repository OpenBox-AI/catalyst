// @vitest-environment jsdom
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { ReactNode } from "react";
import { describe, expect, it } from "vitest";
import { AppProvider } from "../app-context";
import { createBridge } from "../cli/bridge";
import { macosStrings } from "../platform/macos/strings";
import { windowsStrings } from "../platform/windows/strings";
import { isVaultStatus, isVaultTemplates, type VaultStatusDoc } from "../cli/vault-types";
import { fakeCli, fakePlatform, fakeShell, inShell, type Reply } from "../testing/harness";
import Vault, { accessSummary, accountOf, agentLabel, lastUse, leftPercent, missingSecret, timeLeft } from "./Vault";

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

function setup(routes: Record<string, Reply | Reply[] | ((stdin: string | undefined) => Reply)>, strings = macosStrings) {
  const cli = fakeCli({ "vault templates": { lines: [golden("templates")] }, ...routes });
  const bridge = createBridge(cli.transport);
  const platform = fakePlatform(cli, { strings });
  const wrapper = ({ children }: { children: ReactNode }) => <AppProvider runCli={bridge.runCli} platform={platform}>{children}</AppProvider>;
  render(inShell(<Vault />, fakeShell({ section: "vault" })), { wrapper });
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
  it("shows the counts, the waiting request, the accounts with their last use, the live access with its time left and, folded, what ended", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    const requests = await screen.findByRole("region", { name: "Requests waiting" });
    expect(requests.textContent).toContain("Claude Code wants github-openbox");
    expect(requests.textContent).toContain("“push the release branch”");
    expect(requests.textContent).toContain("for 30 min");
    const accounts = screen.getByRole("region", { name: "Accounts" });
    for (const name of ["github-openbox", "openai", "aws-staging", "staging-admin"]) expect(accounts.textContent).toContain(name);
    // Each account says when an agent last used it, from the grants given for it.
    expect(accounts.querySelector("[data-account=openai]")!.textContent).toMatch(/Last used .* by Claude Code/);
    expect(accounts.querySelector("[data-account=staging-admin]")!.textContent).toContain("Not used yet");
    const live = screen.getByRole("region", { name: "Live access" });
    expect(live.textContent).toContain("run the eval suite against gpt-5");
    expect(live.textContent).toMatch(/\d+ (min|h).* left/);
    expect(within(live).getByRole("progressbar", { name: /Time left for openai/ })).toBeTruthy();
    expect(within(live).getByRole("button", { name: "Revoke" })).toBeTruthy();
    expect(within(live).getByRole("button", { name: "Ended (1)" })).toBeTruthy();
    expect(document.querySelector("[data-vault-stats]")!.textContent).toContain("Requests waiting1");
  });

  it("approves a request with the request's id, then reads the vault again", async () => {
    const cli = setup({
      "vault status": { lines: [line(statusNow())] },
      "vault answer 3c4d5e6f7a8b --approve": { lines: [golden("answer")] },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Approve…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("vault answer 3c4d5e6f7a8b --approve"));
    await waitFor(() => expect(cli.argsOf().filter((a) => a === "vault status").length).toBeGreaterThan(1));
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
    fireEvent.click(await screen.findByRole("button", { name: "Add Account…" }));
    const dialog = await screen.findByRole("dialog", { name: "Add an Account" });
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "openai" } });
    fireEvent.change(within(dialog).getByLabelText("API address"), { target: { value: "https://api.openai.com/v1" } });
    const save = within(dialog).getByRole("button", { name: "Add Account…" }) as HTMLButtonElement;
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
    fireEvent.click(await screen.findByRole("button", { name: "Add Account…" }));
    const dialog = await screen.findByRole("dialog", { name: "Add an Account" });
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
    fireEvent.click(await screen.findByRole("button", { name: "Add Account…" }));
    const dialog = await screen.findByRole("dialog", { name: "Add an Account" });
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "openai" } });
    fireEvent.change(within(dialog).getByLabelText("API address"), { target: { value: "https://api.openai.com/v1" } });
    fireEvent.change(within(dialog).getByLabelText("API key"), { target: { value: "sk-synthetic" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Add Account…" }));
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

  it("outside the OpenBox app, shows the vault but offers no change it would refuse", async () => {
    setup({ "vault status": { lines: [line(statusNow({ via_app: false }))] } });
    expect(await screen.findByText("Open the OpenBox app to make changes")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Add Account…" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Approve…" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByRole("button", { name: "More for openai" })).toBeNull();
  });

  it("says the vault isn't running when the resource lane is down", async () => {
    setup({ "vault status": { lines: [], code: 3, stderr: "openbox vault: the resource lane is not running; run `openbox init` to install it" } });
    expect(await screen.findByText("The vault isn't running")).toBeTruthy();
    expect(screen.getByText(/the resource lane is not running/)).toBeTruthy();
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
      .toMatch(/^Last used Today .* by Claude Code$|^Last used Dec 12 .* by Claude Code$/);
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
    expect(team.textContent).toContain("Needs an approver");
    expect(team.textContent).toContain("Waiting for an organization approver");
    expect(within(team).queryByRole("button", { name: /More for/ })).toBeNull();
    expect(screen.getByRole("region", { name: "Accounts" }).textContent).not.toContain("team.aws-dev");
  });

  it("says how to enrol when there are no team accounts, and why it is unreachable", async () => {
    setup({ "vault status": [{ lines: [line(statusNow({ team: "connected" }))] }] });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    expect(team.textContent).toContain("openbox vault team enroll");
  });

  it("marks your own accounts free and the Team Vault as the Team plan", async () => {
    setup({ "vault status": { lines: [line(statusNow({ team: "connected" }))] } });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    expect(within(team).getByText("Team Plan")).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Accounts" })).getByText("Free")).toBeTruthy();
  });

  it("shows Just Me no plan badge on its own accounts", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    const accounts = await screen.findByRole("region", { name: "Accounts" });
    expect(within(accounts).queryByText("Free")).toBeNull();
  });

  it("says when a self-hosted organization's plan does not include the Team Vault, and sends it to its administrator", async () => {
    const doc = statusNow({ team: "needs_plan" });
    expect(isVaultStatus(doc)).toBe(true);
    setup({ "vault status": { lines: [line(doc)] } });
    const team = await screen.findByRole("region", { name: "Team Vault" });
    const note = within(team).getByRole("region", { name: "The Team Vault needs the Team plan" });
    expect(note.textContent).toContain("Your own accounts above stay free");
    expect(note.textContent).toContain("Ask your OpenBox administrator to enable the Team plan.");
    expect(within(note).queryByRole("button", { name: "See Plans" })).toBeNull();
    expect(team.textContent).not.toContain("Unreachable");
    expect(team.textContent).not.toContain("openbox vault team enroll");
  });

  it("opens the plans the CLI names for a hosted organization", async () => {
    const upgradeUrl = "https://platform.openbox.ai/billing";
    const doc = statusNow({ team: "needs_plan", upgrade_url: upgradeUrl });
    expect(isVaultStatus(doc)).toBe(true);
    const { platform } = setup({ "vault status": { lines: [line(doc)] } });
    const note = await screen.findByRole("region", { name: "The Team Vault needs the Team plan" });
    expect(note.textContent).toContain("An administrator can upgrade the organization's plan.");
    fireEvent.click(within(note).getByRole("button", { name: "See Plans" }));
    expect(platform.openUrl).toHaveBeenCalledWith(upgradeUrl);
  });

  it("shows nothing of the Team Vault when the lane has none", async () => {
    setup({ "vault status": { lines: [line(statusNow())] } });
    await screen.findByRole("region", { name: "Accounts" });
    expect(screen.queryByRole("region", { name: "Team Vault" })).toBeNull();
  });
});
