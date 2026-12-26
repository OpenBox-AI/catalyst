// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { doc, fail, fakeCli, renderWith } from "../testing/harness";
import CommitStamping from "./commit-stamping";
import { isGitHooks } from "../cli/git-hooks";

const repo = "/Users/dev/project";
const statusKey = `git-hooks status --repo ${repo}`;
const installKey = `git-hooks install --repo ${repo}`;
const identityKey = (provider: string) => `git-hooks status --repo ${repo} --provider ${provider}`;
const state = (ready: boolean) => ({
  repository: repo, hooks_dir: `${repo}/.git/hooks`, ready, can_install: !ready,
  hooks: ["prepare-commit-msg", "post-commit"].map((name) => ({ name, state: ready ? "ready" : "missing", detail: ready ? "Installed and executable." : "Not installed." })),
});
const identity = (provider: string, attribution: Record<string, string>) => ({ lines: [doc({ ...state(true), attribution: { provider, mode: "standalone", ...attribution } })] });
const card = () => screen.getByRole("region", { name: "Link commits to chats" });

describe("commit stamping for a repository", () => {
  it("says Ready when both hooks are installed", async () => {
    renderWith(<CommitStamping repo={repo} providers={[]} />, fakeCli({ [statusKey]: { lines: [doc(state(true))] } }));
    expect(await within(card()).findByText("Ready")).toBeTruthy();
    expect(within(card()).getByText("Adds a note to each commit saying which chat made it.")).toBeTruthy();
    expect(within(card()).queryByRole("button", { name: "Set up" })).toBeNull();
  });

  it("sets up both hooks with one click, without a provider or init, and verifies them", async () => {
    const cli = fakeCli({
      [statusKey]: [{ lines: [doc(state(false))] }, { lines: [doc(state(true))] }],
      [installKey]: { lines: [doc(state(true))] },
    });
    renderWith(<CommitStamping repo={repo} providers={[]} />, cli);
    fireEvent.click(await within(card()).findByRole("button", { name: "Set up" }));
    expect(await within(card()).findByText("Ready")).toBeTruthy();
    expect(cli.argsOf()).toEqual([statusKey, installKey, statusKey]);
  });

  it("reports a failed setup and reads the hooks again", async () => {
    const cli = fakeCli({ [statusKey]: { lines: [doc(state(false))] }, [installKey]: fail("permissions", "Setup could not write hooks.") });
    renderWith(<CommitStamping repo={repo} providers={[]} />, cli);
    fireEvent.click(await within(card()).findByRole("button", { name: "Set up" }));
    await screen.findByText("Setup could not write hooks.");
    await waitFor(() => expect(cli.argsOf().filter((x) => x === statusKey)).toHaveLength(2));
    expect(within(card()).queryByText("Ready")).toBeNull();
  });

  it("keeps a conflicting hook and says why setup is unavailable", async () => {
    const conflict = { ...state(false), can_install: false, hooks: [
      { name: "prepare-commit-msg", state: "conflict", detail: "Existing hook preserved. Use your hook manager to integrate Catalyst." },
      state(false).hooks[1],
    ] };
    renderWith(<CommitStamping repo={repo} providers={[]} />, fakeCli({ [statusKey]: { lines: [doc(conflict)] } }));
    expect(await within(card()).findByText("Needs attention")).toBeTruthy();
    expect(screen.getByText(/Existing hook preserved/)).toBeTruthy();
    expect(within(card()).queryByRole("button", { name: "Set up" })).toBeNull();
  });

  it("shows a failed read, and reads again on Check again without keeping an old success", async () => {
    const cli = fakeCli({ [statusKey]: [fail("unavailable", "Cannot read repository."), { lines: [doc(state(true))] }] });
    renderWith(<CommitStamping repo={repo} providers={[]} />, cli);
    await screen.findByText("Cannot read repository.");
    expect(within(card()).queryByText("Ready")).toBeNull();
    fireEvent.click(within(card()).getByRole("button", { name: "Check again" }));
    expect(await within(card()).findByText("Ready")).toBeTruthy();
  });

  it("names an agent only when it cannot record commits, and never reuses one agent's readiness for another", async () => {
    renderWith(<CommitStamping repo={repo} providers={["claude-code", "codex", "muse"]} />, fakeCli({
      [statusKey]: { lines: [doc(state(true))] },
      [identityKey("claude-code")]: identity("claude-code", { state: "local_ready", detail: "Recorded on this Mac, without cloud verification." }),
      [identityKey("codex")]: identity("codex", { state: "unavailable", detail: "Start a new session to restore local identity." }),
      [identityKey("muse")]: identity("codex", { state: "local_ready", detail: "Recorded on this Mac, without cloud verification." }),
    }));
    expect(await screen.findByText("Start a new session to restore local identity.")).toBeTruthy();
    expect(await screen.findByText(/can’t tell whether Muse Code can record commits/)).toBeTruthy();
    expect(within(card()).getByText("Codex")).toBeTruthy();
    expect(within(card()).queryByText("Claude Code")).toBeNull();
  });

  it("reads the repository it is given, again when it changes", async () => {
    const other = "/Users/dev/other";
    const cli = fakeCli({ [statusKey]: { lines: [doc(state(true))] }, [`git-hooks status --repo ${other}`]: { lines: [doc({ ...state(false), repository: other, hooks_dir: `${other}/.git/hooks` })] } });
    function Switch() {
      const [shown, setShown] = useState(repo);
      return <><button onClick={() => setShown(other)}>Switch</button><CommitStamping repo={shown} providers={[]} /></>;
    }
    renderWith(<Switch />, cli);
    await within(card()).findByText("Ready");
    fireEvent.click(screen.getByText("Switch"));
    expect(await within(card()).findByRole("button", { name: "Set up" })).toBeTruthy();
  });

  it("rejects contradictory or incomplete success documents", () => {
    expect(isGitHooks({ schema_version: 1, ...state(true) })).toBe(true);
    expect(isGitHooks({ schema_version: 1, ...state(false), ready: true })).toBe(false);
    expect(isGitHooks({ schema_version: 1, ...state(true), hooks: [state(true).hooks[0], state(true).hooks[0]] })).toBe(false);
  });

  it("rejects an identity in the wrong state shape", () => {
    const attribution = { provider: "codex", mode: "cloud", state: "cloud_ready", detail: "x" };
    expect(isGitHooks({ schema_version: 1, ...state(true), attribution: { ...attribution, state: "local_ready" } })).toBe(false);
    expect(isGitHooks({ schema_version: 1, ...state(true), attribution: null })).toBe(false);
  });
});
