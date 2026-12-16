import { describe, expect, it } from "vitest";
import { adminPurposeOf, hooksAdminErrorOf } from "./parts";

const ASK = "Ask IT for one of these: an administrator enters their name and password at the OpenBox app's install prompt " +
  "(or runs the setup with you in this terminal), or IT deploys OpenBox's managed hook files with your device-management tool " +
  "(deployments/managed in the OpenBox release). Nothing was changed";

describe("the CLI's answers when installing hooks stops at the administrator step", () => {
  it("reads the agents and the ways IT can install them, wherever the message starts", () => {
    const message = `error: installing OpenBox's hooks for claude-code, codex needs an administrator: they go in files only an administrator can change. ${ASK}`;
    expect(hooksAdminErrorOf(message)).toEqual({
      kind: "needs_admin",
      tools: ["claude-code", "codex"],
      options: [
        "An administrator enters their name and password at the OpenBox app's install prompt (or runs the setup with you in this terminal).",
        "IT deploys OpenBox's managed hook files with your device-management tool (deployments/managed in the OpenBox release).",
      ],
    });
  });

  it("still says an administrator is needed when the message names no options", () => {
    expect(hooksAdminErrorOf("installing OpenBox's hooks for muse needs an administrator: this account cannot approve that here"))
      .toEqual({ kind: "needs_admin", tools: ["muse"], options: [] });
  });

  it("reads a declined prompt, and what did not happen", () => {
    expect(hooksAdminErrorOf("the administrator step was declined, so OpenBox's hooks were not removed for codex. Nothing was changed; anything installed before keeps working. Run the same command again to retry"))
      .toEqual({ kind: "declined", done: "removed", tools: ["codex"] });
  });

  it("leaves every other error alone", () => {
    expect(hooksAdminErrorOf("the administrator step failed: exit status 1. Nothing was changed by OpenBox's own hand")).toBeNull();
    expect(hooksAdminErrorOf("run this from the app, not from an agent")).toBeNull();
  });
});

describe("what an administrator step changes", () => {
  const step = (name: string, plan = "/p.json") => ({ schema_version: 1, event: "step", name, status: "needs_admin", plan });
  it("is the hooks for the managed_hooks step, and the system proxy otherwise", () => {
    expect(adminPurposeOf([step("managed_hooks")])).toBe("hooks");
    expect(adminPurposeOf([step("system PAC")])).toBe("system");
    expect(adminPurposeOf([])).toBe("system");
    // The step whose plan the run asks for decides, as adminPlanOf picks it.
    expect(adminPurposeOf([step("managed_hooks", ""), step("system PAC")])).toBe("system");
  });
});
