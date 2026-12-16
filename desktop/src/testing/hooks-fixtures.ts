// Visual acceptance fixtures only: where each agent's OpenBox hooks are, for `?data=fixtures&hooks=<scenario>`.
// No hooks file, administrator prompt or provider is touched.
import type { CliTransport } from "../cli/bridge";

/** The pictures `?hooks=` draws. */
export const HOOKS_SCENARIOS = ["managed", "migrate", "user-level", "needs-admin", "declined"] as const;
export type HooksScenario = (typeof HOOKS_SCENARIOS)[number];

export const hooksScenarioOf = (value: string | null): HooksScenario | null => HOOKS_SCENARIOS.find((s) => s === value) ?? null;

const line = (body: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...body });
const PLAN = "/Users/you/.openbox/admin/plan-hooks.json";

/** The CLI's words when this account cannot approve the hooks install, and when the prompt is declined.
 *  The terminal command the first option names is left out of this copy. */
const NEEDS_ADMIN = "installing OpenBox's hooks for codex needs an administrator: they go in files only an administrator can change, " +
  "so the agent cannot switch them off, and this account cannot approve that here. Ask IT for one of these: an administrator enters " +
  "their name and password at the OpenBox app's install prompt (or runs the setup with you in this terminal), or IT deploys OpenBox's " +
  "managed hook files with your device-management tool (deployments/managed in the OpenBox release). Nothing was changed";
const DECLINED = "the administrator step was declined, so OpenBox's hooks were not installed for codex. " +
  "Nothing was changed; anything installed before keeps working. Run the same command again to retry";

const tool = (provider: string, hooks_state?: string) => ({
  provider, installed: true, selected: hooks_state !== undefined, governed: hooks_state !== undefined, ...(hooks_state ? { hooks_state } : {}),
});

/** Each agent's hook state in a scenario; Codex is left unprotected where its install is what the picture shows. */
function toolsOf(scenario: HooksScenario, moved: boolean) {
  switch (scenario) {
    case "managed":
      return [tool("claude-code", "managed"), tool("codex", "managed"), tool("muse", "managed")];
    case "migrate":
      return [tool("claude-code", "managed"), tool("codex", moved ? "managed" : "needs_migration"), tool("muse", "user_level")];
    case "user-level":
      return [tool("claude-code", "managed"), tool("codex", "managed"), tool("muse", "user_level")];
    default:
      return [tool("claude-code", "managed"), tool("codex"), tool("muse", "user_level")];
  }
}

/** Status's reason, and doctor's finding, for Codex's hooks still in the developer's own settings. */
const MOVE_ARGV = ["init", "--json", "--provider", "codex", "--standalone"];
const moveReason = {
  code: "provider.codex.hooks_needs_admin_install", severity: "attention", subject: "codex",
  summary: "codex's OpenBox hooks are still in your own settings; move them to the administrator-owned file (one administrator prompt)",
  action: { type: "cli", argv: MOVE_ARGV },
};
const moveFinding = {
  id: "hooks.codex_needs_admin_install", severity: "warn", state: "needs_migration", area: "hooks",
  summary: "codex's OpenBox hooks are still in your own ~/.codex/hooks.json, from an older install. Open the OpenBox app to move them " +
    "to the administrator-owned /etc/codex/requirements.toml with one administrator prompt",
  fix: { argv: MOVE_ARGV, needs_admin: false },
};

/**
 * `?hooks=<scenario>` over the fixture CLI: status (and doctor) with each agent's hooks where the scenario puts
 * them, and Codex's `init` answering as the CLI does there: staging the administrator step that moves its hooks
 * (`migrate`; Continue then finishes it and Codex reads administrator-owned), or stopping because this account
 * cannot approve it (`needs-admin`) or the prompt was declined (`declined`).
 */
export function hooksTransport(fallback: CliTransport, scenario: HooksScenario | null, base: Record<string, unknown>): CliTransport {
  if (!scenario) return fallback;
  let moved = false;
  return {
    async run(args, input, onLine, signal) {
      const key = args.join(" ");
      if (key === "status --summary") {
        const waiting = scenario === "migrate" && !moved;
        onLine(line({ ...base, health: waiting ? "warn" : "ok", health_reasons: waiting ? [moveReason] : [], tools: toolsOf(scenario, moved) }));
        return { code: 0, stderr: "" };
      }
      if (key === "doctor" && scenario === "migrate") {
        const passed = { id: "hooks.claude_code", severity: "ok", area: "hooks", summary: "claude-code: administrator-owned" };
        onLine(line({ findings: moved ? [passed] : [moveFinding, passed] }));
        return { code: 0, stderr: "" };
      }
      if (key.startsWith("init --provider codex")) {
        if (scenario === "needs-admin" || scenario === "declined") {
          onLine(line({ event: "error", code: "failed", message: scenario === "needs-admin" ? NEEDS_ADMIN : DECLINED }));
          return { code: 1, stderr: "" };
        }
        onLine(line({ event: "step", name: "managed_hooks", status: "needs_admin", detail: "needs administrator approval", plan: PLAN, tools: ["codex"] }));
        onLine(line({ event: "result", ok: true, pending_admin: true, follow_up: [{ kind: "admin", message: "approve the install of OpenBox's hooks in the administrator-owned settings", plan: PLAN }] }));
        return { code: 0, stderr: "" };
      }
      if (key === `admin-finalize --plan ${PLAN}`) {
        moved = true;
        onLine(line({ event: "result", ok: true, confirmed: true }));
        return { code: 0, stderr: "" };
      }
      return fallback.run(args, input, onLine, signal);
    },
  };
}
