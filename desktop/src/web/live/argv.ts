// The live web bridge refuses exactly what the desktop's Rust bridge refuses (src-tauri/src/argv.rs).
// The allow-list contract (src/testing/cli-allow-list.json, generated from argv.rs) and its JS mirror
// `allowListRefusal` cover verb paths, flag names, switches, closed value sets and required flags; this
// module adds what the contract leaves to Rust: patterned flag values, each verb's positional check,
// which verbs change state, and the canonical argv the CLI receives (verb path, `--json`, flags in the
// order given, then positionals, because the CLI's flag parser stops at the first positional).
// `argv.test.ts` keeps CHECKS paired with the contract, so a new verb cannot slip through unchecked.
// Strings are measured and trimmed as Rust does: lengths in UTF-8 bytes, and `str::trim`'s whitespace.
// Node only (it measures with Buffer); it imports no UI module, so editing the screens never restarts
// the dev server.
import { allowListRefusal, specOf, type FlagSpec } from "../../testing/allow-list-contract";

/** A command that passed, ready to hand to the CLI, as `argv::Command`. */
export interface LiveCommand { argv: string[]; mutating: boolean }

type Flags = Map<string, string | undefined>;
type Check = (pos: string[], flags: Flags) => string | null;

/** Unicode White_Space, the set Rust's `char::is_whitespace` (and so `str::trim`) uses. Unlike JavaScript's
 *  `\s` it includes U+0085 and leaves out U+FEFF. */
const WHITE_SPACE = "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
const RUST_TRIM = new RegExp(`^[${WHITE_SPACE}]+|[${WHITE_SPACE}]+$`, "gu");
/** `s.trim().is_empty()` in Rust. */
export const rustBlank = (s: string) => s.replace(RUST_TRIM, "") === "";
const bytes = (s: string) => Buffer.byteLength(s, "utf8");

const isToken = (s: string, max: number) => s.length > 0 && bytes(s) <= max && /^[A-Za-z0-9\-_.:]+$/.test(s);
const isWord = (s: string) => isToken(s, 100);
const isPage = (v: string) => /^[1-9][0-9]{0,5}$/.test(v) && Number(v) <= 100_000;
const isConstraintId = (s: string) => /^C-[0-9]{1,6}$/.test(s);
const OPAQUE = /^[A-Za-z0-9_-]{1,4096}$/;

/** `valid_value` in argv.rs, by the contract's kind name; a timeline id's prefix comes from its flag. */
function validValue(flag: FlagSpec, v: string): boolean {
  if (v.includes("\0")) return false;
  if (flag.choices) return flag.choices.includes(v);
  switch (flag.kind) {
    case "timeline_opaque": return OPAQUE.test(v);
    case "timeline_id": return new RegExp(`^${flag.name === "--evidence-id" ? "e1_" : "a1_"}[0-9a-f]{64}$`).test(v);
    case "timeline_page": return isPage(v) && Number(v) <= 25_001;
    case "work_item_id": return bytes(v) <= 128 && /^[A-Za-z0-9][A-Za-z0-9_-]*$/.test(v);
    case "since": return /^[0-9]{1,4}[dh]$/.test(v);
    case "abs_path": return v.startsWith("/") && bytes(v) <= 4096;
    case "session_id": return isToken(v, 200);
    case "model_id": return /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$/.test(v);
    case "session_ref": return /^sref1_[0-9a-f]{64}$/.test(v);
    case "digest": return /^[0-9a-f]{64}$/.test(v);
    case "goal_revision": return /^[1-9][0-9]{0,8}$/.test(v);
    case "page": return isPage(v);
    case "as_of": return /^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$/.test(v);
    case "cursor": return v.length > 0 && bytes(v) <= 512 && /^[A-Za-z0-9_-]+$/.test(v);
    case "text": return bytes(v) <= 2000 && !rustBlank(v);
    case "storage_key": return /^[0-9a-f]{12}$/.test(v);
    case "storage_gib": return /^[1-9][0-9]{0,6}$/.test(v) && Number(v) <= 1048576;
    case "free_percent": return /^[1-9][0-9]{0,2}$/.test(v) && Number(v) <= 100;
    case "retention_days": return /^[1-9][0-9]{0,2}$/.test(v) && Number(v) <= 365;
    case "command_prefix": return bytes(v) <= 80 && v.length > 0 && v.split(" ").length <= 6 &&
      v.split(" ").every(word => word.length > 0 && !/[\p{White_Space}\p{Cc}]/u.test(word)) &&
      ![..."|&;<>()$`\\\"'*?[]{}"].some(c => v.includes(c));
    case "rule_about": return bytes(v) <= 2000 && /^(read|change|delete|network|command)( [ -~]*)?$/.test(v);
    default: return false;
  }
}

