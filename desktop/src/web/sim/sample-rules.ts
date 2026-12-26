// Sample rules for the tour: each sample repository's .openbox/constraints.yaml plus the developer's
// personal rules, in the CLI's `rules show --local` shape. Adding, editing and removing a rule work
// against this in-memory copy. Every rule is made up.

type Method = "exact" | "judged" | "uncompiled";
/** What a rule does when broken; a seed without one has the CLI's default for its method. */
type OnViolation = "warn" | "acknowledge" | "block" | "approve";
/** How the model classed a checked rule; a seed without one is an action rule. A rule with new
 *  words is not classified until its next check, as the CLI reports it. */
type RuleClass = "action" | "workflow" | "unclear" | "not classified yet";
interface Seed { id: string; text: string; method: Method; paths?: string[]; onViolation?: OnViolation; explanation?: string; expr?: string; personal?: boolean; ruleClass?: RuleClass; probation?: SeedProbation }

/** A rule in probation, with the figures `rules show --local` reports for it. */
interface SeedProbation {
  evaluated: number;
  actions: { id: string; at: string; tool: string; confirmed_real?: boolean }[];
}

/** Shown as the personal rules' source; the app names the real file itself. */
const PERSONAL_SOURCE = "Personal rules";
/** An uncompiled rule has no explanation yet; the app's badge already says it is not checked. */
const NOT_CHECKED = "";

const PERSONAL: Seed[] = [
  { id: "ask-before-deleting-files", text: "Ask before deleting files", method: "judged", personal: true, onViolation: "acknowledge",
    explanation: "Your configured model reads each delete and asks you when it is not clearly part of the task." },
  { id: "run-tests-before-commit", text: "Run the tests before creating a commit", method: "judged", personal: true, onViolation: "warn", ruleClass: "workflow",
    explanation: "Your configured model checks the session ran the project's tests since the last change before a commit." },
  { id: "no-force-push", text: "Never force push", method: "exact", personal: true, expr: 'command.matches("git push .*(--force|-f)( |$)")',
    explanation: "Blocks git push with --force or -f." },
];

const REPOS: Record<string, Seed[]> = {
  "/workspace/openbox": [
    { id: "keep-legacy-api-frozen", text: "Never change files under src/legacy", method: "exact", paths: ["src/legacy/**"], expr: 'changed("src/legacy/**")',
      explanation: "Blocks any write to a file under src/legacy." },
    { id: "migrations-need-review", text: "Database migrations must be reviewed by a person before they run", method: "judged", paths: ["migrations/**"], onViolation: "acknowledge",
      explanation: "Your configured model asks you before a migration is applied." },
    { id: "start-from-desktop-branch", text: "Start new work from the feat/desktop-app branch", method: "uncompiled", onViolation: "warn", explanation: NOT_CHECKED },
  ],
  "/workspace/billing-api": [
    { id: "no-prod-credentials", text: "Never read production credentials", method: "exact", paths: ["config/prod.env", "secrets/**"], expr: 'read("config/prod.env") || read("secrets/**")',
      explanation: "Blocks reading config/prod.env and anything under secrets." },
    { id: "money-in-integer-cents", text: "Store money as integer cents, never floats", method: "judged", paths: ["src/**/*.ts"], onViolation: "warn",
      explanation: "Your configured model flags float arithmetic on amounts and tells you; it does not block." },
    { id: "keep-handlers-small", text: "Keep HTTP handlers under 50 lines", method: "uncompiled", paths: ["src/handlers/**"], explanation: NOT_CHECKED },
    { id: "never-edit-generated-client", text: "Never edit the generated API client", method: "exact", paths: ["src/generated/**"], expr: 'changed("src/generated/**")',
      explanation: "Blocks writes under src/generated; regenerate the client instead.",
      probation: { evaluated: 23, actions: [{ id: "inv-sample-generated-1", at: "2026-12-05T10:12:00Z", tool: "Edit" }] } },
  ],
  "/workspace/developer-portal": [
    { id: "docs-link-public-pages", text: "Link to docs.openbox.ai instead of copying its pages", method: "judged", paths: ["content/**"], onViolation: "warn",
      explanation: "Your configured model flags pasted copies of public documentation." },
    { id: "no-new-dependencies", text: "Don't add npm dependencies without asking", method: "exact", paths: ["package.json"], onViolation: "approve", expr: 'changed("package.json") && diff.adds("dependencies")',
      explanation: "Blocks a change that adds an entry under dependencies in package.json." },
  ],
  "/workspace/desktop-app": [
    { id: "shadcn-components-stock", text: "Never edit the stock shadcn components", method: "exact", paths: ["src/components/ui/**"], expr: 'changed("src/components/ui/**")',
      explanation: "Blocks writes under src/components/ui; screens wrap them instead." },
    { id: "no-literal-colours", text: "Use design-system tokens, never literal colours", method: "judged", paths: ["src/**/*.tsx", "src/**/*.css"], onViolation: "warn",
      explanation: "Your configured model flags hex or rgb colours in screens and stylesheets." },
  ],
};

