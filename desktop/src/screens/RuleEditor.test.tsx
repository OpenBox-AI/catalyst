// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { macosStrings } from "../platform/macos/strings";
import { windowsStrings } from "../platform/windows/strings";
import { doc, ev, fakeCli, fakePlatform, mismatch, renderWith, type Reply } from "../testing/harness";
import RuleEditor, { WORKFLOW_REMINDER } from "./RuleEditor";

const exact = (examples = [
  { action: "Edit example-backend/src/app.ts", expect: "block" },
  { action: "Edit example-fe/src/app.tsx", expect: "allow" },
]): Reply => ({
  lines: [
    doc({
      method: "exact",
      explanation: "Blocks changes to example-backend/**.",
      check: { engine: "cel", expr: 'changed("example-backend/**")' },
      examples,
    }),
  ],
});
const judged: Reply = {
  lines: [doc({ method: "judged", explanation: "Asks you when a new endpoint has no input validation.", check: { engine: "judge" }, examples: [] })],
};
const saved: Reply = {
  lines: [doc({ id: "don-t-change-example-backend", file: "/r/.openbox/constraints.yaml", lock_file: "/r/.openbox/constraints.lock.yaml", dry_run: true, rule_file: "version: 2\nrules:\n  - id: don-t-change-example-backend\n    text: Don't change example-backend\n" })],
};
const modelOff: Reply = { lines: [], code: 1, stderr: "error: compile: the selected model is not available" };

/** The text of the example row that shows this action. */
function example(action: string): string {
  return (screen.getByText(action).closest("tr") as HTMLElement).textContent ?? "";
}

function write(text: string) {
  fireEvent.change(screen.getByLabelText("Rule"), { target: { value: text } });
}

