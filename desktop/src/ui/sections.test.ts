import { describe, expect, it } from "vitest";
import { hooksStateOf, type SessionListEntry, type StatusDoc } from "../cli/types";
import { MOVE_HOOKS_NOTE, NAV_GROUPS, SECTIONS, placeOf, agentsNeedingAttention, attentionLine, firstLine, hooksFact, hooksMoveArgs, hooksNote, projectName, protectedProviders, sessionState, toolState } from "./sections";

const session = (over: Partial<SessionListEntry> = {}): SessionListEntry => ({
  session_id: "s1",
  session_ref: "sref1_x",
  tool: "codex",
  project_root: "/Users/dev/code/api",
  updated_at: "2026-11-20T09:00:00Z",
  goal: { text: "Fix login", status: "active", revision: 1 },
  active_constraints: 0,
  pending_extraction: false,
  pending_question: false,
  ...over,
});

describe("SECTIONS", () => {
  it("keeps every section in shortcut order, each in one of the sidebar's groups or under Settings", () => {
    expect(SECTIONS.map((s) => [s.group, s.label, s.key])).toEqual([
      ["Home", "Overview", "overview"],
      ["Home", "Decisions", "attention"],
      ["Work", "Workspace", "sessions"],
      ["Work", "Activity", "activity"],
      ["Work", "Costs", "finops"],
      ["Policy", "Rules", "rules"],
      ["Policy", "Agents", "protection"],
      ["Settings", "Resources", "resources"],
      ["Settings", "Storage", "storage"],
      ["Settings", "Vault", "vault"],
    ]);
  });

  it("lists the sidebar as Home, Work and Policy, with Resources, Storage and Vault left to Settings", () => {
    expect(NAV_GROUPS.map((g) => [g.name, g.items.map((s) => s.label)])).toEqual([
      ["Home", ["Overview", "Decisions"]],
      ["Work", ["Workspace", "Activity", "Costs"]],
      ["Policy", ["Rules", "Agents"]],
    ]);
    expect(placeOf("vault")).toBe("Settings");
    expect(placeOf("settings")).toBe("Settings");
  });
});