/** A recheck's proposal, in the shape `rules compile --progress` reports and `rules set` applies. */
interface Candidate {
  id: string;
  expected_revision: string;
  rule: { text: string; paths: string[] | null; status: string; owner: string; on_violation: string; reference: string };
  current: { method: string; explanation: string };
  compiled: Record<string, unknown>;
}

const line = (body: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...body });
const slug = (text: string) => text.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, "").slice(0, 48) || "rule";
const repoFile = (repo: string) => `${repo}/.openbox/constraints.yaml`;

/** The action a rule runs with, as the CLI reports it: its own, else the default for its method;
 *  an AI-judged rule never blocks, so a written block or approve runs as acknowledge. */
function inForce(seed: Seed): OnViolation {
  const action = seed.onViolation ?? (seed.method === "exact" ? "block" : "acknowledge");
  return seed.method === "judged" && (action === "block" || action === "approve") ? "acknowledge" : action;
}

/** The figures of a rule in probation, worded as the CLI words them: a sample week, the whole retained window. */
function probationRow(p: SeedProbation) {
  const confirmed = p.actions.filter((a) => a.confirmed_real).length;
  const offer = p.evaluated >= 20 && confirmed === p.actions.length;
  return {
    measured: true, evaluated: p.evaluated, would_have_stopped: p.actions.length, confirmed_real: confirmed, not_checked: 0,
    since: "2026-11-30T09:00:00Z", retained_days: 7, offer, reminder: !offer, actions: p.actions,
    text: `in probation; evaluated ${p.evaluated} times, would have stopped ${p.actions.length}${confirmed > 0 ? ` (${confirmed} confirmed real)` : ""}`,
  };
}

function row(seed: Seed, repo: string) {
  const authority = seed.personal ? "personal" : "repo";
  return {
    ...(seed.probation ? { probation: probationRow(seed.probation) } : {}),
    rule_uid: seed.method === "uncompiled" ? "" : `ru_${seed.id}`, rule_revision_uid: `rr_${seed.id}`, status_revision_uid: `rs_${seed.id}`,
    scope_type: authority, scope_ref: seed.personal ? "you" : repo, label: seed.id, status: seed.probation ? "probation" : "active", instruction: seed.text,
    trigger: seed.paths ? { paths: seed.paths } : null, check: seed.expr ? { engine: "cel", expr: seed.expr } : null,
    check_kind: seed.method === "exact" ? "cel" : seed.method === "judged" ? "model" : "", on_violation: inForce(seed), on_violation_written: seed.onViolation ?? "",
    on_timeout: "allow", reason_policy: "", owner: seed.personal ? "you" : "repository", reference: "",
    source_file: seed.personal ? PERSONAL_SOURCE : repoFile(repo), authority, method: seed.method, explanation: seed.explanation ?? "", corrected_by: null,
    class: seed.method === "uncompiled" ? "not classified yet" : seed.ruleClass ?? "action",
  };
}