describe("RuleEditor", () => {
  it("saves first-change timing for the current saved rule without recompiling", async () => {
    const textHash = "a".repeat(64);
    const key = "rules mode generated reminder --when first-change --repo /r --personal --expected-text-hash " + textHash;
    const cli = fakeCli({ [key]: saved });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" id="generated" initialText="Never edit gen/" personal
      setting={{ mode: "enforcement", scope: "all", chosen_by: "suggested", states_prohibition: true, text_hash: textHash }} onSaved={onSaved} />, cli);
    fireEvent.click(screen.getByRole("radio", { name: "Reminder" }));
    fireEvent.click(screen.getByRole("radio", { name: "Before the first file change in a turn" }));
    expect(screen.getByText(/This rule forbids something/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Save Mode" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalledOnce());
  });

  it("keeps the editor open when restoring the suggestion is declined", async () => {
    const hash = "b".repeat(64);
    const key = "rules mode plan --suggested --repo /r --expected-text-hash " + hash;
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" id="plan" initialText="Plan first"
      setting={{ mode: "reminder", moment: "every_prompt", chosen_by: "developer", text_hash: hash }} onSaved={onSaved}
      />, fakeCli({ [key]: { lines: [], code: 1, stderr: "Confirmation declined" } }));
    fireEvent.click(screen.getByRole("button", { name: "Use Suggestion" }));
    expect(await screen.findByText(/Confirmation declined/)).toBeTruthy();
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("keeps command prefixes when changing enforcement scope and binds the change to saved text", async () => {
    const hash = "c".repeat(64);
    const key = "rules mode push enforcement --changes-only --command git push --command git pull --repo /r --expected-text-hash " + hash;
    const onSaved = vi.fn();
    const cli = fakeCli({ [key]: saved });
    renderWith(<RuleEditor repo="/r" id="push" initialText="Check the push"
      setting={{ mode: "enforcement", scope: "all", commands: ["git push", "git pull"], chosen_by: "developer", text_hash: hash }}
      onSaved={onSaved} />, cli);
    write("A different instruction");
    expect(screen.queryByRole("button", { name: "Save Mode" })).toBeNull();
    write("Check the push");
    fireEvent.click(screen.getByRole("switch", { name: "Only on file changes" }));
    fireEvent.click(screen.getByRole("button", { name: "Save Mode" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(cli.calls[0]?.args).toContain("git push");
  });
  it("shows an exact check with its examples, then reviews and saves", async () => {
    const cli = fakeCli({ "rules compile --repo /r": exact(), "rules set --repo /r --dry-run": saved, "rules set --repo /r": saved });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" onSaved={onSaved} />, cli);
    write("Don't change example-backend");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    expect(await screen.findByText("Exact")).toBeTruthy();
    expect(example("Edit example-backend/src/app.ts")).toContain("Would warn");
    expect(example("Edit example-fe/src/app.tsx")).toContain("No warning");
    fireEvent.click(screen.getByRole("button", { name: "Show Expression" }));
    expect(screen.getByText('changed("example-backend/**")')).toBeTruthy();
    expect(await screen.findByText(/text: Don't change example-backend/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    const compiled = JSON.parse(exact().lines[0] as string);
    delete compiled.schema_version;
    // A new rule warns unless the developer chooses otherwise.
    const expected = { text: "Don't change example-backend", on_violation: "warn", compiled };
    expect(cli.calls.slice(1).map(call => JSON.parse(call.stdin ?? "{}"))).toEqual([expected, expected]);
    expect(cli.argsOf()).toEqual(["rules compile --repo /r", "rules set --repo /r --dry-run", "rules set --repo /r"]);
  });

  it.each([["macOS", macosStrings], ["Windows", windowsStrings]])("keeps the %s approval guidance and handles a declined save", async (_, strings) => {
    const cli = fakeCli({
      "rules compile --repo /r": exact(),
      "rules set --repo /r --dry-run": saved,
      "rules set --repo /r": { lines: [], code: 1, stderr: "Developer approval was declined." },
    });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" id="don-t-change-example-backend" initialText="Don't change example-backend" onSaved={onSaved} />, cli, fakePlatform(cli, { strings }));
    fireEvent.click(screen.getByRole("button", { name: "Edit Rule" }));
    const confirm = await screen.findByRole("button", { name: "Confirm" });
    expect(screen.getByText(strings.systemConfirm, { exact: false })).toBeTruthy();
    expect(cli.argsOf()).toEqual(["rules compile --repo /r", "rules set --repo /r --dry-run"]);
    fireEvent.click(confirm);
    expect((await screen.findByRole("alert")).textContent).toContain("Developer approval was declined.");
    expect(screen.getByRole("button", { name: "Confirm" })).toBeTruthy();
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("shows a judged check", async () => {
    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, fakeCli({ "rules compile --repo /r": judged }));
    write("New API endpoints need input validation");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    expect(await screen.findByText("AI-judged")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Show Expression" })).toBeNull();
  });

  it("needs a new check after the text changes", async () => {
    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, fakeCli({ "rules compile --repo /r": exact(), "rules set --repo /r --dry-run": saved }));
    write("Don't change example-backend");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    await screen.findByRole("button", { name: "Confirm" });
    write("Don't change example-core");
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
    expect(screen.queryByText("Review Change")).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>("button", { name: "Add Rule" }).disabled).toBe(false);
  });

  it("ignores a check that returns after the draft changes", async () => {
    const cli = fakeCli({ "rules compile --repo /r": exact(), "rules set --repo /r --dry-run": saved });
    const release = cli.hold("rules compile --repo /r");
    renderWith(<RuleEditor repo="/r" onSaved={vi.fn()} />, cli);
    write("First draft");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    await screen.findByRole("button", { name: "Checking…" });
    write("Replacement draft");
    await act(async () => release());
    await screen.findByRole("button", { name: "Add Rule" });
    expect(screen.queryByText("How OpenBox Checks It")).toBeNull();
    expect(cli.argsOf()).toEqual(["rules compile --repo /r"]);
  });

  it.each([["Add Rule", undefined], ["Edit Rule", "existing-rule"]])("cancels the in-flight draft check when closing %s", async (title, id) => {
    const command = "rules compile --repo /r";
    const cli = fakeCli({ [command]: exact() });
    const transport = vi.spyOn(cli.transport, "run");
    const release = cli.hold(command);
    const onSaved = vi.fn();
    function Editor() {
      const [open, setOpen] = useState(true);
      return open && <RuleEditor repo="/r" id={id} initialText="Review API changes" onSaved={onSaved} onCancel={() => setOpen(false)} />;
    }
    renderWith(<Editor />, cli);
    fireEvent.click(screen.getByRole("button", { name: title }));
    await screen.findByRole("button", { name: "Checking…" });
    const signal = transport.mock.calls.find(([args]) => args.join(" ") === command)?.[3];
    expect(signal?.aborted).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(signal?.aborted).toBe(true);
    await act(async () => release());
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(cli.argsOf()).toEqual([command]);
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("replaces the displayed check and file review with Check Again", async () => {
    const compile = "rules compile --repo /r";
    const dryRun = "rules set --repo /r --dry-run";
    const cli = fakeCli({ [compile]: [exact(), judged], [dryRun]: [saved, saved] });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" onSaved={onSaved} />, cli);
    write("Review API changes");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    await screen.findByRole("button", { name: "Confirm" });
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    await screen.findByText("AI-judged");
    await screen.findByRole("button", { name: "Confirm" });
    expect(screen.queryByText("Exact")).toBeNull();
    expect(cli.argsOf()).toEqual([compile, dryRun, compile, dryRun]);
    expect(onSaved).not.toHaveBeenCalled();
  });

  it("corrects a check by marking an example wrong", async () => {
    const cli = fakeCli({
      "rules compile --repo /r": [exact(), exact([{ action: "Edit example-backend/README.md", expect: "allow" }])],
      "rules set --repo /r --dry-run": saved,
      "rules set --repo /r": saved,
    });
    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, cli);
    write("Don't change example-backend code");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    fireEvent.click((await screen.findAllByRole("button", { name: "Wrong?" }))[1] as HTMLElement);
    await screen.findByText("Edit example-backend/README.md");
    expect(example("Edit example-backend/README.md")).toContain("No warning");
    expect(JSON.parse(cli.calls.filter(c => c.args[1] === "compile").at(-1)?.stdin ?? "{}").feedback).toEqual([{ example: "Edit example-fe/src/app.tsx", expected: "block" }]);
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe("rules set --repo /r"));
    expect(JSON.parse(cli.calls.at(-1)?.stdin ?? "{}").feedback).toEqual([{ example: "Edit example-fe/src/app.tsx", expected: "block" }]);
  });

  it("does not prepare or save a rule until a check succeeds", async () => {
    const cli = fakeCli({
      "rules compile --repo /r": [modelOff, exact()],
      "rules set --repo /r --personal --dry-run": saved,
      "rules set --repo /r --personal": saved,
    });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" onSaved={onSaved} personal />, cli);
    write("Never add a dependency without a lockfile change");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    expect(await screen.findByText("Not Ready")).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("compile: the selected model is not available");
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
    expect(cli.argsOf()).toEqual(["rules compile --repo /r"]);
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    const confirm = await screen.findByRole("button", { name: "Confirm" });
    expect(cli.argsOf()).toEqual(["rules compile --repo /r", "rules compile --repo /r", "rules set --repo /r --personal --dry-run"]);
    expect(onSaved).not.toHaveBeenCalled();
    fireEvent.click(confirm);
    await waitFor(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(cli.argsOf().at(-1)).toBe("rules set --repo /r --personal");
  });

  it("explains when the installed CLI cannot edit rules yet", async () => {
    const cli = fakeCli({ "rules compile --repo /r": { lines: [], code: 2, stderr: "usage: openbox rules show --provider <tool>" } });
    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, cli);
    write("x");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    expect((await screen.findByRole("alert")).textContent).toMatch(/newer OpenBox/);
  });

  it("shows a refused save and a schema mismatch", async () => {
    const cli = fakeCli({ "rules compile --repo /r": exact(), "rules set --repo /r --dry-run": { lines: [], code: 1, stderr: "error: a rule with this text already exists" } });
    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, cli);
    write("Don't change example-backend");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    expect((await screen.findByRole("alert")).textContent).toContain("already exists");

    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, fakeCli({ "rules compile --repo /r": mismatch }));
    fireEvent.change(screen.getAllByLabelText("Rule")[1] as HTMLElement, { target: { value: "x" } });
    fireEvent.click(screen.getAllByRole("button", { name: "Add Rule" }).at(-1) as HTMLElement);
    await waitFor(() => expect(screen.getAllByRole("alert").some((a) => a.textContent?.includes("installed CLI reports 2"))).toBe(true));
  });

  it("disables checking while a check runs", async () => {
    const cli = fakeCli({ "rules compile --repo /r": exact() });
    const release = cli.hold("rules compile --repo /r");
    renderWith(<RuleEditor repo="/r" onSaved={() => undefined} />, cli);
    write("x");
    const check = screen.getByRole("button", { name: "Add Rule" }) as HTMLButtonElement;
    fireEvent.click(check);
    await waitFor(() => expect(check.disabled).toBe(true));
    release();
  });

  it("is the Add Rule dialog: the rule, the files it covers and who it applies to", async () => {
    const cli = fakeCli({ "rules compile --repo /r": exact(), "rules set --repo /r --personal --dry-run": saved, "rules set --repo /r --personal": saved });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" onSaved={onSaved} />, cli);
    const dialog = screen.getByRole("dialog", { name: "Add Rule" });
    expect(within(dialog).getByText("The selected model compiles your rule. History preview uses recorded facts only.")).toBeTruthy();
    expect(within(dialog).getByText("Paths or patterns, separated by commas.")).toBeTruthy();
    expect(within(dialog).queryByText(/Commit both rule files together/)).toBeNull();
    const scope = within(dialog).getByRole("combobox", { name: "Applies to" });
    expect(scope.textContent).toBe("This Repository");
    fireEvent.pointerDown(scope, { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Only Me" }));
    write("Ask before deleting files");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    expect(await within(dialog).findByText("Review Change")).toBeTruthy();
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    fireEvent.click(within(dialog).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(cli.argsOf()).toEqual(["rules compile --repo /r", "rules set --repo /r --personal --dry-run", "rules set --repo /r --personal"]);
  });

  it.each([["exact", exact()], ["judged", judged]])("keeps Warn selected and saves it for a new %s rule", async (_, compiled) => {
    const cli = fakeCli({ "rules compile --repo /r": compiled, "rules set --repo /r --dry-run": saved, "rules set --repo /r": saved });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" onSaved={onSaved} />, cli);
    const action = within(screen.getByRole("radiogroup", { name: "When broken" }));
    const warning = action.getByRole("radio", { name: "Warn" });
    expect(action.queryByRole("radio", { name: "Ask Me" })).toBeNull();
    expect(action.getAllByRole("radio").map((choice) => choice.textContent)).toEqual(["Warn", "Ask", "Block", "Approval Required"]);
    for (const name of ["Block", "Approval Required"]) {
      const choice = action.getByRole<HTMLButtonElement>("radio", { name });
      expect(choice.disabled).toBe(true);
      fireEvent.click(choice);
    }
    fireEvent.keyDown(warning, { key: "ArrowRight" });
    expect(action.getByRole("radio", { name: "Ask" }).getAttribute("aria-checked")).toBe("true");
    fireEvent.keyDown(action.getByRole("radio", { name: "Ask" }), { key: "ArrowLeft" });
    expect(warning.getAttribute("aria-checked")).toBe("true");
    write("Don't change example-backend");
    fireEvent.click(screen.getByRole("button", { name: "Add Rule" }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(cli.calls.slice(1).map((call) => JSON.parse(call.stdin ?? "{}").on_violation)).toEqual(["warn", "warn"]);
  });

  it("previews explicit MCP scope and saves Ask only after confirmation", async () => {
    const history = {
      status: "replayed", message: "Recorded actions", window: { from: "2026-12-01", days: 7 }, until: "2026-12-07",
      replayable: 24, not_replayable: { total: 1 }, matched: 0, days: [], in_scope: 3, undecided: 3,
      diff: { compared: false, scope_compared: 24, previous_in_scope: 9 },
    };
    const cli = fakeCli({
      "rules compile --repo /r": { lines: [doc({ method: "judged", check: { engine: "judge" }, history })] },
      "rules set --repo /r --dry-run": saved, "rules set --repo /r": saved,
    });
    renderWith(<RuleEditor repo="/r" id="review" initialText="Review deployment" onSaved={vi.fn()} />, cli);
    fireEvent.click(screen.getByRole("radio", { name: "Ask" }));
    expect(screen.getByText(/agent may review/i)).toBeTruthy();
    fireEvent.click(screen.getByRole("switch", { name: "Limit to one MCP operation" }));
    const edit = screen.getByRole<HTMLButtonElement>("button", { name: "Edit Rule" });
    expect(edit.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("MCP server"), { target: { value: "ops" } });
    fireEvent.change(screen.getByLabelText("Operation"), { target: { value: "deploy" } });
    fireEvent.click(edit);
    expect(await screen.findByText(/9 before, 3 proposed/)).toBeTruthy();
    expect(screen.getByText(/3 unknown/)).toBeTruthy();
    expect(screen.queryByText(/matched none/)).toBeNull();
    const confirm = await screen.findByRole("button", { name: "Confirm" });
    expect(cli.argsOf()).toEqual(["rules compile --repo /r", "rules set --repo /r --dry-run"]);
    fireEvent.click(confirm);
    await waitFor(() => expect(cli.calls).toHaveLength(3));
    for (const call of cli.calls) {
      const input = JSON.parse(call.stdin ?? "{}");
      expect(input.scope).toEqual({ paths: [], selector: { version: 1, server: "ops", operation: "deploy" } });
      if (call.args[1] === "set") expect(input.on_violation).toBe("acknowledge");
    }
  });

  it("requires an explicit Ask before checking a typed transfer", async () => {
    const textCheck = { lines: [doc({ method: "judged", model: "unused-model", explanation: "Judge an unrelated action",
      check: { engine: "judge" }, examples: [{ action: "Edit irrelevant.txt", expect: "block" }] })] };
    const cli = fakeCli({ "rules compile --repo /r": textCheck, "rules set --repo /r --dry-run": saved });
    renderWith(<RuleEditor repo="/r" initialText="Review transfers" onSaved={vi.fn()} />, cli);
    fireEvent.click(screen.getByRole("switch", { name: "Limit to one MCP operation" }));
    fireEvent.change(screen.getByLabelText("MCP server"), { target: { value: "bank" } });
    fireEvent.change(screen.getByLabelText("Operation"), { target: { value: "transfer_funds" } });
    fireEvent.click(screen.getByRole("switch", { name: "Check amount and prior payee" }));
    fireEvent.change(screen.getByLabelText("Review above (GBP pence)"), { target: { value: "100000" } });
    const add = screen.getByRole<HTMLButtonElement>("button", { name: "Add Rule" });
    expect(add.disabled).toBe(true);
    expect(screen.getByRole("radio", { name: "Warn" }).getAttribute("aria-checked")).toBe("true");
    expect(cli.calls).toHaveLength(0);
    fireEvent.click(screen.getByRole("radio", { name: "Ask" }));
    expect(screen.getByText(/only in the test fixture/)).toBeTruthy();
    expect(screen.queryByText(/agent may review/i)).toBeNull();
    const files = screen.getByLabelText("Only for these files (optional)");
    for (const paths of ["src/**", "**, src/**"]) {
      fireEvent.change(files, { target: { value: paths } });
      expect(add.disabled).toBe(true);
      expect(screen.getByText(/Transfers have no file path/)).toBeTruthy();
    }
    expect(cli.calls).toHaveLength(0);
    fireEvent.change(files, { target: { value: " ** " } });
    expect(add.disabled).toBe(false);
    fireEvent.change(files, { target: { value: "" } });
    fireEvent.click(add);
    await screen.findByRole("button", { name: "Confirm" });
    expect(screen.getByText("Exact")).toBeTruthy();
    expect(screen.getByText(/above 100000 pence.*new payee/)).toBeTruthy();
    expect(screen.queryByText(/unused-model|Judge an unrelated action|Edit irrelevant.txt/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Wrong?" })).toBeNull();
    expect(JSON.parse(cli.calls.at(-1)?.stdin ?? "{}")).toMatchObject({
      on_violation: "acknowledge",
      scope: { selector: { version: 2, server: "bank", operation: "transfer_funds", review_above_pence: 100000 } },
    });
  });

  it("leaves an existing rule's stored action out of the save", async () => {
    const cli = fakeCli({ "rules compile --repo /r": exact(), "rules set --repo /r --dry-run": saved, "rules set --repo /r": saved });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" id="keep-env" initialText="Never commit .env files" onSaved={onSaved} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Edit Rule" }));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalled());
    expect(cli.calls.slice(1).map((call) => "on_violation" in JSON.parse(call.stdin ?? "{}"))).toEqual([false, false]);
  });

  it("shows the check replayed on recorded history beside its examples, comparing an edit with the saved rule", async () => {
    const withHistory: Reply = {
      lines: [
        doc({
          method: "exact",
          explanation: "Blocks changes to example-backend/**.",
          check: { engine: "cel", expr: 'changed("example-backend/**")' },
          examples: [{ action: "Edit example-backend/src/app.ts", expect: "block" }],
          history: {
            status: "replayed", message: "replayed over 24 recorded actions", window: { from: "2026-12-01T00:00:00Z", days: 7 }, until: "2026-12-07T12:00:00Z",
            replayable: 24, not_replayable: { total: 1 }, matched: 1, not_held_then: 0, days: ["2026-12-05"], counts_only: false,
            matches: [{ at: "2026-12-05T08:33:00Z", action: "Edit example-backend/src/app.ts", held_then: true }],
            diff: { compared: true, newly_held_count: 0, newly_passed_count: 0, marked_real: 0, marked_real_passed_count: 0, evidence: "no recorded evidence for this rule" },
          },
        }),
      ],
    };
    const cli = fakeCli({ "rules compile --repo /r": withHistory, "rules set --repo /r --personal --dry-run": saved });
    renderWith(<RuleEditor repo="/r" id="keep-backend" initialText="Don't change example-backend" personal onSaved={vi.fn()} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Edit Rule" }));
    expect(await screen.findByText("On Recorded History")).toBeTruthy();
    expect(screen.getByText("2026-12-01 to 2026-12-07: 24 replayable recorded actions, 1 not replayable.")).toBeTruthy();
    expect(screen.getByText("Actions you marked real for this rule: no recorded evidence for this rule.")).toBeTruthy();
    expect(screen.getByText(/2026-12-05 08:33 Edit example-backend\/src\/app.ts \(held at the time\)/)).toBeTruthy();
    expect(JSON.parse(cli.calls[0]?.stdin ?? "{}").replaces).toEqual({ id: "keep-backend", personal: true });
    // The replay is shown, not saved.
    await screen.findByRole("button", { name: "Confirm" });
    expect(JSON.parse(cli.calls[1]?.stdin ?? "{}").compiled).not.toHaveProperty("history");
  });

  it("edits a rule where it lives, and offers Delete… on the dialog's leading edge", () => {
    const onDelete = vi.fn();
    renderWith(<RuleEditor repo="/r" id="ask" initialText="Ask before deleting files" personal onDelete={onDelete} onSaved={vi.fn()} />, fakeCli({}));
    const dialog = screen.getByRole("dialog", { name: "Edit Rule" });
    expect((within(dialog).getByRole("combobox", { name: "Applies to" }) as HTMLButtonElement).disabled).toBe(true);
    expect(within(dialog).getByRole("combobox", { name: "Applies to" }).textContent).toBe("Only Me");
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete…" }));
    expect(onDelete).toHaveBeenCalled();
  });

  it("explains a workflow reminder while its words are unchanged", () => {
    renderWith(<RuleEditor repo="/r" id="plan" initialText="Plan before coding" reminder onSaved={vi.fn()} />, fakeCli({}));
    const dialog = screen.getByRole("dialog", { name: "Edit Rule" });
    expect(within(dialog).getByText(WORKFLOW_REMINDER)).toBeTruthy();
    // New words are classified again, so the reminder's explanation no longer applies.
    write("Plan before coding, and list the steps");
    expect(within(dialog).queryByText(WORKFLOW_REMINDER)).toBeNull();
    expect(within(dialog).getByText("The selected model compiles your rule. History preview uses recorded facts only.")).toBeTruthy();
  });
});


const proposed = {
  model: "configured-model",
  method: "exact",
  explanation: "Blocks changes to all scoped source files.",
  check: { engine: "cel", expr: 'changed("src/**")' },
  examples: [{ action: "Edit src/main.ts", expect: "block" }],
};
const candidate = {
  id: "scoped-rule",
  expected_revision: "revision-before-preview",
  rule: { text: "Keep the complete original rule text, including its final condition.", paths: ["src/**", "lib/**"], status: "active", owner: "developer", on_violation: "block", reference: "team-guide" },
  current: { method: "judged", explanation: "Previously asked for confirmation." },
  compiled: proposed,
};
const preview: Reply = { lines: [ev("result", { ok: true, ...proposed, candidate })] };
const compileReference = "rules compile --progress --repo /r";

describe("RuleEditor recompile", () => {
  it("shows the full scoped original and applies exactly the preview without compiling again", async () => {
    const cli = fakeCli({ [compileReference]: preview, "rules set --repo /r --personal --dry-run": saved, "rules set --repo /r --personal": saved });
    const onSaved = vi.fn();
    renderWith(<RuleEditor repo="/r" id="scoped-rule" initialText="Truncated list label" recompile personal onSaved={onSaved} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Recheck Rule" }));
    await screen.findByText(proposed.explanation);
    const words = screen.getByLabelText("Rule") as HTMLTextAreaElement;
    const paths = screen.getByLabelText("Only for these files (optional)") as HTMLInputElement;
    expect(words.value).toBe(candidate.rule.text);
    expect(words.readOnly).toBe(true);
    expect(paths.value).toBe("src/**, lib/**");
    expect(paths.readOnly).toBe(true);
    const action = within(screen.getByRole("radiogroup", { name: "When broken" }));
    expect(action.getByRole("radio", { name: "Block" }).getAttribute("aria-checked")).toBe("true");
    expect(action.getByRole<HTMLButtonElement>("radio", { name: "Block" }).disabled).toBe(true);
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalledOnce());
    expect(cli.argsOf()).toEqual([compileReference, "rules set --repo /r --personal --dry-run", "rules set --repo /r --personal"]);
    expect(JSON.parse(cli.calls[0]?.stdin ?? "{}")).toEqual({ rule: { id: "scoped-rule", personal: true }, feedback: [] });
    expect(cli.calls.slice(1).map(call => JSON.parse(call.stdin ?? "{}"))).toEqual([{ id: "scoped-rule", recompile: candidate }, { id: "scoped-rule", recompile: candidate }]);
  });

  it("restores a completed preview after navigating away without another compile", async () => {
    const cli = fakeCli({ [compileReference]: preview });
    const release = cli.hold(compileReference);
    function Navigation() {
      const [visible, setVisible] = useState(true);
      return <><button onClick={() => setVisible(v => !v)}>Navigate preview</button>{visible && <RuleEditor repo="/r" id="scoped-rule" recompile onSaved={vi.fn()} />}</>;
    }
    renderWith(<Navigation />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Recheck Rule" }));
    await screen.findByRole("button", { name: "Cancel compilation" });
    fireEvent.click(screen.getByRole("button", { name: "Navigate preview", hidden: true }));
    await act(async () => { release(); });
    fireEvent.click(screen.getByRole("button", { name: "Navigate preview", hidden: true }));
    await screen.findByText(proposed.explanation);
    expect((screen.getByLabelText("Rule") as HTMLTextAreaElement).value).toBe(candidate.rule.text);
    expect((screen.getByRole("button", { name: "Recheck Rule" }) as HTMLButtonElement).disabled).toBe(false);
    expect(cli.argsOf()).toEqual([compileReference]);
  });

  it("cannot confirm when an older CLI returns a check without a candidate", async () => {
    const cli = fakeCli({ [compileReference]: exact() });
    renderWith(<RuleEditor repo="/r" id="scoped-rule" recompile onSaved={vi.fn()} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Recheck Rule" }));
    expect((await screen.findByRole("alert")).textContent).toContain("newer OpenBox");
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
    expect(cli.argsOf()).toEqual([compileReference]);
  });

  it("keeps a failed recompile unapplyable and clears its error after a successful retry", async () => {
    const cli = fakeCli({ [compileReference]: [modelOff, preview], "rules set --repo /r --dry-run": saved });
    renderWith(<RuleEditor repo="/r" id="scoped-rule" recompile onSaved={vi.fn()} />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Recheck Rule" }));
    await waitFor(() => expect(screen.getAllByRole("alert").some(alert => alert.textContent?.includes("selected model is not available"))).toBe(true));
    expect((screen.getByRole("button", { name: "Recheck Rule" }) as HTMLButtonElement).disabled).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Recheck Rule" }));
    await screen.findByText(proposed.explanation);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(await screen.findByRole("button", { name: "Confirm" })).toBeTruthy();
  });

});