// One function per check in argv.rs, named as there (in camelCase); `argv.test.ts` pairs them by name.
function none(pos: string[]): string | null {
  return pos.length === 0 ? null : "takes no arguments";
}
function sessionList(pos: string[], flags: Flags): string | null {
  return none(pos) ?? (flags.has("--workspace-agent") && !flags.has("--workspace-view") ? "--workspace-agent requires --workspace-view" : null);
}
function oneSessionSelector(pos: string[], flags: Flags): string | null {
  return none(pos) ?? (flags.has("--session") && flags.has("--session-ref") ? "takes only one of --session or --session-ref" : null);
}
function oneText(pos: string[]): string | null {
  return pos.length === 1 && !rustBlank(pos[0]!) ? null : "takes exactly one non-empty text";
}
function handoffReview(pos: string[]): string | null {
  return pos.length === 1 && /^sref1_[0-9a-f]{64}$/.test(pos[0]!) ? null : "requires a session reference";
}
function handoffReturn(pos: string[]): string | null {
  return pos.length === 2 && pos[1] === "unverified" ? handoffReview([pos[0]!]) : handoffDecision(pos);
}
function handoffDecision(pos: string[]): string | null {
  return pos.length === 2 && /^sref1_[0-9a-f]{64}$/.test(pos[0]!) && /^[0-9a-f]{64}$/.test(pos[1]!)
    ? null : "requires a session reference and a handoff binding";
}
function sessionAnswer(pos: string[]): string | null {
  return pos.length === 2 && /^Q-[0-9]{1,6}$/.test(pos[0]!) && ["continue", "stop", "keep-asking"].includes(pos[1]!) ? null : "takes a question id such as Q-1, then continue, stop or keep-asking";
}
function sessionAnswerSelector(pos: string[], flags: Flags): string | null {
  return sessionAnswer(pos) ?? (flags.has("--session") && flags.has("--session-ref") ? "takes only one of --session or --session-ref" : null);
}
function preset(pos: string[]): string | null {
  return pos.length === 1 && ["relaxed", "recommended", "lockdown"].includes(pos[0]!) ? null : "takes one preset: relaxed, recommended or lockdown";
}
function safetySet(pos: string[]): string | null {
  return pos.length === 2 && isWord(pos[0]!) && ["off", "monitor", "enforce"].includes(pos[1]!) ? null : "takes a check name and off, monitor or enforce";
}
function safetyReport(pos: string[]): string | null {
  return pos.length === 3 && isWord(pos[0]!) && ["false-alarm", "real-attack", "useful-block"].includes(pos[1]!) && !rustBlank(pos[2]!) ? null : "takes a finding id, false-alarm, real-attack or useful-block, and a reason";
}
function snapshotId(pos: string[], flags: Flags): string | null {
  if (pos.length !== 1 || !/^[0-9a-f]{4,64}$/.test(pos[0]!)) return "takes one snapshot id (4 to 64 lowercase hex characters)";
  if (flags.has("--dry-run") && flags.has("--overwrite-changed")) return "a dry run overwrites nothing";
  return flags.has("--conflicts-digest") && !flags.has("--overwrite-changed") ? "--conflicts-digest goes with --overwrite-changed" : null;
}
function ruleId(pos: string[]): string | null {
  return pos.length === 1 && isToken(pos[0]!, 200) ? null : "takes one rule id";
}
function ruleAction(pos: string[]): string | null {
  return pos.length === 2 && isToken(pos[0]!, 200) && isToken(pos[1]!, 200) ? null : "takes a rule id and an action id";
}
function ruleMode(pos: string[], flags: Flags): string | null {
  const limited = flags.has("--changes-only") || flags.has("--command");
  const when = flags.has("--when");
  const suggested = flags.has("--suggested");
  if (isToken(pos[0] ?? "", 200)) {
    if (pos.length === 1 && suggested && !when && !limited) return null;
    if (pos.length === 2 && !suggested && ((pos[1] === "reminder" && when && !limited) || (pos[1] === "enforcement" && !when))) return null;
  }
  return "needs a rule id and a valid reminder, enforcement, or suggested setting";
}
function ruleScope(pos: string[], flags: Flags): string | null {
  return pos.length === 1 && isToken(pos[0]!, 200) && flags.has("--about") ? null : "needs a rule id and 1 to 16 parts it is about";
}
function checksWrong(pos: string[]): string | null {
  return pos.length === 1 && isToken(pos[0]!, 128) ? null : "takes one occurrence id";
}
function rulesShow(pos: string[], flags: Flags): string | null {
  return none(pos) ?? (flags.has("--provider") !== flags.has("--local") ? null : "needs exactly one of --provider or --local");
}
function rulesCompile(pos: string[], flags: Flags): string | null {
  return none(pos) ?? (flags.has("--all") && !flags.has("--repo") ? "batch compilation needs --repo" : null);
}
function trace(pos: string[], flags: Flags): string | null {
  const ok = flags.has("--list") ? pos.length === 0 : pos.length === 1 && isWord(pos[0]!);
  return ok ? null : "needs either --list or one session or run id";
}
function constraintRemove(pos: string[]): string | null {
  return pos.length === 1 && isConstraintId(pos[0]!) ? null : "takes one constraint id such as C-1";
}
function storageSelection(pos: string[], flags: Flags): string | null {
  const selectors = ["--session", "--all"].filter((f) => flags.has(f)).length;
  const ok = (pos.length === 1 && selectors === 0 && /^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$/.test(pos[0]!)) || (pos.length === 0 && selectors === 1);
  return ok ? null : "takes one trash item id, --session KEY or --all";
}
function storageAction(pos: string[], apply: boolean): string | null {
  const [action, key, token] = pos;
  const trash = action === "restore" || action === "empty";
  const valid = trash ? /^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{8}$/.test(key ?? "")
    : ["keep", "release", "finish", "retry"].includes(action ?? "") && /^[0-9a-f]{12}$/.test(key ?? "");
  return valid && (apply ? pos.length === 3 && /^[0-9a-f]{64}$/.test(token ?? "") : pos.length === 2)
    ? null : "invalid storage action or selection";
}
function storagePreview(pos: string[]) { return storageAction(pos, false); }
function storageApply(pos: string[]) { return storageAction(pos, true); }
function storageConfig(pos: string[], flags: Flags): string | null {
  return none(pos) ?? (flags.size === 0 ? "needs a storage setting" : null);
}
const isVaultApproval = (s: string) => /^[0-9a-f]{12}$/.test(s);
const isVaultAccount = (s: string) => /^[a-z0-9][a-z0-9._-]{0,47}$/.test(s);
function vaultAnswer(pos: string[], flags: Flags): string | null {
  if (pos.length !== 1 || !isVaultApproval(pos[0]!)) return "takes one vault request id";
  return flags.has("--approve") === flags.has("--deny") ? "takes exactly one of --approve and --deny" : null;
}
function vaultAccount(pos: string[]): string | null {
  return pos.length === 1 && isVaultAccount(pos[0]!) ? null : "takes one vault account name";
}
function vaultGrant(pos: string[]): string | null {
  return pos.length === 1 && /^g[0-9a-f]{12}$/.test(pos[0]!) ? null : "takes one vault grant id";
}
function driftAllowOnce(pos: string[]): string | null {
  return pos.length === 1 && /^D-[0-9A-F]{16}$/.test(pos[0]!) ? null : "takes one current drift review id such as D-1234567890ABCDEF";
}