describe("the words for states", () => {
  it("reads where an agent's hooks are, for every agent, and says nothing for a state it does not know", () => {
    expect(hooksStateOf({ governed: false })).toBe("missing");
    expect(hooksStateOf({ governed: false, hooks_state: "managed" })).toBe("missing");
    for (const state of ["managed", "needs_migration", "user_level"] as const) expect(hooksStateOf({ governed: true, hooks_state: state })).toBe(state);
    // An older CLI sends none, or its Codex trust states; a newer one may send a state this app does not know.
    for (const hooks_state of [undefined, "ok", "needs-review", "not-firing", "unknown", "something_new"]) {
      expect(hooksStateOf({ governed: true, hooks_state })).toBeUndefined();
    }
  });

  it("names an agent On, Needs attention while its hooks wait to move, or Off, never Protected", () => {
    expect(toolState({ governed: false })).toEqual({ tone: "gray", label: "Off" });
    expect(toolState({ governed: true, hooks_state: "needs_migration" })).toEqual({ tone: "warn", label: "Needs attention" });
    for (const hooks_state of ["managed", "user_level", undefined, "unknown"]) {
      expect(toolState({ governed: true, hooks_state })).toEqual({ tone: "ok", label: "On" });
    }
  });

  it("never names a governed agent Protected while a pause stands its hooks down", () => {
    for (const hooks_state of ["managed", "needs_migration", "user_level", undefined]) {
      expect(toolState({ governed: true, hooks_state }, "paused")).toEqual({ tone: "warn", label: "Paused" });
      expect(toolState({ governed: true, hooks_state }, "resuming")).toEqual({ tone: "warn", label: "Not resumed yet" });
      for (const changing of ["preparing", "pausing"]) {
        expect(toolState({ governed: true, hooks_state }, changing)).toEqual({ tone: "warn", label: "Changing…" });
      }
    }
    expect(toolState({ governed: false }, "paused")).toEqual({ tone: "gray", label: "Off" });
    // A record that needs recovery suspends no hook: they check, so the agent stays Protected.
    expect(toolState({ governed: true, hooks_state: "managed" }, "recovery_required")).toEqual({ tone: "ok", label: "On" });
  });

  it("lists the agents protected now, none while Catalyst is paused or changing", () => {
    const tools = [
      { provider: "claude-code", installed: true, selected: true, governed: true, hooks_state: "managed" },
      { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" },
      { provider: "muse", installed: true, selected: false, governed: false },
    ];
    expect(protectedProviders({ tools })).toEqual(["claude-code", "codex"]);
    for (const lifecycle of ["paused", "pausing", "resuming"]) expect(protectedProviders({ tools, protection_lifecycle: lifecycle })).toEqual([]);
    expect(protectedProviders(null)).toEqual([]);
  });

  it("says where a protected agent's hooks are, in a fact and in a sentence", () => {
    expect(hooksFact({ governed: true, hooks_state: "managed" })).toBe("Locked");
    expect(hooksFact({ governed: true, hooks_state: "user_level" })).toBe("Not locked");
    expect(hooksFact({ governed: true, hooks_state: "needs_migration" })).toBe("Not locked");
    expect(hooksFact({ governed: true })).toBeNull();
    expect(hooksNote({ provider: "codex", governed: true, hooks_state: "managed" }, "Mac")).toBe("Catalyst’s checks are locked, so agents can’t turn them off.");
    expect(hooksNote({ provider: "codex", governed: true, hooks_state: "needs_migration" }, "Mac")).toBe(MOVE_HOOKS_NOTE);
    // Muse's hooks stay in its own settings, so it is the program they run that has to change.
    expect(hooksNote({ provider: "muse", governed: true, hooks_state: "needs_migration" }, "Mac")).toContain("a copy of Catalyst that an agent could change");
    expect(hooksNote({ provider: "muse", governed: true, hooks_state: "user_level" }, "Mac"))
      .toBe("Muse Code has no administrator-owned settings on this Mac, so its hooks are in your own settings.");
    expect(hooksNote({ provider: "codex", governed: false, hooks_state: "managed" }, "Mac")).toBeNull();
  });

  it("moves an agent's hooks with the command status names, or else the agent's own setup command", () => {
    const status = { health_reasons: [{ code: "provider.codex.hooks_needs_admin_install", severity: "attention", subject: "codex", summary: "move them",
      action: { type: "cli", argv: ["init", "--json", "--provider", "codex", "--standalone"] } }] } as Pick<StatusDoc, "health_reasons">;
    expect(hooksMoveArgs(status, "codex", false)).toEqual(["init", "--provider", "codex", "--standalone"]);
    expect(hooksMoveArgs(status, "claude-code", false)).toEqual(["init", "--provider", "claude-code"]);
    expect(hooksMoveArgs(null, "codex", true)).toEqual(["init", "--provider", "codex", "--standalone"]);
  });

  it("says which agents need attention in one line", () => {
    expect(attentionLine(["Codex"])).toBe("Codex needs attention");
    expect(attentionLine(["Codex", "Claude Code"])).toBe("2 agents need attention");
  });

  it("finds the protected agents whose hooks still have to move, by name", () => {
    const tools = [
      { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" },
      { provider: "claude-code", installed: true, selected: true, governed: true, hooks_state: "managed" },
      { provider: "muse", installed: true, selected: true, governed: true, hooks_state: "user_level" },
    ];
    expect(agentsNeedingAttention({ tools } as unknown as StatusDoc)).toEqual(["Codex"]);
    expect(agentsNeedingAttention(null)).toEqual([]);
  });

  it("badges a session only when its state is not the default", () => {
    expect(sessionState(session())).toBeNull();
    expect(sessionState(session({ pending_question: true, drifted: true }))).toEqual({ tone: "warn", label: "Waiting for you" });
    expect(sessionState(session({ drifted: true }))).toEqual({ tone: "warn", label: "Off goal" });
    expect(sessionState(session({ goal: { text: "x", status: "released", revision: 1 } }))).toEqual({ tone: "gray", label: "Not checking goal" });
    expect(sessionState(session({ goal: { text: "x", status: "complete", revision: 1 } }))).toEqual({ tone: "gray", label: "Done" });
  });

  it("titles a goal with its first line and a project with its folder", () => {
    expect(firstLine("  Fix login  \nthen tests")).toBe("Fix login");
    expect(firstLine("")).toBe("");
    expect(projectName("/Users/dev/code/api/")).toBe("api");
    expect(projectName("")).toBe("");
  });
});