/** How OpenBox would check a draft: an exact check when a prohibition names files, the configured model otherwise. */
function compiled(text: string, paths: string[]) {
  const exact = paths.length > 0 && /never|don't|do not|\bno\b/i.test(text);
  const target = (paths[0] ?? "src/app.ts").replace("**", "index.ts").replace("*", "file");
  return {
    model: "claude-code / claude-sonnet-5-5", method: exact ? "exact" : "judged",
    explanation: exact ? `Blocks writes to ${paths.join(", ")}.` : "Your configured model reads each matching action and asks you when it breaks the rule.",
    ...(exact ? { check: { engine: "cel", expr: paths.map((p) => `changed("${p}")`).join(" || ") } } : {}),
    examples: [
      { action: `Edit ${target}`, expect: "block", got: "block", agrees: true },
      { action: "Edit README.md", expect: "allow", got: "allow", agrees: true },
    ],
  };
}

const repoOf = (args: string[]) => (args.includes("--repo") ? args[args.indexOf("--repo") + 1]! : "/workspace/openbox");

/** One simulated Mac's rules: its own copy of the sample rules (none on a Mac with no history), which
 *  adding, editing and removing a rule change. The returned answerer takes a `rules` or `lms status`
 *  command, and gives undefined for any other. */
export function sampleRules(history = true): (args: string[], stdin: string | undefined) => string[] | undefined {
  // Each simulated Mac changes its own copy, a rule's probation figures included.
  const copy = (s: Seed): Seed => ({ ...s, ...(s.probation ? { probation: { ...s.probation, actions: s.probation.actions.map((a) => ({ ...a })) } } : {}) });
  const personal = history ? PERSONAL.map(copy) : [];
  const repos: Record<string, Seed[]> = history ? Object.fromEntries(Object.entries(REPOS).map(([repo, list]) => [repo, list.map(copy)])) : {};
  return (args, stdin) => answer(personal, repos, args, stdin);
}