/** A resource the resource lane tracks (`is_resource_id` in argv.rs). */
const isResourceId = (s: string) => bytes(s) <= 256 && /^[A-Za-z0-9][A-Za-z0-9\-_.:/@+=]*$/.test(s);
function resourcesOne(pos: string[]): string | null {
  return pos.length === 1 && isResourceId(pos[0]!) ? null : "takes one resource id";
}
function resourcesResume(pos: string[], flags: Flags): string | null {
  const ok = flags.has("--all") ? pos.length === 0 : pos.length === 1 && isResourceId(pos[0]!);
  return ok ? null : "takes one resource id, or --all";
}
function resourcesId(pos: string[]): string | null {
  return pos.length === 1 && isToken(pos[0]!, 64) ? null : "takes one id";
}
function resourcesMark(pos: string[]): string | null {
  return pos.length === 2 && isToken(pos[0]!, 64) && ["right", "wrong"].includes(pos[1]!) ? null : "takes a decision id, then right or wrong";
}
function resourcesLeak(pos: string[]): string | null {
  return pos.length === 2 && ["accept", "dismiss"].includes(pos[0]!) && isToken(pos[1]!, 64) ? null : "takes accept or dismiss, then a leak id";
}
function resourcesConfig(pos: string[], flags: Flags): string | null {
  return pos.length === 0 && flags.size === 1 ? null : "takes one setting";
}
function resourcesIncident(pos: string[]): string | null {
  return pos.length === 2 && isToken(pos[0]!, 64) && ["allow", "block"].includes(pos[1]!) ? null : "takes an incident id, then allow or block";
}

