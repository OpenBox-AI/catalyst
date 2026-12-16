// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { MenuHubContext, createMenuHub } from "../ui/menu";
import { STATUS, doc, fail, fakeCli, fakePlatform, mismatch, renderWith, sessionList } from "../testing/harness";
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
    expect(within(org).getByText("Exact")).toBeTruthy();
    expect(within(org).getByText("Blocks reading prod.env.")).toBeTruthy();
    expect(within(org).queryByRole("button", { name: "Rule Actions" })).toBeNull();
    expect(org.getAttribute("role")).toBeNull();
    expect(screen.getByRole("heading", { name: "Organization" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Add Rule" })).toBeNull();
  });

  it("has the section's title, the repository, search, Recheck All and Add Rule in the toolbar, and no subtitle", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    const toolbar = screen.getByRole("banner");
    expect(within(toolbar).getByRole("heading", { name: "Rules" })).toBeTruthy();
    expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    expect(within(toolbar).getByRole("combobox", { name: "Repository" }).textContent).toBe("api");
    expect(within(toolbar).getByRole("searchbox", { name: "Search" })).toBeTruthy();
    expect(within(toolbar).getByRole("button", { name: "Recheck All" })).toBeTruthy();
    expect(within(toolbar).getByRole("button", { name: "Add Rule" })).toBeTruthy();
  });

  it("lists this repository's rules and the developer's own, each with how it is checked", async () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => undefined);
    renderWith(<Rules />, standalone([
      repoRule,
      { ...rule({ rule_uid: "", label: "keep-handlers-small", scope_type: "repo", instruction: "Keep handlers small", method: "uncompiled" }), source_file: ".openbox/constraints.yaml", authority: "repo" },
      { ...rule({ rule_uid: "", label: "no-todo-comments", scope_type: "repo", instruction: "No TODO comments", method: "uncompiled" }), source_file: ".openbox/constraints.yaml", authority: "repo" },
      myRule,
    ]));
    await screen.findByText("Don't change example-backend");
    expect(within(card("This Repository")).getByText("3")).toBeTruthy();
    expect(within(card("Only Me")).getByText("Ask before deleting files")).toBeTruthy();
    expect(within(row("Don't change example-backend")).getByText("Exact")).toBeTruthy();
    expect(within(row("Ask before deleting files")).getByText("AI-judged")).toBeTruthy();
    // Rules not checked yet have no rule_uid; each is still listed once.
    expect(within(row("Keep handlers small")).getByText("Not Ready")).toBeTruthy();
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
    expect(within(row("Plan before coding")).getByText("Reminder")).toBeTruthy();
    expect(within(row("Open a pull request for every change")).getByText("Reminder")).toBeTruthy();
    expect(within(row("Plan before coding")).getByText("AI-judged")).toBeTruthy();
    // An exact check is checked against each action whatever its class.
    expect(screen.getAllByText("Reminder")).toHaveLength(2);
  });

  it("shows on each row what happens when the rule is broken, and opens Edit Rule on it", async () => {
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
    expect(within(row("Migrations need review")).getByText("Approval Required")).toBeTruthy();
    expect(within(row("Never touch vendor")).getByText("Block")).toBeTruthy();
    expect(within(row("Keep handlers small")).getByText("Ask")).toBeTruthy();
    fireEvent.click(row("Store money as integer cents"));
    const dialog = await screen.findByRole("dialog", { name: "Edit Rule" });
    expect(within(dialog).getByRole("radio", { name: "Warn" }).getAttribute("aria-checked")).toBe("true");
    // The rule is AI-judged, so Edit Rule does not offer Block.
    expect((within(dialog).getByRole("radio", { name: "Block" }) as HTMLButtonElement).disabled).toBe(true);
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
    const editor = within(await screen.findByRole("dialog", { name: "Edit Rule" }));
    expect(editor.getByRole("radio", { name: "Ask" }).getAttribute("aria-checked")).toBe("true");
    expect(editor.getByText(/Hold for review/)).toBeTruthy();
    expect(editor.getByLabelText<HTMLInputElement>("Review above (GBP pence)").value).toBe("100000");
    fireEvent.click(editor.getByRole("button", { name: "Edit Rule" }));
    await editor.findByRole("button", { name: "Confirm" });
    expect(editor.getByText(/Record only/)).toBeTruthy();
    expect(editor.getByText("probation")).toBeTruthy();
    const input = JSON.parse(cli.calls.find(c => c.args[1] === "set")?.stdin ?? "{}");
    expect(input.scope.selector).toEqual(selector);
    expect(input.on_violation).toBeUndefined();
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
    expect(within(row("Keep handlers small")).getByText("Not Ready")).toBeTruthy();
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
    const dialog = await screen.findByRole("dialog", { name: "Edit Rule" });
    expect(within(dialog).getByRole("radio", { name: "Warn" }).getAttribute("aria-checked")).toBe("true");
    expect(within(dialog).getByText(note)).toBeTruthy();
  });

  it("opens Edit Rule on a rule whose file does not set its action, writing nothing for it unless chosen", async () => {
    const cli = standalone([{ ...repoRule, on_violation: "block", on_violation_written: "" }], {
      "rules compile --repo /r/api": { lines: [doc({ method: "judged", explanation: "Asks you.", check: { engine: "judge" }, examples: [] })] },
      "rules set --repo /r/api --dry-run": { lines: [doc({ id: "don-t-change-example-backend", file: "/r/api/.openbox/constraints.yaml", rule_file: "rules: []" })] },
    });
    renderWith(<Rules />, cli);
    await screen.findByText("Don't change example-backend");
    fireEvent.click(row("Don't change example-backend"));
    const dialog = await screen.findByRole("dialog", { name: "Edit Rule" });
    expect(within(dialog).getByRole("radio", { name: "Block" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.click(within(dialog).getByRole("button", { name: "Edit Rule" }));
    await within(dialog).findByText("AI-judged");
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
    expect(within(row("No production credentials")).getByText("Approval Required")).toBeTruthy();
  });

  it("opens Edit Rule from a row, by a click or Return", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    fireEvent.click(row("Don't change example-backend"));
    const dialog = await screen.findByRole("dialog", { name: "Edit Rule" });
    expect((within(dialog).getByLabelText("Rule") as HTMLTextAreaElement).value).toBe("Don't change example-backend");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.keyDown(row("Don't change example-backend"), { key: "Enter" });
    expect(await screen.findByRole("dialog", { name: "Edit Rule" })).toBeTruthy();
  });

  it("opens the Edit Rule a rule's activity asks for, once the repository's rules are read", async () => {
    const hub = createMenuHub(() => undefined);
    // Sent before Rules is shown, as the window does when it opens Rules for a rule.
    hub.dispatch("edit-rule:ask-before-deleting-files");
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([repoRule, myRule]));
    const dialog = await screen.findByRole("dialog", { name: "Edit Rule" });
    expect((within(dialog).getByLabelText("Rule") as HTMLTextAreaElement).value).toBe("Ask before deleting files");
  });

  it("opens nothing for a rule the repository shown does not have", async () => {
    const hub = createMenuHub(() => undefined);
    hub.dispatch("edit-rule:somewhere-else");
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("holds Edit, Recheck and Delete in each row's menu", async () => {
    renderWith(<Rules />, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    press(within(row("Don't change example-backend")).getByRole("button", { name: "Rule Actions" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getAllByRole("menuitem").map((i) => i.textContent)).toEqual(["Edit…↩", "Recheck", "Delete…⌫"]);
  });

  it("adds a rule from the toolbar and from File → New Rule", async () => {
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([]));
    fireEvent.click(await screen.findByRole("button", { name: "Add Rule" }));
    const dialog = await screen.findByRole("dialog", { name: "Add Rule" });
    expect(within(dialog).getByRole("combobox", { name: "Applies to" }).textContent).toBe("This Repository");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    act(() => hub.dispatch("new-rule"));
    expect(await screen.findByRole("dialog", { name: "Add Rule" })).toBeTruthy();
  });

  it("starts a blank Add Rule on File → New Rule while a rule is open, so saving cannot duplicate it", async () => {
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, standalone([repoRule]));
    await screen.findByText("Don't change example-backend");
    fireEvent.click(row("Don't change example-backend"));
    await screen.findByRole("dialog", { name: "Edit Rule" });
    act(() => hub.dispatch("new-rule"));
    const dialog = await screen.findByRole("dialog", { name: "Add Rule" });
    expect((within(dialog).getByLabelText("Rule") as HTMLTextAreaElement).value).toBe("");
  });

  it("ignores File → New Rule where no rule can be added, and does not open one later", async () => {
    const cli = fakeCli({ status: { lines: [doc(STATUS)] }, "session list --all": sessionList([]), "lms status": { lines: [doc({ compilation: { provider: "codex", model: "m", effort: "medium" } })] }, "rules show --local --repo /r/new": { lines: [localDoc([], "/r/new")] }, ...hooks("/r/new") });
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, cli, fakePlatform(cli, { chooseFolder: vi.fn(async () => "/r/new") }));
    await screen.findByRole("button", { name: "Add Repository…" });
    act(() => hub.dispatch("new-rule"));
    fireEvent.click(screen.getByRole("button", { name: "Add Repository…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules show --local --repo /r/new"));
    await screen.findByText("Commit Stamping");
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("finds rules as you search", async () => {
    renderWith(<Rules />, standalone([repoRule, myRule]));
    await screen.findByText("Don't change example-backend");
    fireEvent.change(screen.getByRole("searchbox", { name: "Search" }), { target: { value: "deleting" } });
    await waitFor(() => expect(screen.queryByText("Don't change example-backend")).toBeNull());
    expect(screen.getByText("Ask before deleting files")).toBeTruthy();
    expect(within(card("This Repository")).getByText("No matching rules")).toBeTruthy();
  });

  it("shows Commit Stamping for the chosen repository", async () => {
    const cli = standalone([repoRule]);
    renderWith(<Rules />, cli);
    expect(await within(await screen.findByRole("region", { name: "Commit Stamping" })).findByRole("button", { name: "Set Up" })).toBeTruthy();
    expect(cli.argsOf()).toContain("git-hooks status --repo /r/api");
  });

  describe("deleting a rule", () => {
    const removed = (id: string, file: string) => ({ lines: [doc({ id, file, lock_file: "", removed: true })] });

    it("asks first, then removes a personal rule through the CLI and reloads", async () => {
      const cli = standalone([[repoRule, myRule], [repoRule]], { "rules set --repo /r/api --personal": removed("ask-before-deleting-files", "~/.openbox/rules.yaml") });
      renderWith(<Rules />, cli);
      await screen.findByText("Ask before deleting files");
      press(within(row("Ask before deleting files")).getByRole("button", { name: "Rule Actions" }));
      fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: /Delete/ }));
      const dialog = await screen.findByRole("alertdialog", { name: "Delete this rule?" });
      expect(within(dialog).getByText("Ask before deleting files")).toBeTruthy();
      expect(within(dialog).getByText("It's removed from the rule file and stops being checked.")).toBeTruthy();
      // Nothing is written until the developer confirms.
      expect(cli.argsOf()).not.toContain("rules set --repo /r/api --personal");
      fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
      await waitFor(() => expect(screen.queryByText("Ask before deleting files")).toBeNull());
      expect(JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules set --repo /r/api --personal")?.stdin ?? "{}")).toEqual({ id: "ask-before-deleting-files", remove: true });
      expect(screen.queryByRole("alertdialog")).toBeNull();
    });

    it("asks to delete a focused rule on ⌫, and removes a repository rule from the repository's file", async () => {
      const cli = standalone([[repoRule], []], { "rules set --repo /r/api": removed("don-t-change-example-backend", "/r/api/.openbox/constraints.yaml") });
      renderWith(<Rules />, cli);
      await screen.findByText("Don't change example-backend");
      fireEvent.keyDown(row("Don't change example-backend"), { key: "Backspace" });
      fireEvent.click(within(await screen.findByRole("alertdialog", { name: "Delete this rule?" })).getByRole("button", { name: "Delete" }));
      await waitFor(() => expect(cli.argsOf()).toContain("rules set --repo /r/api"));
      expect(JSON.parse(cli.calls.find((c) => c.args.join(" ") === "rules set --repo /r/api")?.stdin ?? "{}")).toEqual({ id: "don-t-change-example-backend", remove: true });
      expect(await within(card("This Repository")).findByText("No rules")).toBeTruthy();
    });

    it("asks to delete from the Edit Rule dialog's Delete…", async () => {
      renderWith(<Rules />, standalone([myRule]));
      await screen.findByText("Ask before deleting files");
      fireEvent.click(row("Ask before deleting files"));
      fireEvent.click(within(await screen.findByRole("dialog", { name: "Edit Rule" })).getByRole("button", { name: "Delete…" }));
      expect(await screen.findByRole("alertdialog", { name: "Delete this rule?" })).toBeTruthy();
      expect(screen.queryByRole("dialog", { name: "Edit Rule" })).toBeNull();
    });

    it("keeps the rule and writes nothing when the developer cancels", async () => {
      const cli = standalone([myRule]);
      renderWith(<Rules />, cli);
      await screen.findByText("Ask before deleting files");
      fireEvent.keyDown(row("Ask before deleting files"), { key: "Delete" });
      fireEvent.click(within(await screen.findByRole("alertdialog", { name: "Delete this rule?" })).getByRole("button", { name: "Cancel" }));
      expect(screen.queryByRole("alertdialog")).toBeNull();
      expect(screen.getByText("Ask before deleting files")).toBeTruthy();
      expect(cli.argsOf().some((a) => a.startsWith("rules set"))).toBe(false);
    });

    it("shows why a removal failed and keeps the dialog open", async () => {
      renderWith(<Rules />, standalone([myRule], { "rules set --repo /r/api --personal": fail("failed", "macOS did not confirm the change") }));
      await screen.findByText("Ask before deleting files");
      fireEvent.keyDown(row("Ask before deleting files"), { key: "Backspace" });
      const dialog = await screen.findByRole("alertdialog", { name: "Delete this rule?" });
      fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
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
    fireEvent.click(await screen.findByRole("button", { name: "Add Repository…" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules show --local --repo /r/new"));
    expect(screen.getByRole("combobox", { name: "Repository" }).textContent).toBe("new");
    press(screen.getByRole("combobox", { name: "Repository" }));
    expect(within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent)).toEqual(["new", "Add Repository…"]);
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Add Repository…" }));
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
    press(await screen.findByRole("combobox", { name: "Repository" }));
    expect(within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent)).toEqual(["api", "web", "Add Repository…"]);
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
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
  });
});

describe("Rules in probation", () => {
  const measured = (o: Record<string, unknown> = {}) => ({
    measured: true, evaluated: 21, would_have_stopped: 1, confirmed_real: 0, not_checked: 0, retained_days: 7, offer: false, reminder: true,
    actions: [{ id: "inv-stop", at: "2026-12-05T10:12:00Z", tool: "Edit" }], text: "in probation; evaluated 21 times, would have stopped 1", ...o,
  });
  const probationRule = (probation?: Record<string, unknown>, o: Record<string, unknown> = {}) => ({ ...repoRule, status: "probation", ...(probation ? { probation } : {}), ...o });

  it("marks a rule in probation and shows its counter, and the reminder above the lists", async () => {
    renderWith(<Rules />, standalone([probationRule(measured())]));
    await screen.findAllByText("Don't change example-backend");
    const r = within(card("This Repository"));
    expect(r.getByText("Probation")).toBeTruthy();
    expect(r.getByText(/In probation; evaluated 21 times, would have stopped 1\. In probation for the whole retained window \(7 days\)/)).toBeTruthy();
    expect(screen.getByText("Still in Probation")).toBeTruthy();
  });

  it("offers to arm a rule that qualifies", async () => {
    renderWith(<Rules />, standalone([probationRule(measured({ would_have_stopped: 0, actions: [], offer: true, reminder: false, text: "in probation; evaluated 21 times, would have stopped 0" }))]));
    expect(await screen.findByText("Ready to Arm")).toBeTruthy();
    expect(screen.getAllByText(/Ready to arm: 7 days and 21 evaluations/).length).toBeGreaterThan(0);
  });

  it("puts off the arming offer for that revision only, changing no rule and leaving the reminder", async () => {
    localStorage.removeItem(NOT_NOW_KEY);
    const ready = measured({ would_have_stopped: 0, actions: [], offer: true, reminder: false, text: "in probation; evaluated 21 times, would have stopped 0" });
    const cli = standalone([probationRule(ready)]);
    const first = renderWith(<Rules />, cli);
    await screen.findByText("Ready to Arm");
    const before = cli.argsOf().length;
    fireEvent.click(screen.getByRole("button", { name: "Not Now" }));
    await waitFor(() => expect(screen.queryByText("Ready to Arm")).toBeNull());
    // The rule is untouched: still in probation, and the click asked nothing of the CLI.
    expect(within(card("This Repository")).getByText("Probation")).toBeTruthy();
    expect(cli.argsOf().slice(before).filter((a) => !a.startsWith("rules list") && !a.startsWith("rules show"))).toEqual([]);
    expect(cli.argsOf().some((a) => /^rules (arm|edit|delete|set|confirm-real)/.test(a))).toBe(false);
    first.unmount();

    // The same revision stays put off in a new view.
    const again = renderWith(<Rules />, standalone([probationRule(ready)]));
    await screen.findAllByText("Don't change example-backend");
    expect(screen.queryByText("Ready to Arm")).toBeNull();
    again.unmount();

    // A new revision of the rule is offered again.
    const revised = renderWith(<Rules />, standalone([probationRule(ready, { rule_revision_uid: "r2" })]));
    expect(await screen.findByText("Ready to Arm")).toBeTruthy();
    revised.unmount();

    // The reminder for a revision whose offer was put off is still shown.
    renderWith(<Rules />, standalone([probationRule(measured())]));
    expect(await screen.findByText("Still in Probation")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Not Now" })).toBeNull();
  });

  it("never reads a trace that was not measured as quiet", async () => {
    renderWith(<Rules />, standalone([probationRule({ measured: false, not_measured: "no trace is recorded on this machine", evaluated: 0, would_have_stopped: 0, confirmed_real: 0, not_checked: 0, retained_days: 0, offer: true, reminder: true, actions: [], text: "in probation; not measured: no trace is recorded on this machine" })]));
    expect(await screen.findByText("In probation; not measured: no trace is recorded on this machine.")).toBeTruthy();
    expect(screen.queryByText("Ready to Arm")).toBeNull();
    expect(screen.queryByText("Still in Probation")).toBeNull();
  });

  it("counts a rule in probation that is not checked yet toward Recheck All", async () => {
    renderWith(<Rules />, standalone([probationRule(undefined, { rule_uid: "", method: "uncompiled" })]));
    await screen.findAllByText("Don't change example-backend");
    await waitFor(() => expect((screen.getByRole("button", { name: "Recheck All" }) as HTMLButtonElement).disabled).toBe(false));
    expect(screen.getByText("In probation and not checked yet; it can be armed once it is.")).toBeTruthy();
  });

  it("confirms an action it would have stopped and arms it from its Probation dialog", async () => {
    const cli = standalone([[probationRule(measured())], [probationRule(measured({ confirmed_real: 1, actions: [{ id: "inv-stop", at: "2026-12-05T10:12:00Z", tool: "Edit", confirmed_real: true }] }))], [repoRule]], {
      "rules confirm-real --repo /r/api don-t-change-example-backend inv-stop": { lines: [doc({ id: "don-t-change-example-backend", action: "inv-stop", text: "confirmed" })] },
      "rules arm --repo /r/api don-t-change-example-backend": { lines: [doc({ id: "don-t-change-example-backend", status: "active", text: "armed" })] },
    });
    renderWith(<Rules />, cli);
    await screen.findAllByText("Don't change example-backend");
    press(within(card("This Repository")).getByRole("button", { name: "Rule Actions" }));
    const menu = await screen.findByRole("menu");
    expect(within(menu).getAllByRole("menuitem").map((i) => i.textContent)).toEqual(["Edit…↩", "Recheck", "Probation…", "Delete…⌫"]);
    fireEvent.click(within(menu).getByRole("menuitem", { name: "Probation…" }));
    const dialog = await screen.findByRole("dialog", { name: "Rule in Probation" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Should Have Stopped" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules confirm-real --repo /r/api don-t-change-example-backend inv-stop"));
    expect(await within(dialog).findByText("Confirmed Real")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Arm Rule" }));
    await waitFor(() => expect(cli.argsOf()).toContain("rules arm --repo /r/api don-t-change-example-backend"));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("cannot arm a rule in probation that has no check yet", async () => {
    renderWith(<Rules />, standalone([probationRule(undefined, { rule_uid: "", method: "uncompiled" })]));
    await screen.findAllByText("Don't change example-backend");
    press(within(card("This Repository")).getByRole("button", { name: "Rule Actions" }));
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "Probation…" }));
    const dialog = await screen.findByRole("dialog", { name: "Rule in Probation" });
    expect((within(dialog).getByRole("button", { name: "Arm Rule" }) as HTMLButtonElement).disabled).toBe(true);
  });
});
