// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { MenuHubContext, createMenuHub } from "../ui/menu";
import { STATUS, doc, fail, fakeCli, fakePlatform, fakeShell, inShell, mismatch, renderWith, sessionList } from "../testing/harness";
import { NOT_NOW_KEY } from "../rules/probation";
import Rules from "./Rules";

const rule = (o: Record<string, unknown>) => ({
  rule_uid: "u",
  rule_revision_uid: "r",
  status_revision_uid: "s",
  scope_type: "org",
  scope_ref: "acme",
  label: "l",
  status: "active",
  instruction: "",
  trigger: null,
  check: null,
  check_kind: "",
  on_violation: "block",
  on_timeout: "allow",
  reason_policy: "",
  owner: "",
  reference: "",
  ...o,
});
// Every session (`--all`), so a repository worked in long ago is still offered.
const sessions = sessionList([{ session_id: "s", session_ref: `sref1_${"c".repeat(64)}`, tool: "codex", project_root: "/r/api", updated_at: "x", goal: { authority: "accepted", text: "", status: "active", revision: 0 }, active_constraints: 0, pending_extraction: false, pending_question: false }]);
/** A repository whose commit hooks are not set up yet, so its Commit Stamping card reads no agent's identity. */
const hooks = (repo: string) => ({
  [`git-hooks status --repo ${repo}`]: { lines: [doc({ repository: repo, hooks_dir: `${repo}/.git/hooks`, ready: false, can_install: true, hooks: ["prepare-commit-msg", "post-commit"].map((name) => ({ name, state: "missing", detail: "Not installed." })) })] },
});
const localDoc = (rules: unknown[], repo = "/r/api") => doc({ mode: "standalone", repo, agent_id: "", files: [], rules, suppressions: [] });
const repoRule = { ...rule({ rule_uid: "r1", label: "don-t-change-example-backend", scope_type: "repo", instruction: "Don't change example-backend", method: "exact" }), source_file: ".openbox/constraints.yaml", authority: "repo" };
const myRule = { ...rule({ rule_uid: "p1", label: "ask-before-deleting-files", scope_type: "personal", instruction: "Ask before deleting files", method: "judged" }), source_file: "~/.openbox/rules.yaml", authority: "personal" };
const standalone = (rules: unknown[] | unknown[][], extra: Record<string, unknown> = {}) => fakeCli({
  status: { lines: [doc(STATUS)] },
  "session list --all": sessions,
  "rules show --local --repo /r/api": Array.isArray(rules[0]) ? (rules as unknown[][]).map((r) => ({ lines: [localDoc(r)] })) : { lines: [localDoc(rules)] },
  "lms status": { lines: [doc({ compilation: { provider: "codex", model: "configured-model", effort: "medium" } })] },
  ...hooks("/r/api"),
  ...extra,
} as Parameters<typeof fakeCli>[0]);
const row = (text: string) => screen.getByText(text).closest('[data-slot="setting-row"]') as HTMLElement;
/** A rule's own button: its words, which keyboard users press and Delete removes from. */
const ruleButton = (text: string) => screen.getByRole("button", { name: text });
const card = (title: string) => screen.getByRole("heading", { name: title }).closest('[data-slot="card"]') as HTMLElement;
const press = (el: HTMLElement) => fireEvent.pointerDown(el, { button: 0, ctrlKey: false, pointerType: "mouse" });