/** Each verb's positional and flag-combination check, and whether it changes state: SPECS in argv.rs. */
export const CHECKS: Record<string, { check: Check; mutating: boolean }> = {
  "setup prerequisites": { check: none, mutating: false },
  "setup runtime": { check: none, mutating: false },
  "resources status": { check: none, mutating: false },
  "resources review": { check: none, mutating: false },
  "resources review mark": { check: resourcesMark, mutating: true },
  "resources stop": { check: resourcesOne, mutating: true },
  "resources restore": { check: resourcesOne, mutating: true },
  "resources pin": { check: resourcesOne, mutating: true },
  "resources unpin": { check: resourcesOne, mutating: true },
  "resources resume": { check: resourcesResume, mutating: true },
  "resources release": { check: resourcesId, mutating: true },
  "resources approve": { check: resourcesId, mutating: true },
  "resources deny": { check: resourcesId, mutating: true },
  "resources collect": { check: none, mutating: true },
  "resources leak": { check: resourcesLeak, mutating: true },
  "resources config": { check: resourcesConfig, mutating: true },
  "resources incident": { check: resourcesIncident, mutating: true },
  "finops status": { check: none, mutating: false },
  "finops summary": { check: none, mutating: false },
  "finops items": { check: none, mutating: false },
  "finops receipt": { check: none, mutating: false },
  "finops outcome": { check: none, mutating: false },
  "finops mutate": { check: none, mutating: true },
  "finops settings": { check: none, mutating: true },
  "storage status": { check: none, mutating: false },
  "storage restore": { check: storageSelection, mutating: true },
  "storage empty": { check: storageSelection, mutating: true },
  "storage preview": { check: storagePreview, mutating: true },
  "storage apply": { check: storageApply, mutating: true },
  "storage config": { check: storageConfig, mutating: true },
  timeline: { check: timeline, mutating: false },
  auth: { check: none, mutating: true },
  init: { check: none, mutating: true },
  uninstall: { check: none, mutating: true },
  "relay enable": { check: none, mutating: true },
  "relay disable": { check: none, mutating: true },
  "analytics enable": { check: none, mutating: true },
  "analytics disable": { check: none, mutating: true },
  "config schema": { check: none, mutating: false },
  "config get": { check: none, mutating: false },
  "config set": { check: none, mutating: true },
  doctor: { check: none, mutating: false },
  status: { check: none, mutating: false },
  "attention notifications": { check: none, mutating: false },
  attention: { check: none, mutating: false },
  activity: { check: none, mutating: false },
  scan: { check: none, mutating: false },
  today: { check: none, mutating: false },
  review: { check: none, mutating: false },
  "safety show": { check: none, mutating: false },
  "safety preset": { check: preset, mutating: true },
  "safety set": { check: safetySet, mutating: true },
  "safety report": { check: safetyReport, mutating: true },
  restore: { check: snapshotId, mutating: true },
  "checks review": { check: none, mutating: false },
  "checks wrong": { check: checksWrong, mutating: true },
  "git-hooks status": { check: none, mutating: false },
  "git-hooks install": { check: none, mutating: true },
  "rules show": { check: rulesShow, mutating: false },
  "rules compile": { check: rulesCompile, mutating: false },
  "rules set": { check: none, mutating: true },
  "rules arm": { check: ruleId, mutating: true },
  "rules mode": { check: ruleMode, mutating: true },
  "rules scope": { check: ruleScope, mutating: true },
  "rules confirm-real": { check: ruleAction, mutating: true },
  "lms migrate": { check: none, mutating: true },
  "lms status": { check: none, mutating: false },
  "lms login": { check: none, mutating: false },
  "lms verify": { check: none, mutating: false },
  "index refresh": { check: none, mutating: false },
  version: { check: none, mutating: false },
  trace: { check: trace, mutating: false },
  "evidence list": { check: none, mutating: false },
  "evidence show": { check: none, mutating: false },
  "evidence preserve": { check: none, mutating: true },
  "evidence delete": { check: none, mutating: true },
  "session list": { check: sessionList, mutating: false },
  "session show": { check: oneSessionSelector, mutating: false },
  "session peers": { check: none, mutating: false },
  "session handoff": { check: none, mutating: true },
  "session protection set": { check: none, mutating: true },
  "session protection remove": { check: none, mutating: true },
  "session goal set": { check: oneText, mutating: true },
  "session goal confirm": { check: none, mutating: true },
  "session goal release": { check: none, mutating: true },
  "session constraint add": { check: oneText, mutating: true },
  "session constraint remove": { check: constraintRemove, mutating: true },
  "session ack": { check: ack, mutating: true },
  "session review-handoff": { check: handoffReview, mutating: true },
  "session return-handoff": { check: handoffReturn, mutating: true },
  "session authorize-handoff": { check: handoffDecision, mutating: true },
  "session dismiss-handoff": { check: handoffDecision, mutating: true },
  "session recheck-handoff": { check: handoffDecision, mutating: true },
  "session answer": { check: sessionAnswerSelector, mutating: true },
  "session drift allow-once": { check: driftAllowOnce, mutating: true },
  "session recover": { check: none, mutating: true },
  "admin-finalize": { check: none, mutating: true },
  "vault status": { check: none, mutating: false },
  "vault templates": { check: none, mutating: false },
  "vault answer": { check: vaultAnswer, mutating: true },
  "vault account save": { check: none, mutating: true },
  "vault account remove": { check: vaultAccount, mutating: true },
  "vault revoke": { check: vaultGrant, mutating: true },
};

