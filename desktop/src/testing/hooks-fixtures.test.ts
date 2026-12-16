import { describe, expect, it } from "vitest";
import type { CliTransport } from "../cli/bridge";
import { isDoctor, isStatus } from "../cli/types";
import { HOOKS_SCENARIOS, hooksScenarioOf, hooksTransport } from "./hooks-fixtures";

const fallback: CliTransport = { run: async () => ({ code: 1, stderr: "no route" }) };
const STATUS = { cli_version: "1.4.0", cli_path: "/usr/local/bin/openbox", hook_cli_path: "/usr/local/bin/openbox", mode: "standalone", lanes: [], admin_pending: false, counts: { blocked_today: 0, findings_today: 0 }, recent_findings: [] };

async function read(transport: CliTransport, args: string[]): Promise<Record<string, unknown>[]> {
  const lines: string[] = [];
  await transport.run(args, undefined, (l) => lines.push(l));
  return lines.map((l) => JSON.parse(l) as Record<string, unknown>);
}

describe("the hooks fixture scenarios", () => {
  it("names only the scenarios it draws", () => {
    expect(hooksScenarioOf("migrate")).toBe("migrate");
    expect(hooksScenarioOf("firing")).toBeNull();
    expect(hooksScenarioOf(null)).toBeNull();
  });

  it.each(HOOKS_SCENARIOS)("serves a status this app reads for %s", async (scenario) => {
    const [status] = await read(hooksTransport(fallback, scenario, STATUS), ["status", "--summary"]);
    expect(isStatus(status)).toBe(true);
  });

  it("moves Codex's hooks once the administrator step is finalized", async () => {
    const transport = hooksTransport(fallback, "migrate", STATUS);
    const codexOf = async () => ((await read(transport, ["status", "--summary"]))[0]!.tools as { provider: string; hooks_state?: string }[]).find((t) => t.provider === "codex");
    expect((await codexOf())?.hooks_state).toBe("needs_migration");
    const [doctor] = await read(transport, ["doctor"]);
    expect(isDoctor(doctor) && doctor.findings.map((f) => f.id)).toContain("hooks.codex_needs_admin_install");
    const init = await read(transport, ["init", "--provider", "codex", "--standalone"]);
    expect(init[0]).toMatchObject({ event: "step", name: "managed_hooks", status: "needs_admin" });
    await read(transport, ["admin-finalize", "--plan", String(init[0]!.plan)]);
    expect((await codexOf())?.hooks_state).toBe("managed");
  });

  it("answers Codex's install with the CLI's administrator error", async () => {
    const [needs] = await read(hooksTransport(fallback, "needs-admin", STATUS), ["init", "--provider", "codex", "--standalone"]);
    expect(needs).toMatchObject({ event: "error", code: "failed" });
    expect(String(needs!.message)).toMatch(/^installing OpenBox's hooks for codex needs an administrator:/);
    const [declined] = await read(hooksTransport(fallback, "declined", STATUS), ["init", "--provider", "codex"]);
    expect(String(declined!.message)).toMatch(/^the administrator step was declined/);
  });
});
