// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { MenuHubContext, createMenuHub } from "../ui/menu";
import { STATUS, doc, ev, fakeCli, fakeShell, inShell, renderWith, sessionList } from "../testing/harness";
import Rules from "./Rules";

const personal = { label: "branch-from-main", status: "active", instruction: "Create a branch from main before a new feature or bug fix.", method: "uncompiled", authority: "personal", source_file: "/fixtures/personal-rules.yaml", scope_type: "personal", trigger: { paths: ["src/**"] } };
const alreadyChecked = { ...personal, label: "checked", instruction: "Preserve compatibility.", authority: "repo", source_file: "/fixtures/repository-rules.yaml", method: "exact" };
const disabled = { ...personal, label: "disabled", instruction: "Disabled rule.", status: "disabled" };
const local = (rules: unknown[]) => ({ lines: [doc({ mode: "standalone", repo: "/r", files: [], rules })] });
const base = {
  status: { lines: [doc(STATUS)] },
  "session list --all": sessionList([{ session_id: "s", session_ref: `sref1_${"c".repeat(64)}`, tool: "codex", project_root: "/r", goal: {} }]),
  "lms status": { lines: [doc({ compilation: { provider: "codex", model: "configured-model", effort: "medium" } })] },
  "rules show --local --repo /r": local([personal, alreadyChecked, disabled]),
  "git-hooks status --repo /r": { lines: [doc({ repository: "/r", hooks_dir: "/r/.git/hooks", ready: false, can_install: true, hooks: ["prepare-commit-msg", "post-commit"].map((name) => ({ name, state: "missing", detail: "Not installed." })) })] },
};
const row = (text: string) => screen.getByText(text).closest('[data-slot="setting-row"]') as HTMLElement;

describe("Rules recovery controls", () => {
  it("rechecks the rules not checked yet through the CLI and refreshes their badges", async () => {
    const cli = fakeCli({ ...base,
      "rules show --local --repo /r": [base["rules show --local --repo /r"], local([{ ...personal, method: "judged" }, alreadyChecked, disabled])],
      "rules compile --all --repo /r": { lines: [ev("result", { ok: true, kind: "rule_compilation", files: [{ file: personal.source_file, compiled: [personal.label], remaining_unchecked: 0 }] })] },
    });
    renderWith(<Rules />, cli);
    await screen.findByText(personal.instruction);
    expect(within(row(personal.instruction)).getByText("Not Ready")).toBeTruthy();
    expect(within(row(disabled.instruction)).getByText("Disabled")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Recheck All" }));
    await screen.findByText("1 compiled · 0 still unchecked");
    await waitFor(() => expect(within(row(personal.instruction)).getByText("AI-judged")).toBeTruthy());
    // With nothing left to check, Recheck All has nothing to do.
    expect((screen.getByRole("button", { name: "Recheck All" }) as HTMLButtonElement).disabled).toBe(true);
    expect(cli.argsOf().filter(args => args.startsWith("rules compile"))).toEqual(["rules compile --all --repo /r"]);
  });

  it("rechecks from File → Recheck All Rules", async () => {
    const cli = fakeCli({ ...base, "rules compile --all --repo /r": { lines: [ev("result", { ok: true, kind: "rule_compilation", files: [] })] } });
    const hub = createMenuHub(() => undefined);
    renderWith(<MenuHubContext.Provider value={hub}><Rules /></MenuHubContext.Provider>, cli);
    await screen.findByText(personal.instruction);
    await waitFor(() => expect((screen.getByRole("button", { name: "Recheck All" }) as HTMLButtonElement).disabled).toBe(false));
    act(() => hub.dispatch("recheck-rules"));
    await waitFor(() => expect(cli.argsOf()).toContain("rules compile --all --repo /r"));
  });

  it("shows a rule's identity and scope in Recheck Rule before starting", async () => {
    const cli = fakeCli(base);
    renderWith(<Rules />, cli);
    await screen.findByText(personal.instruction);
    fireEvent.pointerDown(within(row(personal.instruction)).getByRole("button", { name: "Rule Actions" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: "Recheck" }));
    const dialog = await screen.findByRole("dialog", { name: "Recheck Rule" });
    expect((within(dialog).getByLabelText("Rule") as HTMLTextAreaElement).value).toBe(personal.instruction);
    expect((within(dialog).getByLabelText("Only for these files (optional)") as HTMLInputElement).value).toBe("src/**");
    expect(cli.argsOf().some(args => args.startsWith("rules compile"))).toBe(false);
  });

  it("names the model that checks rules, and its effort, with a way to change it in Settings", async () => {
    const shell = fakeShell();
    renderWith(inShell(<Rules />, shell), fakeCli({ ...base, "lms status": { lines: [doc({ compilation: { provider: "claude-code", model: "claude-opus-5-5", effort: "high" } })] } }));
    expect(await screen.findByText(/^New rules are checked with Claude Opus 5\.5 · Claude Code, High effort\. Jev checks each action against them on this /)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Open Settings" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Change Model" }));
    expect(shell.openSettings).toHaveBeenCalledWith("general");
  });

  it("leaves out an effort the CLI does not report, and names an agent's own default model", async () => {
    renderWith(<Rules />, fakeCli({ ...base, "lms status": { lines: [doc({ compilation: { provider: "codex", model: "default" } })] } }));
    expect(await screen.findByText(/^New rules are checked with Codex's default model\. Jev checks/)).toBeTruthy();
  });

  it("names no checking model while the selection has a problem", async () => {
    renderWith(<Rules />, fakeCli({ ...base, "lms status": { lines: [doc({ compilation: { reason: "Choose a default model in Settings." } })] } }));
    await screen.findByText("Choose a default model in Settings.");
    expect(screen.queryByText(/rules are checked with/i)).toBeNull();
    expect(screen.queryByRole("button", { name: "Change Model" })).toBeNull();
  });

  it("disables Recheck All and says how to fix an unavailable model", async () => {
    const cli = fakeCli({ ...base, "lms status": { lines: [doc({ compilation: { reason: "Choose a default model in Settings." } })] } });
    const shell = fakeShell();
    renderWith(inShell(<Rules />, shell), cli);
    await screen.findByText(personal.instruction);
    expect(await screen.findByText("Choose a default model in Settings.")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Recheck All" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Open Settings" }));
    expect(shell.openSettings).toHaveBeenCalledOnce();
    expect(shell.openSettings).toHaveBeenCalledWith("general");
  });
});