function ack(pos: string[]): string | null {
  const usage = "takes constraint ids, then exception or wrong, then a reason";
  const at = pos.findIndex((p) => p === "exception" || p === "wrong");
  if (at <= 0 || !pos.slice(0, at).every(isConstraintId)) return usage;
  return rustBlank(pos.slice(at + 1).join(" ")) ? usage : null;
}

function timeline(pos: string[], flags: Flags): string | null {
  const bad = "invalid timeline flag combination";
  if (pos.length > 0) return "takes no arguments";
  const selected = ["--activity-id", "--evidence-id", "--raw", "--raw-fresh", "--check-snapshot", "--turns-stdin"].filter((m) => flags.has(m));
  if (selected.length > 1) return bad;
  const mode = selected[0] ?? "list";
  if (mode !== "list" && ["--kind", "--verdict", "--result", "--evidence-state", "--source", "--outcome", "--query-stdin", "--attention"].some((f) => flags.has(f))) return bad;
  if (["--activity-id", "--evidence-id", "--raw"].includes(mode) && !flags.has("--snapshot")) return bad;
  if (["--raw-fresh", "--check-snapshot"].includes(mode) && flags.has("--snapshot")) return bad;
  if (flags.has("--cursor") && (!["list", "--raw"].includes(mode) || !flags.has("--snapshot"))) return bad;
  if (flags.has("--from-end") && (mode !== "list" || flags.has("--cursor"))) return bad;
  if (flags.has("--page") && mode !== "--raw-fresh") return bad;
  if (flags.has("--bodies") && !["--activity-id", "--evidence-id", "--raw-fresh"].includes(mode)) return bad;
  return null;
}

/** A string Rust could hold: no lone UTF-16 surrogate (Tauri refuses to deserialize one). */
export const wellFormed = (s: string) => !/[\uD800-\uDFFF]/u.test(s);

/** `argv::cancellable`: a command the page can cancel runs only under a handle the server issues. */
export const cancellable = (cmd: LiveCommand) =>
  (cmd.argv[0] === "rules" && cmd.argv[1] === "compile") || organizationSignIn(cmd) || holdsStdin(cmd);

/** `argv::organization_sign_in`: `auth` without `--login`, cancellable until it reports saving_login. */
const organizationSignIn = (cmd: LiveCommand) => cmd.argv[0] === "auth" && !cmd.argv.some((a) => a.startsWith("--login"));

/** `argv::holds_stdin`: its stdin stays open while it runs, and closing it is the cancel. */
export const holdsStdin = (cmd: LiveCommand) => cmd.argv[0] === "lms" && (cmd.argv[1] === "login" || cmd.argv[1] === "verify");