describe("Rules", () => {
  it("shows org rules read-only for a team tool", async () => {
    const team = { ...STATUS, mode: "team" };
    const cli = fakeCli({
      status: { lines: [doc(team)] },
      "session list --all": sessions,
      ...hooks("/r/api"),
      "rules show --provider claude-code --repo /r/api": {
        lines: [doc({ provider: "claude-code", repo: "", agent_id: "a", fetched_at: "x", generation: 1, rules: [rule({ rule_uid: "o1", instruction: "No production credentials", method: "exact", explanation: "Blocks reading prod.env." })], suppressions: [] })],
      },
    });
    renderWith(<Rules />, cli);
    await screen.findByText("No production credentials");
    const org = row("No production credentials");
    expect(within(org).getByText(/Organization · Active · Clear rule/)).toBeTruthy();
    expect(within(org).getByText("Blocks reading prod.env.")).toBeTruthy();
    expect(within(org).queryByRole("button", { name: "Rule actions" })).toBeNull();
    expect(within(org).queryByRole("switch")).toBeNull();
    expect(org.getAttribute("role")).toBeNull();
    expect(screen.getByRole("heading", { name: "Organization" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add rule" })).toBeNull();
  });

  it("has the section's title, the repository, search, Recheck all and Add rule in the toolbar, and no subtitle", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    const toolbar = screen.getByRole("banner");
    expect(within(toolbar).getByRole("heading", { name: "Rules" })).toBeTruthy();
    expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    expect(within(toolbar).getByRole("combobox", { name: "Project" }).textContent).toBe("api");
    expect(within(toolbar).getByRole("searchbox", { name: "Search" })).toBeTruthy();
    expect(within(toolbar).getByRole("button", { name: "Recheck all" })).toBeTruthy();
    expect(within(toolbar).getByRole("button", { name: "Add rule" })).toBeTruthy();
  });

  it("lists this repository's rules and the developer's own under Your rules, each with where it applies, its state and how it is checked", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => undefined);
    renderWith(<Rules />, standalone([
      repoRule,
      { ...rule({ rule_uid: "", label: "keep-handlers-small", scope_type: "repo", instruction: "Keep handlers small", method: "uncompiled" }), source_file: ".openbox/constraints.yaml", authority: "repo" },
      { ...rule({ rule_uid: "", label: "no-todo-comments", scope_type: "repo", instruction: "No TODO comments", method: "uncompiled" }), source_file: ".openbox/constraints.yaml", authority: "repo" },
      myRule,
    ]));
    await screen.findByText("Don't change example-backend");
    expect(within(card("Your rules")).getByText("Ask before deleting files")).toBeTruthy();
    expect(within(row("Don't change example-backend")).getByText("api · Active · Clear rule")).toBeTruthy();
    expect(within(row("Ask before deleting files")).getByText("All projects · Active · Needs judgment")).toBeTruthy();
    // Rules not checked yet have no rule_uid; each is still listed once.
    // A rule with no check yet is never shown as enforcing.
    expect(within(row("Keep handlers small")).getByText("api · Draft · not checked yet")).toBeTruthy();
    expect(within(row("Keep handlers small")).queryByText(/Enforcing/)).toBeNull();
    expect(screen.getAllByText("No TODO comments")).toHaveLength(1);
    expect(errors.mock.calls.some((c) => c.join(" ").includes("same key"))).toBe(false);
    errors.mockRestore();
    expect(screen.getByText("Don't change example-backend").closest("[data-user-content]")).not.toBeNull();
    expect(screen.queryByText(/No team rules/)).toBeNull();
    expect(screen.queryByText(/Commit both rule files together/)).toBeNull();
  });

  it("marks an AI-judged workflow rule as a workflow reminder, and only that rule", async () => {
    const judged = (label: string, instruction: string, cls: string) => ({ ...rule({ rule_uid: label, label, scope_type: "repo", instruction, method: "judged" }), source_file: ".openbox/constraints.yaml", authority: "repo", class: cls });
    renderWith(<Rules />, standalone([
      { ...repoRule, class: "workflow" },
      judged("plan", "Plan before coding", "workflow"),
      { ...judged("pr", "Open a pull request for every change", "action"), mode: "reminder" },
      judged("tests", "Write tests first", "not classified yet"),
      { ...myRule, class: "unclear" },
    ]));
    await screen.findByText("Plan before coding");
    expect(within(row("Plan before coding")).getByText("api · Active · Needs judgment")).toBeTruthy();
    expect(within(row("Plan before coding")).getByText("Reminder")).toBeTruthy();
    expect(within(row("Open a pull request for every change")).getByText("Reminder")).toBeTruthy();
    // An exact check is checked against each action whatever its class.
    expect(screen.getAllByText("Reminder", { exact: true })).toHaveLength(2);
  });

  it("shows on each row what happens when the rule is broken, and opens Edit rule on it", async () => {
    const mine = (label: string, instruction: string, o: Record<string, unknown>) => ({ ...rule({ rule_uid: label, label, scope_type: "repo", instruction, method: "judged", ...o }), source_file: ".openbox/constraints.yaml", authority: "repo" });
    renderWith(<Rules />, standalone([
      mine("warns", "Store money as integer cents", { on_violation: "warn" }),
      mine("asks", "Ask before deleting files", { on_violation: "acknowledge" }),
      mine("blocks", "Never commit .env files", { on_violation: "block", method: "exact" }),
      mine("admin", "Migrations need review", { on_violation: "approve" }),
      // No action reported: an exact check blocks, any other asks.
      mine("default-exact", "Never touch vendor", { on_violation: "", method: "exact" }),
      mine("default-judged", "Keep handlers small", { on_violation: "" }),
    ]));
    await screen.findByText("Store money as integer cents");
    expect(within(row("Store money as integer cents")).getByText("Warn")).toBeTruthy();
    expect(within(row("Ask before deleting files")).getByText("Ask")).toBeTruthy();
    expect(within(row("Never commit .env files")).getByText("Block")).toBeTruthy();
    expect(within(row("Migrations need review")).getByText("Ask")).toBeTruthy();
    expect(within(row("Never touch vendor")).getByText("Block")).toBeTruthy();
    expect(within(row("Keep handlers small")).getByText("Ask")).toBeTruthy();
    fireEvent.click(row("Store money as integer cents"));
    const dialog = await screen.findByRole("dialog", { name: "Edit rule" });
    expect(within(dialog).getByRole("radio", { name: "Warn" }).getAttribute("aria-checked")).toBe("true");
    // The rule needs judgement, so Edit rule does not offer Block at all, and says why.
    expect(within(dialog).queryByRole("radio", { name: "Block" })).toBeNull();
    expect(within(dialog).getByText(/we could get it wrong, so it can’t block on its own/)).toBeTruthy();
  });

  it("retains transfer scope and the original Ask choice when editing", async () => {
    const selector = { version: 2, server: "bank", operation: "transfer_funds", review_above_pence: 100000 };
    const cli = standalone([{ ...repoRule, trigger: { selector }, on_violation: "acknowledge",
      on_violation_written: "acknowledge", failure_behavior: "Hold for review" }], {
      "rules compile --repo /r/api": { lines: [doc({ method: "exact", check: { engine: "cel" } })] },
      "rules set --repo /r/api --dry-run": { lines: [doc({ file: "rules.yaml", rule_file: "rules: []", status: "probation",
        failure_behavior: "Record only", on_violation: "acknowledge" })] },
    });
    renderWith(<Rules />, cli);
    await screen.findByText("bank / transfer_funds");
    fireEvent.click(row("Don't change example-backend"));
    const editor = within(await screen.findByRole("dialog", { name: "Edit rule" }));
    expect(editor.getByRole("radio", { name: "Ask" }).getAttribute("aria-checked")).toBe("true");
    expect(editor.getByText(/Hold for review/)).toBeTruthy();
    expect(editor.getByLabelText<HTMLInputElement>("Ask me for payments over (£)").value).toBe("1000");
    fireEvent.click(editor.getByRole("button", { name: "Edit rule" }));
    await editor.findByRole("button", { name: "Confirm" });
    expect(editor.getByText(/Record only/)).toBeTruthy();
    expect(editor.getByText("probation")).toBeTruthy();
    const input = JSON.parse(cli.calls.find(c => c.args[1] === "set")?.stdin ?? "{}");
    expect(input.scope.selector).toEqual(selector);
    expect(input.on_violation).toBeUndefined();
  });

  it("asks about using a saved rule across the team, showing the rule, and calls nothing for it", async () => {
    localStorage.clear();
    const cli = standalone([repoRule], {
      "rules compile --repo /r/api": { lines: [doc({ method: "exact", check: { engine: "cel" } })] },
      "rules set --repo /r/api --dry-run": { lines: [doc({ file: "rules.yaml", rule_file: "rules: []", status: "active" })] },
      "rules set --repo /r/api": { lines: [doc({ file: "rules.yaml", rule_file: "rules: []", status: "active" })] },
    });
    renderWith(inShell(<Rules />, fakeShell({ section: "rules", teamSuggestions: true })), cli);
    fireEvent.click(await screen.findByText("Don't change example-backend"));
    const editor = within(await screen.findByRole("dialog", { name: "Edit rule" }));
    fireEvent.click(editor.getByRole("button", { name: "Edit rule" }));
    fireEvent.click(await editor.findByRole("button", { name: "Confirm" }));
    const card = await screen.findByRole("region", { name: "Use the same rule across your team?" });
    expect(card.textContent).toContain("Don't change example-backend");
    expect(card.textContent).toContain("An administrator can apply the same rules to chosen projects.");
    const before = cli.calls.length;
    // Explore team rules only opens the comparison (its own screen's tests cover it): nothing runs.
    fireEvent.click(within(card).getByRole("button", { name: "Explore team rules" }));
    expect(cli.calls.length).toBe(before);
  });

  it("shows no action for rules that are not ready", async () => {
    const unchecked = (label: string, instruction: string, o: Record<string, unknown>) => ({ ...rule({ rule_uid: "", label, scope_type: "repo", instruction, method: "uncompiled", on_violation: "acknowledge", ...o }), source_file: ".openbox/constraints.yaml", authority: "repo" });
    renderWith(<Rules />, standalone([
      unchecked("bare", "Keep handlers small", { on_violation_written: "" }),
      unchecked("written", "Start from the desktop branch", { on_violation: "warn", on_violation_written: "warn" }),
      // An older CLI does not say what the file says: the action in force is shown.
      unchecked("older", "No TODO comments", {}),
    ]));
    await screen.findByText("Keep handlers small");
    expect(within(row("Keep handlers small")).getByText("api · Draft · not checked yet")).toBeTruthy();
    expect(within(row("Keep handlers small")).queryByText("Warn")).toBeNull();
    expect(within(row("Start from the desktop branch")).queryByText("Warn")).toBeNull();
    expect(within(row("No TODO comments")).queryByText("Warn")).toBeNull();
  });

  it("distinguishes the effective action from the saved choice for merged rules", async () => {
    const note = "Your personal rule with the same id makes this Block.";
    renderWith(<Rules />, standalone([{ ...repoRule, on_violation: "block", on_violation_written: "warn", note }]));
    await screen.findByText("Don't change example-backend");
    expect(within(row("Don't change example-backend")).getByText("Block")).toBeTruthy();
    fireEvent.click(row("Don't change example-backend"));
    const dialog = await screen.findByRole("dialog", { name: "Edit rule" });
    expect(within(dialog).getByRole("radio", { name: "Warn" }).getAttribute("aria-checked")).toBe("true");
    expect(within(dialog).getByText(note)).toBeTruthy();
  });

  it("opens Edit rule on a rule whose file does not set its action, writing nothing for it unless chosen", async () => {
    const cli = standalone([{ ...repoRule, on_violation: "block", on_violation_written: "" }], {
      "rules compile --repo /r/api": { lines: [doc({ method: "judged", explanation: "Asks you.", check: { engine: "judge" }, examples: [] })] },
      "rules set --repo /r/api --dry-run": { lines: [doc({ id: "don-t-change-example-backend", file: "/r/api/.openbox/constraints.yaml", rule_file: "rules: []" })] },
    });
    renderWith(<Rules />, cli);
    await screen.findByText("Don't change example-backend");
    fireEvent.click(row("Don't change example-backend"));
    const dialog = await screen.findByRole("dialog", { name: "Edit rule" });
    expect(within(dialog).getByRole("radio", { name: "Block" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(within(dialog).getByRole("button", { name: "Edit rule" }));
    await within(dialog).findByText("Needs judgment");
    expect(within(dialog).getByRole("radio", { name: "Ask" }).getAttribute("aria-checked")).toBe("true");
    await waitFor(() => expect(cli.argsOf()).toContain("rules set --repo /r/api --dry-run"));
    expect("on_violation" in JSON.parse(cli.calls.at(-1)?.stdin ?? "{}")).toBe(false);
  });

  it("shows an organization rule's action on its read-only row", async () => {
    const cli = fakeCli({
      status: { lines: [doc({ ...STATUS, mode: "team" })] },
      "session list --all": sessions,
      ...hooks("/r/api"),
      "rules show --provider claude-code --repo /r/api": {
        lines: [doc({ provider: "claude-code", repo: "", agent_id: "a", fetched_at: "x", generation: 1, rules: [rule({ rule_uid: "o1", instruction: "No production credentials", on_violation: "approve" })], suppressions: [] })],
      },
    });
    renderWith(<Rules />, cli);
    await screen.findByText("No production credentials");
    expect(within(row("No production credentials")).getByText("Ask")).toBeTruthy();
  });

  it("opens Edit rule from a row, by a click or Return", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    fireEvent.click(row("Don't change example-backend"));
    const dialog = await screen.findByRole("dialog", { name: "Edit rule" });
    expect((within(dialog).getByLabelText("What should your agents never do?") as HTMLTextAreaElement).value).toBe("Don't change example-backend");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // No button inside the row's button: the rule's words are the button, and the row is not one.
    expect(row("Don't change example-backend").getAttribute("role")).toBeNull();
    fireEvent.click(ruleButton("Don't change example-backend"));
    expect(await screen.findByRole("dialog", { name: "Edit rule" })).toBeTruthy();
  });

  it("opens the Edit rule a rule's activity asks for, once the repository's rules are read", async () => {
    const hub = createMenuHub(() => undefined);
    // Sent before Rules is shown, as the window does when it opens Rules for a rule.
    hub.dispatch("edit-rule:ask-before-deleting-files");
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([repoRule, myRule]));
    const dialog = await screen.findByRole("dialog", { name: "Edit rule" });
    expect((within(dialog).getByLabelText("What should your agents never do?") as HTMLTextAreaElement).value).toBe("Ask before deleting files");
  });

  it("opens nothing for a rule the repository shown does not have", async () => {
    const hub = createMenuHub(() => undefined);
    hub.dispatch("edit-rule:somewhere-else");
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("holds Recheck, Delete and the On switch on each row, and no Activate rule outside probation", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    const r = within(row("Don't change example-backend"));
    expect(r.getAllByRole("button").map((b) => b.textContent)).toEqual(["Don't change example-backend", "Recheck", "Delete"]);
    expect(r.getByRole("switch", { name: "On" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(r.getByRole("button", { name: "Recheck" }));
    expect(await screen.findByRole("dialog", { name: "Recheck rule" })).toBeTruthy();
  });

  it("turns a rule off and back on through the CLI, keeping where it applies", async () => {
    const off = { ...repoRule, status: "disabled" };
    const cli = standalone([[repoRule], [off], [repoRule]], { "rules set --repo /r/api": { lines: [doc({ id: repoRule.label, file: "/r/api/.openbox/constraints.yaml", lock_file: "" })] } });
    renderWith(<Rules />, cli);
    await screen.findByText("Don't change example-backend");
    fireEvent.click(within(row("Don't change example-backend")).getByRole("switch", { name: "On" }));
    await waitFor(() => expect(within(row("Don't change example-backend")).getByText("api · Off")).toBeTruthy());
    const sets = () => cli.calls.filter((c) => c.args.join(" ") === "rules set --repo /r/api").map((c) => JSON.parse(c.stdin ?? "{}"));
    expect(sets()[0]).toEqual({ id: repoRule.label, text: "Don't change example-backend", status: "disabled", scope: { paths: ["**"] } });
    fireEvent.click(within(row("Don't change example-backend")).getByRole("switch", { name: "On" }));
    // A rule that blocks comes back in probation rather than skipping it.
    await waitFor(() => expect(sets()[1]).toMatchObject({ status: "probation" }));
  });

  it("says a repository has no rules, and starts one from an example in Add rule", async () => {
    renderWith(<Rules />, standalone([]));
    const start = await screen.findByRole("region", { name: "Your rules" });
    expect(await within(start).findByText("No rules for this project yet.")).toBeTruthy();
    expect(within(start).getAllByRole("button").map((b) => b.textContent)).toEqual(["Never change config.json", "Never commit .env files", "Don’t add features I didn’t ask for"]);
    fireEvent.click(within(start).getByRole("button", { name: "Never commit .env files" }));
    const form = await screen.findByRole("form", { name: "Add rule" });
    expect(within(form).getByRole<HTMLInputElement>("textbox", { name: "Rule" }).value).toBe("Never commit .env files");
  });

  it("says what to do when the rule model can't be read, never the raw CLI error, and why Recheck all is off", async () => {
    renderWith(<Rules />, standalone([repoRule], { "lms status": fail("failed", "visual fixture has no route for lms status") }));
    const alert = await screen.findByText("Catalyst can’t check rules right now");
    expect(alert.closest('[role="alert"]')?.textContent).toContain("Start the local model in Settings › Resources, then choose Recheck all.");
    expect(screen.queryByText(/no route for lms status/)).toBeNull();
    const recheck = screen.getByRole("button", { name: "Recheck all" }) as HTMLButtonElement;
    expect(recheck.disabled).toBe(true);
    expect(recheck.parentElement?.getAttribute("tabindex")).toBe("0");
  });

  it("says in the Add rule form what each response does when the rule matches", async () => {
    renderWith(<Rules />, standalone([]));
    fireEvent.click(await screen.findByRole("button", { name: "Add rule" }));
    const form = within(await screen.findByRole("form", { name: "Add rule" }));
    expect(form.getByText("Warn: the agent is told and carries on. Ask: the action waits for you. Block: the action is stopped. Warn and Ask rules apply from the moment you save them.")).toBeTruthy();
  });

  it("keeps the rule model note under Details, with Change model", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findAllByText("Don't change example-backend");
    expect(screen.queryByText(/turns new rules into checks/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Details" }));
    expect(screen.getByText(/turns new rules into checks/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Change model" })).toBeTruthy();
  });

  it("adds a rule from the toolbar and from File → New Rule", async () => {
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([]));
    fireEvent.click(await screen.findByRole("button", { name: "Add rule" }));
    const form = within(await screen.findByRole("form", { name: "Add rule" }));
    expect(form.getByRole("textbox", { name: "Rule" }).getAttribute("placeholder")).toBe("Ask me before changing the database structure.");
    expect(form.getAllByRole("radio").map((r) => r.textContent)).toEqual(["All projects", "This project", "Warn", "Ask", "Block"]);
    expect(form.getByRole("radio", { name: "All projects" }).getAttribute("aria-checked")).toBe("true");
    expect(form.getByRole("radio", { name: "Ask" }).getAttribute("aria-checked")).toBe("true");
    expect((form.getByRole("button", { name: "Save rule" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(form.getByRole("radio", { name: "Block" }));
    expect(form.getByText("Warn: the agent is told and carries on. Ask: the action waits for you. Block: the action is stopped. Block rules start in testing: Catalyst records what they would stop until you activate them.")).toBeTruthy();
    fireEvent.click(form.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("form")).toBeNull());
    act(() => hub.dispatch("new-rule"));
    expect(await screen.findByRole("form", { name: "Add rule" })).toBeTruthy();
  });

  it("starts a blank Add rule on File → New Rule while a rule is open, so saving cannot duplicate it", async () => {
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    fireEvent.click(row("Don't change example-backend"));
    await screen.findByRole("dialog", { name: "Edit rule" });
    act(() => hub.dispatch("new-rule"));
    const form = await screen.findByRole("form", { name: "Add rule" });
    expect(within(form).getByRole<HTMLInputElement>("textbox", { name: "Rule" }).value).toBe("");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("starts a first rule from an example before any project: choose the folder, then Add Rule opens on the example", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": sessionList([]), "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] }, "rules show --local --repo /r/new": { lines: [localDoc([], "/r/new")] }, ...hooks("/r/new") });
    renderWith(<Rules />, cli, fakePlatform(cli, { chooseFolder: vi.fn(async () => "/r/new") }));
    fireEvent.click(await screen.findByRole("button", { name: "Never commit .env files" }));
    const form = await screen.findByRole("form", { name: "Add rule" });
    expect(within(form).getByDisplayValue("Never commit .env files")).toBeTruthy();
  });

  it("ignores File → New Rule where no rule can be added, and does not open one later", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": sessionList([]), "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] }, "rules show --local --repo /r/new": { lines: [localDoc([], "/r/new")] }, ...hooks("/r/new") });
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, cli, fakePlatform(cli, { chooseFolder: vi.fn(async () => "/r/new") }));
    await screen.findByRole("button", { name: "Add project…" });
    act(() => hub.dispatch("new-rule"));
    fireEvent.click(screen.getByRole("button", { name: "Add project…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules show --local --repo /r/new"));
    await screen.findByText("Link commits to chats");
    expect(screen.queryByRole("form")).toBeNull();
  });

  it("finds rules as you search", async () => {
    renderWith(<Rules />, standalone([repoRule, myRule]));
    await screen.findByText("Don't change example-backend");
    fireEvent.change(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "deleting" } });
    await waitFor(() => expect(screen.queryByText("Don't change example-backend")).toBeNull());
    expect(screen.getByText("Ask before deleting files")).toBeTruthy();
    expect(screen.queryByText("No matching rules.")).toBeNull();
    fireEvent.change(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "nothing like it" } });
    expect(await within(card("Your rules")).findByText("No matching rules.")).toBeTruthy();
  });

  it("shows Commit Stamping for the chosen repository", async () => {
    const cli = standalone([repoRule]);
    renderWith(<Rules />, cli);
    expect(await within(await screen.findByRole("region", { name: "Link commits to chats" })).findByRole("button", { name: "Set up" })).toBeTruthy();
    expect(cli.argsOf()).toContain("git-hooks status --repo /r/api");
  });

  describe("the Add rule form", () => {
    const saved = { lines: [doc({ id: "ask-before-migrations", file: "~/.openbox/rules.yaml", lock_file: "", status: "active" })] };
    const typeRule = async (text: string) => {
      fireEvent.click(await screen.findByRole("button", { name: "Add rule" }));
      const form = within(await screen.findByRole("form", { name: "Add rule" }));
      fireEvent.change(form.getByRole("textbox", { name: "Rule" }), { target: { value: text } });
      return form;
    };

    it("checks the rule, then saves exactly that check to the developer's own file for All projects", async () => {
      const added = { ...myRule, label: "ask-before-migrations", instruction: "Ask before changing the database structure" };
      const cli = standalone([[], [added]], {
        "rules compile --repo /r/api": { lines: [doc({ method: "judged", explanation: "Asks you.", check: { engine: "judge" }, examples: [] })] },
        "rules set --repo /r/api --personal": saved,
      });
      renderWith(<Rules />, cli);
      const form = await typeRule("  Ask before changing the database structure ");
      fireEvent.click(form.getByRole("button", { name: "Save rule" }));
      expect(await screen.findByText("Ask before changing the database structure")).toBeTruthy();
      await waitFor(() => expect(screen.queryByRole("form")).toBeNull());
      expect(JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules compile --repo /r/api")?.stdin ?? "{}")).toEqual({ text: "Ask before changing the database structure" });
      const input = JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules set --repo /r/api --personal")?.stdin ?? "{}");
      expect(input).toMatchObject({ text: "Ask before changing the database structure", on_violation: "acknowledge", compiled: { method: "judged" } });
      expect(input.id).toBeUndefined();
    });

    it("saves a This project rule to the repository's file, and a Block that needs judgement as Ask, saying so", async () => {
      const cli = standalone([[], [repoRule]], {
        "rules compile --repo /r/api": { lines: [doc({ method: "judged", explanation: "Asks you.", check: { engine: "judge" }, examples: [] })] },
        "rules set --repo /r/api": saved,
      });
      renderWith(<Rules />, cli);
      const form = await typeRule("Don't change example-backend");
      fireEvent.click(form.getByRole("radio", { name: "This project" }));
      fireEvent.click(form.getByRole("radio", { name: "Block" }));
      fireEvent.click(form.getByRole("button", { name: "Save rule" }));
      expect(await screen.findByText("This rule needs judgement, so it asks you instead of blocking.")).toBeTruthy();
      expect(JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules set --repo /r/api")?.stdin ?? "{}").on_violation).toBe("acknowledge");
    });

    it("keeps the form and its words when the check fails", async () => {
      const cli = standalone([], { "rules compile --repo /r/api": fail("failed", "The model is not signed in") });
      renderWith(<Rules />, cli);
      const form = await typeRule("Never touch billing");
      fireEvent.click(form.getByRole("button", { name: "Save rule" }));
      expect((await form.findByRole("alert")).textContent).toContain("not signed in");
      expect(form.getByDisplayValue("Never touch billing")).toBeTruthy();
      expect(cli.argsOf().some((a) => a.startsWith("rules set"))).toBe(false);
    });

    it("opens the full editor with the words, scope and response chosen", async () => {
      renderWith(<Rules />, standalone([]));
      const form = await typeRule("Never touch billing");
      fireEvent.click(form.getByRole("radio", { name: "Warn" }));
      fireEvent.click(form.getByRole("button", { name: "Open in full editor…" }));
      const dialog = within(await screen.findByRole("dialog", { name: "Add rule" }));
      expect((dialog.getByLabelText("What should your agents never do?") as HTMLTextAreaElement).value).toBe("Never touch billing");
      expect(dialog.getByRole("combobox", { name: "Applies to" }).textContent).toBe("Only me");
      expect(dialog.getByRole("radio", { name: "Warn" }).getAttribute("aria-checked")).toBe("true");
      expect(screen.queryByRole("form")).toBeNull();
    });
  });

  it("arms a rule in probation from its row", async () => {
    const probation = { ...repoRule, status: "probation" };
    const cli = standalone([[probation], [repoRule]], { "rules arm --repo /r/api don-t-change-example-backend": { lines: [doc({ id: repoRule.label, status: "active", text: "armed" })] } });
    renderWith(<Rules />, cli);
    await screen.findByText("Don't change example-backend");
    fireEvent.click(within(row("Don't change example-backend")).getByRole("button", { name: "Activate rule" }));
    await waitFor(() => expect(within(row("Don't change example-backend")).getByText("api · Active · Clear rule")).toBeTruthy());
    expect(cli.argsOf()).toContain("rules arm --repo /r/api don-t-change-example-backend");
  });

  it("lists the built-in checks with what each does, and links to where they change", async () => {
    const shell = fakeShell();
    renderWith(inShell(<Rules />, shell), standalone([]));
    const checks = within(await screen.findByRole("region", { name: "Built-in checks" }));
    expect(checks.getByText("Risky actions")).toBeTruthy();
    expect(checks.getByText("Catalyst warns about risky commands and misleading instructions.")).toBeTruthy();
    expect(checks.getByText("Private data leaving this Mac")).toBeTruthy();
    expect(checks.getByText("Agents can’t change protected files.")).toBeTruthy();
    expect(checks.getAllByText(/^(Warn|Ask|Block)$/).map((b) => b.textContent)).toEqual(["Warn", "Ask", "Block"]);
    fireEvent.click(checks.getByRole("button", { name: "Change…" }));
    expect(shell.openSettings).toHaveBeenCalledWith("safety");
  });

  describe("deleting a rule", () => {
    const removed = (id: string, file: string) => ({ lines: [doc({ id, file, lock_file: "", removed: true })] });

    it("asks first, then removes a personal rule through the CLI and reloads", async () => {
      const cli = standalone([[repoRule, myRule], [repoRule]], { "rules set --repo /r/api --personal": removed("ask-before-deleting-files", "~/.openbox/rules.yaml") });
      renderWith(<Rules />, cli);
      await screen.findByText("Ask before deleting files");
      fireEvent.click(within(row("Ask before deleting files")).getByRole("button", { name: "Delete" }));
      const dialog = await screen.findByRole("alertdialog", { name: "Delete this rule?" });
      expect(within(dialog).getByText("Ask before deleting files")).toBeTruthy();
      expect(within(dialog).getByText("Catalyst will stop checking it.")).toBeTruthy();
      // Nothing is written until the developer confirms.
      expect(cli.argsOf()).not.toContain("rules set --repo /r/api --personal");
      fireEvent.click(within(dialog).getByRole("button", { name: "Delete rule" }));
      await waitFor(() => expect(screen.queryByText("Ask before deleting files")).toBeNull());
      expect(JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules set --repo /r/api --personal")?.stdin ?? "{}")).toEqual({ id: "ask-before-deleting-files", remove: true });
      expect(screen.queryByRole("alertdialog")).toBeNull();
    });

    it("asks to delete a focused rule on ⌫, and removes a repository rule from the repository's file", async () => {
      const cli = standalone([[repoRule], []], { "rules set --repo /r/api": removed("don-t-change-example-backend", "/r/api/.openbox/constraints.yaml") });
      renderWith(<Rules />, cli);
      await screen.findByText("Don't change example-backend");
      fireEvent.keyDown(ruleButton("Don't change example-backend"), { key: "Backspace" });
      fireEvent.click(within(await screen.findByRole("alertdialog", { name: "Delete this rule?" })).getByRole("button", { name: "Delete rule" }));
      await waitFor(() => expect(cli.argsOf()).toContain("rules set --repo /r/api"));
      expect(JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules set --repo /r/api")?.stdin ?? "{}")).toEqual({ id: "don-t-change-example-backend", remove: true });
      expect(await within(card("Your rules")).findByText("No rules for this project yet.")).toBeTruthy();
    });

    it("asks to delete from the Edit rule dialog's Delete…", async () => {
      renderWith(<Rules />, standalone([myRule]));
      await screen.findByText("Ask before deleting files");
      fireEvent.click(row("Ask before deleting files"));
      fireEvent.click(within(await screen.findByRole("dialog", { name: "Edit rule" })).getByRole("button", { name: "Delete…" }));
      expect(await screen.findByRole("alertdialog", { name: "Delete this rule?" })).toBeTruthy();
      expect(screen.queryByRole("dialog", { name: "Edit rule" })).toBeNull();
    });

    it("keeps the rule and writes nothing when the developer cancels", async () => {
      const cli = standalone([myRule]);
      renderWith(<Rules />, cli);
      await screen.findByText("Ask before deleting files");
      fireEvent.keyDown(ruleButton("Ask before deleting files"), { key: "Delete" });
      fireEvent.click(within(await screen.findByRole("alertdialog", { name: "Delete this rule?" })).getByRole("button", { name: "Keep rule" }));
      expect(screen.queryByRole("alertdialog")).toBeNull();
      expect(screen.getByText("Ask before deleting files")).toBeTruthy();
      expect(cli.argsOf().some((a) => a.startsWith("rules set"))).toBe(false);
    });

    it("shows why a removal failed and keeps the dialog open", async () => {
      renderWith(<Rules />, standalone([myRule], { "rules set --repo /r/api --personal": fail("failed", "macOS did not confirm the change") }));
      await screen.findByText("Ask before deleting files");
      fireEvent.keyDown(ruleButton("Ask before deleting files"), { key: "Backspace" });
      const dialog = await screen.findByRole("alertdialog", { name: "Delete this rule?" });
      fireEvent.click(within(dialog).getByRole("button", { name: "Delete rule" }));
      expect((await within(dialog).findByRole("alert")).textContent).toContain("did not confirm");
    });

    it("offers no delete for organization rules", async () => {
      const cli = fakeCli({
        status: { lines: [doc({ ...STATUS, mode: "team" })] },
        "session list --all": sessions,
        ...hooks("/r/api"),
        "rules show --provider claude-code --repo /r/api": {
          lines: [doc({ provider: "claude-code", repo: "", agent_id: "a", fetched_at: "x", generation: 1, rules: [rule({ rule_uid: "o1", instruction: "No production credentials" })], suppressions: [] })],
        },
      });
      renderWith(<Rules />, cli);
      await screen.findByText("No production credentials");
      fireEvent.keyDown(row("No production credentials"), { key: "Backspace" });
      expect(screen.queryByRole("alertdialog")).toBeNull();
      expect(screen.queryByRole("button", { name: /Delete/ })).toBeNull();
    });
  });

  it("adds a repository no session has used yet, from the pop-up and from File → Choose Repository", async () => {
    const empty = sessionList([]);
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": empty, "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] }, "rules show --local --repo /r/new": { lines: [localDoc([], "/r/new")] }, ...hooks("/r/new") });
    const hub = createMenuHub(() => undefined);
    const chooseFolder = vi.fn(async () => "/r/new");
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, cli, fakePlatform(cli, { chooseFolder }));
    fireEvent.click(await screen.findByRole("button", { name: "Add project…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules show --local --repo /r/new"));
    expect(screen.getByRole("combobox", { name: "Project" }).textContent).toBe("new");
    press(screen.getByRole("combobox", { name: "Project" }));
    expect(within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent)).toEqual(["new", "Add project…"]);
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Add project…" }));
    await waitFor(() => expect(chooseFolder).toHaveBeenCalledTimes(2));
    act(() => hub.dispatch("choose-repository"));
    await waitFor(() => expect(chooseFolder).toHaveBeenCalledTimes(3));
  });

  it("shows another repository's rules when it is picked from the pop-up", async () => {
    const session = (id: string, root: string, ref: string) => ({ session_id: id, session_ref: `sref1_${ref.repeat(64)}`, tool: "codex", project_root: root, updated_at: "x", goal: { authority: "accepted", text: "", status: "active", revision: 0 }, active_constraints: 0, pending_extraction: false, pending_question: false });
    const two = sessionList([session("s", "/r/api", "c"), session("t", "/r/web", "d")]);
    const webRule = { ...rule({ rule_uid: "w1", scope_type: "repo", instruction: "Keep the web bundle small" }), source_file: ".openbox/constraints.yaml", authority: "repo" };
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": two, "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] }, "rules show --local --repo /r/api": { lines: [localDoc([])] }, "rules show --local --repo /r/web": { lines: [localDoc([webRule], "/r/web")] }, ...hooks("/r/api"), ...hooks("/r/web") });
    renderWith(<Rules />, cli);
    press(await screen.findByRole("combobox", { name: "Project" }));
    expect(within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent)).toEqual(["api", "web", "Add project…"]);
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "web" }));
    expect(await screen.findByText("Keep the web bundle small")).toBeTruthy();
    expect(cli.argsOf()).toContain("rules show --local --repo /r/web");
  });

  it("shows a CLI error", async () => {
    renderWith(<Rules />, standalone([], { "rules show --local --repo /r/api": fail("failed", "constraints.yaml does not parse") }));
    await waitFor(() => expect(screen.getAllByRole("alert").some((alert) => alert.textContent?.includes("does not parse"))).toBe(true));
  });

  it("explains a schema mismatch", async () => {
    renderWith(<Rules />, fakeCli({ status: mismatch, "session list --all": sessions }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step.");
  });
});

