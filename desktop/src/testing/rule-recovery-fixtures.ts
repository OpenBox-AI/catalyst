// Visual acceptance fixtures only. No real rule files or providers are used.
import type { CliTransport } from "../cli/bridge";

const line = (body: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...body });
const source = "/workspace/openbox/.openbox/constraints.yaml";
const exact = { model: "fixture-model", method: "exact", explanation: "Blocks writes to protected files.", check: { engine: "cel", expr: 'changed("src/legacy/**")' }, examples: [{ action: "Edit src/legacy/api.ts", expect: "block", got: "block", agrees: true }, { action: "Edit src/new/api.ts", expect: "allow", got: "allow", agrees: true }] };
const candidate = { id: "legacy-files", expected_revision: "fixture-revision", rule: { text: "Never change legacy files", paths: ["src/legacy/**"], status: "active", owner: "repository", on_violation: "block", reference: "" }, current: { method: "judged", explanation: "The model asks you." }, compiled: exact };

export function ruleRecoveryTransport(fallback: CliTransport, scenario: string | null): CliTransport {
  if (!scenario) return fallback;
  const instructionHash = "7110cb5663b5e7db52d9888e1fa3865d35414bcf22dffdc86976a0a114565a79";
  const suggested = { mode: "enforcement", moment: "", scope: "all", commands: [] as string[], chosen_by: "suggested", reconfirm: false, states_prohibition: true, text_hash: instructionHash, scope_review: true, about: [] as string[], suggested_about: ["change src/legacy/**", "read src/legacy/**"] };
  let mode = suggested;
  let recovered = false;
  let applied = false;
  return {
    async run(args, input, onLine, signal) {
      const key = args.join(" ");
      if (key === "lms status") { onLine(line({ available: true, compilation: { provider: "claude-code", model: "fixture-model", effort: "high" } })); return { code: 0, stderr: "" }; }
      if (key === "rules show --local --repo /workspace/openbox") {
        const row = (id: string, instruction: string, method: string, authority = "repo") => ({ rule_uid: id, label: id, status: "active", instruction, method, authority, ...(method === "judged" ? mode : {}), scope_type: authority, source_file: source, trigger: { paths: ["src/legacy/**"] } });
        onLine(line({ mode: "standalone", repo: "/workspace/openbox", agent_id: "", files: [], suppressions: [], rules: [row("branch-base", "Start new work from the desktop branch", recovered ? "exact" : "uncompiled"), row("legacy-files", "Never change legacy files", applied ? "exact" : "judged"), row("test-before-commit", "Run tests before creating a commit", "uncompiled", "personal")] }));
        return { code: 0, stderr: "" };
      }
      if (key.startsWith("rules mode legacy-files ") && !applied) {
        const values = args.slice(3);
        if (values[values.indexOf("--expected-text-hash") + 1] !== instructionHash) return { code: 1, stderr: "The rule text changed." };
        if (values.includes("--suggested")) mode = suggested;
        else if (values[0] === "reminder") {
          const when = values[values.indexOf("--when") + 1];
          if (when !== "every-prompt" && when !== "first-change") return { code: 2, stderr: "Choose a reminder moment." };
          mode = { ...suggested, mode: "reminder", moment: when.replace("-", "_"), scope: "", chosen_by: "developer" };
        } else if (values[0] === "enforcement") {
          mode = { ...suggested, scope: values.includes("--changes-only") ? "changes" : "all", chosen_by: "developer" };
        } else return { code: 2, stderr: "Choose a rule mode." };
        onLine(line({ id: "legacy-files", ...mode }));
        return { code: 0, stderr: "" };
      }
      if (key.startsWith("rules scope legacy-files ") && !applied) {
        const about = args.flatMap((arg, i) => (args[i - 1] === "--about" ? [arg] : []));
        if (!about.length) return { code: 2, stderr: "Say what the rule is about." };
        if (args.includes("--preview")) {
          onLine(line({ rule: "repo:legacy-files", about, preview: { checked: "Change src/legacy/example", skipped: "Change README.md", unmatched: [] } }));
          return { code: 0, stderr: "" };
        }
        mode = { ...suggested, chosen_by: "developer", about };
        onLine(line({ id: "legacy-files", ...mode }));
        return { code: 0, stderr: "" };
      }
      if (key.startsWith("rules compile")) {
        const batch = args.includes("--all");
        const state = scenario === "retrying" ? "retrying" : scenario === "waiting" ? "waiting" : "compiling";
        onLine(line({ event: "compilation", kind: "rule_compilation", id: batch ? "branch-base" : "legacy-files", file: source, model: "claude-code / fixture-model", progress: { state, requests: 1, retries: state === "retrying" ? 1 : 0, elapsed_ms: 60000 } }));
        if (["waiting", "running", "retrying"].includes(scenario)) {
          await new Promise<void>(resolve => { if (signal?.aborted) resolve(); else signal?.addEventListener("abort", () => resolve(), { once: true }); });
        }
        if (batch) {
          recovered = !signal?.aborted;
          const failed = scenario !== "success" && !signal?.aborted;
          onLine(line({ event: "result", kind: "rule_compilation", ok: !failed && !signal?.aborted, cancelled: !!signal?.aborted, model: "fixture-model", remaining_unchecked: signal?.aborted ? 2 : failed ? 1 : 0, files: [{ file: source, compiled: signal?.aborted ? [] : ["branch-base"], failed: failed ? ["test-before-commit: model timeout after the bounded retry; try again when the model is available"] : [], cancelled: signal?.aborted ? ["branch-base", "test-before-commit"] : [], remaining_unchecked: signal?.aborted ? 2 : failed ? 1 : 0 }] }));
          return { code: failed || signal?.aborted ? 1 : 0, stderr: "" };
        }
        if (signal?.aborted) return { code: 1, stderr: "Canceled" };
        onLine(line({ ...exact, candidate })); return { code: 0, stderr: "" };
      }
      if (key.startsWith("rules set")) {
        const payload = JSON.parse(input ?? "{}");
        if (!payload.recompile) return { code: 1, stderr: "visual fixture only supports selected recompilation" };
        if (!args.includes("--dry-run")) applied = true;
        onLine(line({ id: candidate.id, file: source, lock_file: source.replace(".yaml", ".lock.yaml"), method: "exact", explanation: exact.explanation, examples: exact.examples }));
        return { code: 0, stderr: "" };
      }
      return fallback.run(args, input, onLine, signal);
    },
  };
}