/** `argv::validate`: the canonical command, or why the desktop would refuse these UI args. */
export function validateArgv(args: unknown): LiveCommand | { refusal: string } {
  if (!Array.isArray(args) || !args.every((a): a is string => typeof a === "string")) return { refusal: "args must be a list of strings" };
  if (!args.every(wellFormed)) return { refusal: "args must be valid Unicode text" };
  const refusal = validateInner(args);
  // The Rust bridge names no detail for a refused timeline read.
  if ("refusal" in refusal && args[0] === "timeline") return { refusal: "`openbox timeline`: invalid timeline arguments" };
  return refusal;
}

function validateInner(args: string[]): LiveCommand | { refusal: string } {
  const structural = allowListRefusal(args);
  if (structural !== null) return { refusal: structural };
  const spec = specOf(args)!;
  const verb = spec.path.join(" ");
  const entry = CHECKS[verb];
  if (!entry) return { refusal: `\`openbox ${verb}\` is not a command this web bridge knows how to check` };
  const flags: Flags = new Map();
  const ordered: [string, string | undefined][] = [];
  const prefixes = new Set<string>();
  let parts = 0;
  const pos: string[] = [];
  const rest = args.slice(spec.path.length);
  for (let i = 0; i < rest.length; ) {
    const arg = rest[i++]!;
    if (!arg.startsWith("-")) {
      if (arg.includes("\0")) return { refusal: `\`openbox ${verb}\`: an argument contains a NUL byte` };
      pos.push(arg);
      continue;
    }
    const eq = arg.indexOf("=");
    const name = eq < 0 ? arg : arg.slice(0, eq);
    const flag = spec.flags.find((f) => f.name === name)!;
    if (flag.kind === "switch") {
      flags.set(name, undefined);
      ordered.push([name, undefined]);
      continue;
    }
    const value = eq < 0 ? rest[i++]! : arg.slice(eq + 1);
    if (!validValue(flag, value)) return { refusal: `${JSON.stringify(value)} is not a valid value for ${name}` };
    flags.set(name, value);
    if (flag.kind === "command_prefix") {
      if (prefixes.size >= 4 || prefixes.has(value)) return { refusal: "needs a rule id and a valid reminder, enforcement, or suggested setting" };
      prefixes.add(value);
    }
    if (flag.kind === "rule_about" && ++parts > 16) return { refusal: "needs a rule id and 1 to 16 parts it is about" };
    ordered.push([name, value]);
  }
  const problem = entry.check(pos, flags);
  if (problem !== null) return { refusal: `\`openbox ${verb}\`: ${problem}` };
  // Free text goes as `--flag=value`, so a CLI that reads the first bare word as its positional never takes it for one.
  const kindOf = (name: string) => spec.flags.find((f) => f.name === name)?.kind;
  const argv = [...spec.path, "--json", ...ordered.flatMap(([name, value]) => (value === undefined ? [name] : kindOf(name) === "text" ? [`${name}=${value}`] : [name, value])), ...pos];
  return { argv, mutating: (entry.mutating && !(verb === "rules scope" && flags.has("--preview"))) || (verb === "rules compile" && flags.has("--all")) };
}

/** The largest query document the CLI reads on stdin (`argv::QUERY_DOCUMENT_CAP`). */
export const QUERY_DOCUMENT_CAP = 8 << 10;
const HISTORY_TIMELINE_ARGS = new Set(["timeline", "--json", "--session-ref", "--query-stdin", "--no-ingest"]);

/** `argv::validate_input`: a `timeline --query-stdin` read sends one bounded JSON object. */
export function inputRefusal(cmd: LiveCommand, stdin: string | null): string | null {
  if (cmd.argv[0] === "setup" && cmd.argv[1] === "runtime") {
    const request = stdin && Buffer.byteLength(stdin) <= 4096 ? serdeObject(stdin) : null;
    return request && Object.keys(request).length === 2 && request.action === "status"
      && ["claude-code", "codex", "muse"].some((provider) => provider === request.provider)
      ? null : "setup runtime needs an agent status request on stdin";
  }
  if (cmd.argv[0] === "vault") return vaultInputRefusal(cmd, stdin);
  if (cmd.argv[0] !== "timeline" || !cmd.argv.includes("--query-stdin")) return null;
  const refuse = (detail: string) => `\`openbox timeline\`: ${detail}`;
  if (stdin === null) return refuse("needs a query document on stdin");
  if (Buffer.byteLength(stdin) > QUERY_DOCUMENT_CAP) return refuse("the query document is too large");
  const document = serdeObject(stdin);
  if (!document) return refuse("the query document is not one JSON object");
  if (!("query" in document)) {
    for (let i = 0; i < cmd.argv.length; i++) {
      if (cmd.argv[i] === "--session-ref") i++;
      else if (!HISTORY_TIMELINE_ARGS.has(cmd.argv[i]!)) return refuse("a history query takes no other timeline option");
    }
  }
  return null;
}