function answer(personal: Seed[], repos: Record<string, Seed[]>, args: string[], stdin: string | undefined): string[] | undefined {
  if (args.join(" ") === "lms status") return [line({ available: true, compilation: { provider: "claude-code", model: "claude-sonnet-5-5", effort: "default" } })];
  if (args[0] !== "rules") return undefined;
  const repo = repoOf(args);
  const list = (repos[repo] ??= []);
  if (args[1] === "mode" || args[1] === "scope") {
    // Lasting choices require the protected signer on the developer's machine.
    return [line({ event: "error", code: "confirmation_required", message: "Open the desktop app to confirm a lasting rule choice.", exit_code: 1 })];
  }
  if (args[1] === "show" && args.includes("--local")) {
    return [line({ mode: "standalone", repo, agent_id: "", files: [{ path: repoFile(repo) }], suppressions: [],
      rules: [...list.map((s) => row(s, repo)), ...personal.map((s) => row(s, repo))] })];
  }
  const input = (stdin ? JSON.parse(stdin) : {}) as { id?: string; text?: string; scope?: { paths?: string[] }; on_violation?: OnViolation; remove?: boolean; compiled?: { method?: Method; explanation?: string; check?: { expr?: string } }; rule?: { id?: string; personal?: boolean }; recompile?: Candidate };
  // A recheck of one saved rule: its new check, with the rule as its file says it, to apply as is.
  if (args[1] === "compile" && args.includes("--progress")) {
    const seed = (input.rule?.personal ? personal : list).find((s) => s.id === input.rule?.id);
    if (!seed) return [line({ event: "error", code: "not_found", message: `no rule ${input.rule?.id ?? ""}`, exit_code: 1 })];
    const check = compiled(seed.text, seed.paths ?? []);
    const candidate: Candidate = {
      id: seed.id, expected_revision: `rev-${seed.id}`,
      rule: { text: seed.text, paths: seed.paths ?? null, status: "active", owner: seed.personal ? "you" : "repository", on_violation: seed.onViolation ?? "", reference: "" },
      current: { method: seed.method, explanation: seed.explanation ?? "" }, compiled: check,
    };
    return [line({ event: "result", ok: true, ...check, candidate })];
  }
  if (args[1] === "compile") return [line(compiled(input.text ?? "", input.scope?.paths ?? []))];
  // Arming takes a rule out of probation; confirming marks one action it would have stopped as real.
  if (args[1] === "arm" || args[1] === "confirm-real") {
    const positional = args.slice(2).filter((a, i, all) => !a.startsWith("-") && all[i - 1] !== "--repo");
    const seed = (args.includes("--personal") ? personal : list).find((s) => s.id === positional[0]);
    if (!seed?.probation) return [line({ event: "error", code: "failed", message: `rule ${positional[0] ?? ""} is not in probation`, exit_code: 1 })];
    if (args[1] === "arm") {
      delete seed.probation;
      return [line({ id: seed.id, status: "active", text: `OpenBox: rule ${seed.id} is armed.` })];
    }
    const action = seed.probation.actions.find((a) => a.id === positional[1]);
    if (!action) return [line({ event: "error", code: "failed", message: `no action ${positional[1] ?? ""} that rule ${seed.id} would have stopped`, exit_code: 1 })];
    action.confirmed_real = true;
    return [line({ id: seed.id, action: action.id, text: "OpenBox: confirmed." })];
  }
  if (args[1] === "set") {
    const mine = args.includes("--personal");
    const target = mine ? personal : list;
    // A personal rule's file is left for the app to name.
    const file = mine ? {} : { file: repoFile(repo), lock_file: repoFile(repo).replace(".yaml", ".lock.yaml") };
    if (input.remove) {
      const at = target.findIndex((s) => s.id === input.id);
      if (at >= 0 && !args.includes("--dry-run")) target.splice(at, 1);
      return [line({ id: input.id, removed: true, ...file })];
    }
    // Applying a recheck changes only the check; a block or approve rule that becomes AI-judged
    // writes acknowledge, the action that runs, as the CLI does.
    if (input.recompile) {
      const at = target.findIndex((s) => s.id === input.id);
      const old = target[at];
      if (!old) return [line({ event: "error", code: "not_found", message: `no rule ${input.id ?? ""}`, exit_code: 1 })];
      const c = input.recompile.compiled as { method?: Method; explanation?: string; check?: { expr?: string } };
      const method = c.method ?? old.method;
      const next: Seed = { ...old, method, explanation: c.explanation ?? old.explanation, expr: c.check?.expr,
        onViolation: method === "judged" && (old.onViolation === "block" || old.onViolation === "approve") ? "acknowledge" : old.onViolation };
      if (!args.includes("--dry-run")) target[at] = next;
      return [line({ id: next.id, method: next.method, explanation: next.explanation, ...file })];
    }
    // Left out, a rule keeps its own action, as the CLI does, except that an AI-judged save of a
    // rule whose file says block or approve writes acknowledge, the action that runs.
    const before = input.id ? target.find((s) => s.id === input.id) : undefined;
    const method = input.compiled?.method ?? "uncompiled";
    const kept = before?.onViolation;
    const seed: Seed = {
      id: input.id ?? slug(input.text ?? ""), text: input.text ?? "", paths: input.scope?.paths, personal: mine,
      onViolation: input.on_violation ?? (method === "judged" && (kept === "block" || kept === "approve") ? "acknowledge" : kept),
      method, explanation: input.compiled?.explanation ?? NOT_CHECKED, expr: input.compiled?.check?.expr,
      ruleClass: before && before.text === input.text ? before.ruleClass : "not classified yet",
      // An edit keeps the rule in probation, as the CLI keeps its status; new words restart its count.
      ...(before?.probation ? { probation: before.text === input.text ? before.probation : { evaluated: 0, actions: [] } } : {}),
    };
    if (seed.method === "judged" && (seed.onViolation === "block" || seed.onViolation === "approve")) {
      return [line({ event: "error", code: "invalid_rule", message: `an AI-judged rule cannot ${seed.onViolation === "block" ? "block" : "require approval"}; use warn or acknowledge`, exit_code: 1 })];
    }
    const rule_file = [`- id: ${seed.id}`, `  text: ${seed.text}`, ...(seed.paths ? [`  paths: [${seed.paths.join(", ")}]`] : []), ...(seed.onViolation ? [`  on_violation: ${seed.onViolation}`] : [])].join("\n");
    if (!args.includes("--dry-run")) {
      const at = target.findIndex((s) => s.id === seed.id);
      if (at >= 0) target[at] = seed; else target.push(seed);
    }
    return [line({ id: seed.id, method: seed.method, explanation: seed.explanation, rule_file, ...file })];
  }
  return undefined;
}