describe("Rules in probation", () => {
  const measured = (o: Record<string, unknown> = {}) => ({
    measured: true, evaluated: 21, would_have_stopped: 1, confirmed_real: 0, not_checked: 0, retained_days: 7, offer: false, reminder: true,
    actions: [{ id: "inv-stop", at: "2026-12-05T10:12:00Z", tool: "Edit" }], text: "in probation; evaluated 21 times, would have stopped 1", ...o,
  });
  const probationRule = (probation?: Record<string, unknown>, o: Record<string, unknown> = {}) => ({ ...repoRule, status: "probation", ...(probation ? { probation } : {}), ...o });

  it("marks a rule in probation and shows its counter, the explainer and the reminder above the lists", async () => {
    renderWith(<Rules />, standalone([probationRule(measured())]));
    await screen.findAllByText("Don't change example-backend");
    const r = within(card("Your rules"));
    expect(r.getByRole("button", { name: "Testing · stops nothing yet · Clear rule" })).toBeTruthy();
    expect(r.getByText(/In probation; evaluated 21 times, would have stopped 1\. This rule has been testing for 7 days without being ready/)).toBeTruthy();
    expect(screen.getByText("Still testing")).toBeTruthy();
    expect(screen.getByText("While a rule is testing, Catalyst checks every action against it but doesn’t stop anything. Once you activate it, it stops matching actions.")).toBeTruthy();
  });

  it("offers to arm a rule that qualifies", async () => {
    renderWith(<Rules />, standalone([probationRule(measured({ would_have_stopped: 0, actions: [], offer: true, reminder: false, text: "in probation; evaluated 21 times, would have stopped 0" }))]));
    expect(await screen.findByText("Ready to activate")).toBeTruthy();
    expect(screen.getAllByText(/Ready to activate: tested for 7 days on 21 actions/).length).toBeGreaterThan(0);
  });

  it("puts off the arming offer for that revision only, changing no rule and leaving the reminder", async () => {
    localStorage.removeItem(NOT_NOW_KEY);
    const ready = measured({ would_have_stopped: 0, actions: [], offer: true, reminder: false, text: "in probation; evaluated 21 times, would have stopped 0" });
    const cli = standalone([probationRule(ready)]);
    const first = renderWith(<Rules />, cli);
    await screen.findByText("Ready to activate");
    const before = cli.argsOf().length;
    fireEvent.click(screen.getByRole("button", { name: "Not now" }));
    await waitFor(() => expect(screen.queryByText("Ready to activate")).toBeNull());
    // The rule is untouched: still in probation, and the click asked nothing of the CLI.
    expect(within(card("Your rules")).getByRole("button", { name: /^Testing/ })).toBeTruthy();
    expect(cli.argsOf().slice(before).filter((a) => !a.startsWith("rules list") && !a.startsWith("rules show"))).toEqual([]);
    expect(cli.argsOf().some((a) => /^rules (arm|edit|delete|set|confirm-real)/.test(a))).toBe(false);
    first.unmount();

    // The same revision stays put off in a new view.
    const again = renderWith(<Rules />, standalone([probationRule(ready)]));
    await screen.findAllByText("Don't change example-backend");
    expect(screen.queryByText("Ready to activate")).toBeNull();
    again.unmount();

    // A new revision of the rule is offered again.
    const revised = renderWith(<Rules />, standalone([probationRule(ready, { rule_revision_uid: "r2" })]));
    expect(await screen.findByText("Ready to activate")).toBeTruthy();
    revised.unmount();

    // The reminder for a revision whose offer was put off is still shown.
    renderWith(<Rules />, standalone([probationRule(measured())]));
    expect(await screen.findByText("Still testing")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Not now" })).toBeNull();
  });

  it("never reads a trace that was not measured as quiet", async () => {
    renderWith(<Rules />, standalone([probationRule({ measured: false, not_measured: "no trace is recorded on this machine", evaluated: 0, would_have_stopped: 0, confirmed_real: 0, not_checked: 0, retained_days: 0, offer: true, reminder: true, actions: [], text: "in probation; not measured: no trace is recorded on this machine" })]));
    expect(await screen.findByText("In probation; not measured: no trace is recorded on this machine.")).toBeTruthy();
    expect(screen.queryByText("Ready to activate")).toBeNull();
    expect(screen.queryByText("Still testing")).toBeNull();
  });

  it("counts a rule in probation that is not checked yet toward Recheck all", async () => {
    renderWith(<Rules />, standalone([probationRule(undefined, { rule_uid: "", method: "uncompiled" })]));
    await screen.findAllByText("Don't change example-backend");
    await waitFor(() => expect((screen.getByRole("button", { name: "Recheck all" }) as HTMLButtonElement).disabled).toBe(false));
    expect(screen.getByText("Testing, and not checked yet. You can activate it once it has been.")).toBeTruthy();
  });

  it("confirms an action it would have stopped and arms it from its Probation dialog", async () => {
    const cli = standalone([[probationRule(measured())], [probationRule(measured({ confirmed_real: 1, actions: [{ id: "inv-stop", at: "2026-12-05T10:12:00Z", tool: "Edit", confirmed_real: true }] }))], [repoRule]], {
      "rules confirm-real --repo /r/api don-t-change-example-backend inv-stop": { lines: [doc({ id: "don-t-change-example-backend", action: "inv-stop", text: "confirmed" })] },
      "rules arm --repo /r/api don-t-change-example-backend": { lines: [doc({ id: "don-t-change-example-backend", status: "active", text: "armed" })] },
    });
    renderWith(<Rules />, cli);
    await screen.findAllByText("Don't change example-backend");
    fireEvent.click(within(card("Your rules")).getByRole("button", { name: /^Testing/ }));
    const dialog = await screen.findByRole("dialog", { name: "Rule in testing" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Should have stopped" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules confirm-real --repo /r/api don-t-change-example-backend inv-stop"));
    expect(await within(dialog).findByText("Confirmed")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Activate rule" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules arm --repo /r/api don-t-change-example-backend"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("cannot arm a rule in probation that has no check yet", async () => {
    renderWith(<Rules />, standalone([probationRule(undefined, { rule_uid: "", method: "uncompiled" })]));
    await screen.findAllByText("Don't change example-backend");
    expect((within(row("Don't change example-backend")).getByRole("button", { name: "Activate rule" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(card("Your rules")).getByRole("button", { name: /^Testing/ }));
    const dialog = await screen.findByRole("dialog", { name: "Rule in testing" });
    expect((within(dialog).getByRole("button", { name: "Activate rule" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