/** The largest account document `vault account save` reads (`argv::VAULT_ACCOUNT_CAP`). */
export const VAULT_ACCOUNT_CAP = 64 << 10;

/** `argv::vault_input`: `vault account save` reads one account and its secret; other vault verbs read nothing. */
function vaultInputRefusal(cmd: LiveCommand, stdin: string | null): string | null {
  const save = cmd.argv[1] === "account" && cmd.argv[2] === "save";
  const refuse = (detail: string) => `\`openbox ${cmd.argv.slice(0, 3).join(" ")}\`: ${detail}`;
  if (stdin === null) return save ? refuse("needs the account on stdin") : null;
  if (!save) return refuse("takes nothing on stdin");
  if (Buffer.byteLength(stdin) > VAULT_ACCOUNT_CAP || stdin.includes("\0")) return refuse("the account document is too large");
  const doc = serdeObject(stdin);
  if (!doc) return refuse("the account document is not one JSON object");
  const { account, material } = doc;
  const isObj = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
  const shaped = Object.keys(doc).length === 2 && isObj(account) && isObj(material)
    && Object.keys(material).length > 0 && Object.values(material).every((v) => typeof v === "string");
  return shaped ? null : refuse("the account document needs an account and its secret");
}

/** The largest Costs request the bridge passes on (`validate_finops_input` in cli.rs). */
export const FINOPS_INPUT_CAP = 64 * 1024;

/** `validate_finops_input`: status and outcome take no stdin; every other Costs verb takes one bounded object. */
export function finopsInputRefusal(cmd: LiveCommand, stdin: string | null): string | null {
  if (cmd.argv[0] !== "finops") return null;
  const invalid = "invalid costs request";
  if (cmd.argv[1] === "status" || cmd.argv[1] === "outcome") return stdin === null ? null : invalid;
  if (stdin === null || Buffer.byteLength(stdin) > FINOPS_INPUT_CAP || stdin.includes("\0")) return invalid;
  return serdeObject(stdin) ? null : invalid;
}

/** serde_json's default recursion limit: the 128th nested array or object is refused. */
export const SERDE_MAX_DEPTH = 127;

/**
 * `serde_json::from_str::<Value>(text)` as an object, or null where serde_json would refuse it or it is
 * not an object. On top of JSON.parse: nesting past serde's recursion limit, a `\u` escape naming a lone
 * surrogate, and a number too large for an f64 are refused, as serde_json refuses them.
 */
export function serdeObject(text: string): Record<string, unknown> | null {
  let depth = 0;
  for (let i = 0; i < text.length; i++) {
    const c = text[i];
    if (c === "[" || c === "{") {
      if (++depth > SERDE_MAX_DEPTH) return null;
    } else if (c === "]" || c === "}") depth--;
    else if (c === '"') {
      for (i++; i < text.length && text[i] !== '"'; i++) {
        if (text[i] !== "\\") continue;
        i++;
        if (text[i] !== "u") continue;
        const unit = parseInt(text.slice(i + 1, i + 5), 16);
        i += 4;
        if (unit >= 0xdc00 && unit <= 0xdfff) return null;
        if (unit >= 0xd800 && unit <= 0xdbff) {
          const low = text.slice(i + 1, i + 3) === "\\u" ? parseInt(text.slice(i + 3, i + 7), 16) : NaN;
          if (!(low >= 0xdc00 && low <= 0xdfff)) return null;
          i += 6;
        }
      }
    }
  }
  let value: unknown;
  try { value = JSON.parse(text); } catch { return null; }
  const finite = (v: unknown): boolean =>
    typeof v === "number" ? Number.isFinite(v) : typeof v === "object" && v !== null ? Object.values(v).every(finite) : true;
  if (typeof value !== "object" || value === null || Array.isArray(value) || !finite(value)) return null;
  return value as Record<string, unknown>;
}
