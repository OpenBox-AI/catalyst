import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { type KeyboardEvent, type MouseEvent, type ReactNode, useEffect, useState } from "react";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { cn } from "cn";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { TableBody, TableCell, TableRow } from "@/components/ui/table";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import type { CliOutcome } from "../cli/bridge";
import { TeamSuggestion } from "../ui/TeamSuggestion";
import { isLocalRules, isRules, isSessionList, isStatus, type Rule, type RuleModeSetting } from "../cli/types";
import { CompilationStatus } from "../rules/CompilationStatus";
import { parseCompiled, ruleActionOf, setInput, unsupported, type OperationSelector, type RuleAction } from "../rules/form";
import { isCompilationModel } from "../rules/compilation";
import { offerPutOff, probationAdvice, probationLine, probationOf, putOffOffer, type Probation } from "../rules/probation";
import { Callout } from "../ui/callout";
import { Button, Field, PopUp, SearchField, SegmentedControl } from "../ui/controls";
import { useMenuCommand } from "../ui/menu";
import { Paged } from "../ui/Pager";
import { CardBody, DataTable, FIT_CELL, Note, OPENS, Page, Row, SettingRow, Stack } from "../ui/layout";
import { Badge, Card, ConfirmDialog, ErrorNote, Loading, Modal, Spinner, humanize, toolName, type Tone } from "../ui/parts";
import { projectName } from "../ui/sections";
import { Icon } from "../ui/icons";
import { Toolbar, Window, useShell } from "../ui/window";
import CommitStamping from "./commit-stamping";
import { effortLabel, modelName } from "./DefaultModel";
import RuleEditor, { WORKFLOW_REMINDER, isWorkflowReminder, methodLabel } from "./RuleEditor";

type ShownRule = Rule & RuleModeSetting & { authority?: string; source_file?: string; method?: unknown; explanation?: unknown; text?: unknown; on_violation_written?: unknown; note?: unknown; failure_behavior?: string; class?: unknown; probation?: unknown };

/** Whether a rule has a compiled check: exact or AI-judged. */
const checkedRule = (r: ShownRule) => r.method === "exact" || r.method === "judged";

/** A rule in probation is checked like an active one, so one with no check yet is rechecked too. */
const awaitsCheck = (r: ShownRule) => (r.status === "active" || r.status === "probation") && !checkedRule(r);

const inProbation = (r: ShownRule) => r.status === "probation";

/** A rule in probation's figures, when the CLI measured them (it reports none for a rule not checked yet). */
const probationFor = (r: ShownRule): Probation | undefined => (inProbation(r) ? probationOf(r.probation) : undefined);

/** A rule in probation's counter and what to do next, in a sentence or two. */
function probationSummary(r: ShownRule): string {
  const p = probationFor(r);
  if (!p) return checkedRule(r) ? "Testing." : "Testing, and not checked yet. You can activate it once it has been.";
  return [probationLine(p), probationAdvice(p)].filter(Boolean).join(" ");
}

/** Where a first rule can start. */
export const RULE_EXAMPLES = ["Never change config.json", "Never commit .env files", "Don’t add features I didn’t ask for"] as const;

/** What the Add rule form offers when a rule matches, as the design names them. */
type FormMode = "warn" | "acknowledge" | "block";
const MODE_OPTIONS: { value: FormMode; label: string }[] = [
  { value: "warn", label: "Warn" },
  { value: "acknowledge", label: "Ask" },
  { value: "block", label: "Block" },
];

/** What each response does when a rule matches, under the Add rule form's choices. */
const MODE_HINT = "Warn: the agent is told and carries on. Ask: the action waits for you. Block: the action is stopped.";

/** Where a new rule applies: every project (the developer's own rule file) or this one (the repository's). */
type FormScope = "personal" | "repo";
const SCOPE_OPTIONS: { value: FormScope; label: string }[] = [
  { value: "personal", label: "All projects" },
  { value: "repo", label: "This project" },
];

/** A rule's response on its row, in the design's short words. */
const MODE_LABEL: Record<RuleAction, string> = { warn: "Warn", acknowledge: "Ask", block: "Block", approve: "Ask" };
const MODE_TONE: Record<RuleAction, Tone> = { warn: "warn", acknowledge: "brand", block: "err", approve: "gray" };

/** What testing means, under the lists and in the rule's dialog. */
const TESTING_NOTE = "While a rule is testing, Catalyst checks every action against it but doesn’t stop anything. Once you activate it, it stops matching actions.";

const NEEDS_NEWER_CLI = "Update Catalyst to add rules.";

const reminderOf = (r: ShownRule) => selectorOf(r)?.version !== 2 && r.method === "judged" && (r.mode ? r.mode === "reminder" : isWorkflowReminder(r.method, r.class));

const writtenOf = (r: ShownRule): string => typeof r.on_violation_written === "string" ? r.on_violation_written : r.on_violation;

/** Rules the developer may edit here; org and group rules are read-only, as in the CLI. */
const EDITABLE = new Set(["repo", "personal"]);
const editable = (r: ShownRule) => EDITABLE.has(r.authority ?? "");

/** Where an organization-mode rule comes from, in the order the cards appear. */
const ORG_SCOPES: [string, string][] = [
  ["org", "Organization"],
  ["group", "Your groups"],
  ["repo", "This project"],
];

function ruleText(r: ShownRule): string {
  return typeof r.text === "string" && r.text !== "" ? r.text : r.instruction || r.label;
}

/** The file patterns a rule is scoped to, so editing or rechecking it keeps its scope. */
function rulePaths(rule: ShownRule): string[] {
  const trigger = rule.trigger as { paths?: unknown } | null;
  return Array.isArray(trigger?.paths) ? trigger.paths.filter((p): p is string => typeof p === "string") : [];
}

/**
 * Which model checks new rules, as Settings names it ("Claude Opus 5.5 · Claude Code"), and its reasoning
 * effort when the CLI reports one other than the agent's default. The on-device checker, not this model, checks each action.
 */
function checkerLine(provider: string, model: string | undefined, effort: string | undefined, device: string): string {
  const name = !model || model === "default" ? `${toolName(provider)}'s default model` : `${modelName(model)} · ${toolName(provider)}`;
  return `${name}${effort && effort !== "default" ? `, ${effortLabel(effort)} effort,` : ""} turns new rules into checks. Catalyst then checks each action against them on this ${device}.`;
}

/** A rule not checked yet has no rule_uid; its file and id name it. */
const ruleKey = (r: ShownRule) => r.rule_uid || `${r.source_file ?? r.scope_type}#${r.label}`;

const selectorOf = (r: ShownRule) => (r.trigger as { selector?: OperationSelector } | null)?.selector;

/** The action a rule runs now, when the app knows it: a rule not checked yet shows none in Personal mode. */
function modeOf(r: ShownRule, standalone: boolean): RuleAction | null {
  if (r.method === "uncompiled" && (standalone || writtenOf(r) === "")) return null;
  return ruleActionOf(r.on_violation, r.method);
}

function bodyOf(out: CliOutcome): Record<string, unknown> | null {
  return out.kind === "result" || out.kind === "document" ? out.body : null;
}

type Editing = { id?: string; text?: string; personal: boolean; action?: RuleAction; recompile?: boolean; paths?: string[]; repo?: string; reminder?: boolean; setting?: RuleModeSetting; saved?: ShownRule };
type Deleting = { id: string; text: string; personal: boolean };
type Draft = { text: string; scope: FormScope; mode: FormMode };

/** A new rule from the Add rule form: All projects, Ask, as the design starts it. */
const blankDraft = (text = ""): Draft => ({ text, scope: "personal", mode: "acknowledge" });

/**
 * Rules: the repository picker, Recheck all and Add rule, which opens an inline form (the rule, where it
 * applies, what happens when it matches). Your rules lists the repository's rules and the developer's own,
 * each with its response, where it applies and its state, Arm rule while it is in probation, Recheck,
 * Delete and an on/off switch; its words open the full editor. In organization mode the organization's
 * rules are shown read-only, per agent. The built-in checks and commit stamping sit underneath.
 */
export default function Rules() {
  const shell = useShell();
  const { platform, compilation, documents, storage } = useApp();
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  // Every session, not a page of them, so no repository an agent worked in is missed.
  const sessions = useDocument(["session", "list", "--all"], isSessionList);
  const needsConnection = !!shell.connectCodingTools;
  const standalone = status.doc?.mode === "standalone";
  const showLocalRules = standalone || needsConnection;
  const canEdit = standalone && !needsConnection;
  const providers = status.doc?.tools.filter((t) => t.governed || t.installed).map((t) => t.provider) ?? [];
  const governed = status.doc?.tools.filter((t) => t.governed).map((t) => t.provider) ?? [];
  // Repositories added here come first, then those an agent session has worked in.
  const [chosen, setChosen] = useState<string[]>([]);
  const repos = [...new Set([...chosen, ...(compilation.repo ? [compilation.repo] : []), ...(sessions.doc?.sessions.map((s) => s.project_root) ?? [])])];
  const [provider, setProvider] = useState<string | null>(null);
  const [repo, setRepo] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  const [pickError, setPickError] = useState<string | null>(null);
  const [editing, setEditing] = useState<Editing | null>(null);
  const [deleting, setDeleting] = useState<Deleting | null>(null);
  // The Add rule form, open with what the developer has typed and chosen.
  const [draft, setDraft] = useState<Draft | null>(null);
  // Said after a save from the form changed the response the developer chose.
  const [softened, setSoftened] = useState<string | null>(null);
  // The rule in probation whose figures are open, by id and file; read from the current rules on each render.
  const [probing, setProbing] = useState<{ id: string; personal: boolean } | null>(null);
  // Arming offers put off in this view ("Not now"), by rule and revision: hidden here even where storage cannot keep them.
  const [notNow, setNotNow] = useState<string[]>([]);
  // A rule the window asked to open (from its activity), waiting for the repository's rules to be read.
  const [wanted, setWanted] = useState<string | null>(null);
  // The rule whose switch or Arm rule is being saved, by key.
  const [changing, setChanging] = useState<string | null>(null);
  const remove = useCli();
  const add = useCli();
  const change = useCli();
  // The rule just saved here, shown in the team suggestion under it.
  const [savedRule, setSavedRule] = useState<{ repo: string; text: string } | null>(null);
  const tool = provider ?? providers[0] ?? null;
  const root = repo ?? repos[0] ?? null;

  // Rules are per repository in both modes; the app has no working directory, so it names one.
  const org = useDocument(status.doc && !showLocalRules && tool && root ? ["rules", "show", "--provider", tool, "--repo", root] : null, isRules);
  const local = useDocument(status.doc && showLocalRules && root ? ["rules", "show", "--local", "--repo", root] : null, isLocalRules);
  const rules: ShownRule[] = (showLocalRules ? local.doc?.rules : org.doc?.rules) ?? [];
  const loaded = (showLocalRules && local.doc) || (!showLocalRules && org.doc);

  const model = useDocument(canEdit ? ["lms", "status"] : null, isCompilationModel);
  const selection = model.doc?.compilation;
  const modelProblem = model.doc ? (selection?.reason ?? (selection?.provider ? null : "Choose a default model in Settings to check rules.")) : null;
  const checker = !modelProblem && selection?.provider ? checkerLine(selection.provider, selection.model, selection.effort, platform.strings.device) : null;
  const unchecked = rules.filter((r) => editable(r) && awaitsCheck(r)).length;
  const canRecheck = Boolean(canEdit && root && unchecked > 0 && !compilation.running && !selection?.reason);
  // Why Recheck all is off, said on hover.
  const recheckBlocked = !root ? "Choose a project first."
    : compilation.running ? "Catalyst is already checking rules."
    : model.error || selection?.reason ? "Catalyst can’t check rules right now."
    : "Every rule is already checked.";
  useEffect(() => {
    if (!compilation.revision || !compilation.repo) return;
    documents.reloadArgs(["rules", "show", "--local", "--repo", compilation.repo]);
  }, [compilation.revision, compilation.repo, documents]);

  /** `rules compile --all`: every rule not checked yet, here and in the developer's own file. */
  const recheckAll = () => {
    if (canRecheck && root) void compilation.start(root);
  };

  const fileFlags = (personal: boolean) => (root ? ["--repo", root, ...(personal ? ["--personal"] : [])] : []);

  // Removing a rule loosens protection: the CLI asks macOS to confirm it out of band.
  async function removeRule() {
    if (!deleting || !root) return;
    const out = await remove.run(["rules", "set", ...fileFlags(deleting.personal)], { id: deleting.id, remove: true });
    if (!out || out.kind === "error") return;
    setDeleting(null);
    local.reload();
  }

  /**
   * The form's Save rule: `rules compile`, then `rules set` with exactly that check, in the file the scope
   * names. A check that needs judgement can't block, so a chosen Block is saved as Ask, and the page says so.
   */
  async function saveDraft() {
    const text = draft?.text.trim();
    if (!draft || !text || !root || add.busy) return;
    setSoftened(null);
    const compiled = await add.run(["rules", "compile", "--repo", root], { text });
    if (!compiled) return;
    if (unsupported(compiled)) return add.setError(NEEDS_NEWER_CLI);
    if (compiled.kind === "error") return;
    const body = bodyOf(compiled);
    const check = body ? parseCompiled(body) : null;
    if (!check) return add.setError("This version of Catalyst can’t show this check. Open the full editor to review the rule.");
    const action: FormMode = check.method === "judged" && draft.mode === "block" ? "acknowledge" : draft.mode;
    const out = await add.run(["rules", "set", ...fileFlags(draft.scope === "personal")], { ...setInput({ text, paths: "" }, undefined, [], action), compiled: check.payload });
    if (!out || out.kind === "error" || !bodyOf(out)) return;
    if (action !== draft.mode) setSoftened("This rule needs judgement, so it asks you instead of blocking.");
    setDraft(null);
    setSavedRule({ repo: root, text });
    local.reload();
  }

  /** Turns a rule off, or back on: a rule that blocks comes back in probation. Turning one off asks macOS to confirm. */
  async function setOn(r: ShownRule, on: boolean) {
    if (!root || change.busy) return;
    const paths = rulePaths(r);
    const action = ruleActionOf(r.on_violation, r.method);
    const status = !on ? "disabled" : action === "block" || action === "approve" ? "probation" : "active";
    setChanging(ruleKey(r));
    // The paths go with it, so a rule that applies everywhere is not narrowed to a place its words name.
    const out = await change.run(["rules", "set", ...fileFlags(r.authority === "personal")], { id: r.label, text: ruleText(r), status, scope: { paths: paths.length > 0 ? paths : ["**"] } });
    setChanging(null);
    if (out && out.kind !== "error") local.reload();
  }

  /** `rules arm`: a rule in probation stops what it would have stopped. */
  async function arm(r: ShownRule) {
    if (!root || change.busy) return;
    setChanging(ruleKey(r));
    const out = await change.run(["rules", "arm", ...fileFlags(r.authority === "personal"), r.label]);
    setChanging(null);
    if (out && out.kind !== "error") local.reload();
  }

  async function chooseRepo() {
    setPickError(null);
    try {
      const picked = await platform.chooseFolder("Choose a project");
      if (!picked) { setStartWith(null); return; }
      setChosen((list) => (list.includes(picked) ? list : [picked, ...list]));
      setRepo(picked);
    } catch {
      setPickError("Catalyst could not open the folder picker. Try again.");
    }
  }

  /** Add rule: the inline form, in place of any open editor, so a save cannot duplicate a rule. */
  const openForm = (text = "") => {
    add.setError(null);
    setSoftened(null);
    setEditing(null);
    setDraft(blankDraft(text));
  };

  // File → New Rule waits until the screen knows whether it can add a rule (Personal, with a
  // repository), then opens Add rule or is dropped, so it never opens one later on its own.
  // An example chosen before any project: once a folder is chosen, Add rule opens on it.
  const [startWith, setStartWith] = useState<string | null>(null);
  if (startWith !== null && root && canEdit) {
    setStartWith(null);
    openForm(startWith);
  }
  const [wantsNew, setWantsNew] = useState(false);
  if (wantsNew && status.doc && (root || sessions.doc || sessions.error)) {
    setWantsNew(false);
    if (canEdit && root) openForm();
  }
  useMenuCommand("new-rule", () => setWantsNew(true));
  useMenuCommand("choose-repository", () => void chooseRepo());
  useMenuCommand("recheck-rules", recheckAll);
  useMenuCommand("edit-rule:", setWanted);

  const q = query.trim().toLowerCase();
  const matching = (list: ShownRule[]) => (q ? list.filter((r) => ruleText(r).toLowerCase().includes(q)) : list);
  const rechecking = (r: ShownRule) =>
    compilation.running && compilation.repo === root &&
    (compilation.reference ? compilation.reference.id === r.label && compilation.reference.personal === (r.authority === "personal") : editable(r) && awaitsCheck(r));
  const edit = (r: ShownRule, recompile?: boolean) => setEditing({ id: r.label, text: ruleText(r), personal: r.authority === "personal", recompile, repo: root ?? undefined, paths: rulePaths(r), reminder: reminderOf(r), setting: r.method === "judged" ? r : undefined, saved: r });
  // Once the rules are read, the wanted rule opens in Edit rule if this repository has it; either way it is no longer wanted.
  if (wanted !== null && loaded) {
    const rule = rules.find((r) => r.label === wanted && editable(r));
    setWanted(null);
    if (rule && canEdit) edit(rule);
  }
  const askDelete = (r: ShownRule) => {
    remove.setError(null);
    setDeleting({ id: r.label, text: ruleText(r), personal: r.authority === "personal" });
  };

  /** Where a rule applies, as its row says it. */
  const scopeOf = (r: ShownRule) => {
    if (r.authority === "personal") return "All projects";
    if (r.authority === "repo") return root ? projectName(root) : "This project";
    return ORG_SCOPES.find(([s]) => s === r.scope_type)?.[1] ?? humanize(r.scope_type);
  };

  /** A rule's state, and how it is checked, after where it applies. */
  const stateOf = (r: ShownRule) => {
    if (rechecking(r)) return "Rechecking…";
    if (r.status === "disabled") return "Off";
    const checked = checkedRule(r) ? methodLabel(selectorOf(r)?.version === 2 ? "exact" : r.method) : null;
    const state = inProbation(r) ? "Testing · stops nothing yet" : checked ? "Active" : "Draft · not checked yet";
    return [state, checked].filter(Boolean).join(" · ");
  };

  const ruleRow = (r: ShownRule) => {
    const text = ruleText(r);
    const mine = canEdit && editable(r);
    const mode = modeOf(r, standalone);
    const busy = changing === ruleKey(r);
    const judged = r.method === "judged" && !reminderOf(r);
    // Enter and Space press the button; Delete asks to remove the rule.
    const onKeyDown = (e: KeyboardEvent<HTMLElement>) => {
      if (e.key === "Backspace" || e.key === "Delete") {
        e.preventDefault();
        askDelete(r);
      }
    };
    const details = [
      selectorOf(r) && `${selectorOf(r)?.server} / ${selectorOf(r)?.operation}`,
      mine && inProbation(r) ? probationSummary(r) : !mine && typeof r.explanation === "string" ? r.explanation : undefined,
    ].filter(Boolean).join(" · ");
    return (
      <SettingRow
        key={ruleKey(r)}
        // The rule's words are the button that opens the full editor; the row only widens the mouse target,
        // so its other buttons are never a button inside a button.
        {...(mine ? { onClick: (e: MouseEvent<HTMLElement>) => { if (!(e.target as HTMLElement).closest("button, [role=switch], [role=menu], [role=menuitem]")) edit(r); }, "data-tour": judged ? "rules-rule-judged" : "rules-rule" } : {})}
        className={cn("items-center", mine && OPENS)}
        icon={
          // The product tour points at the badge of the AI-judged rule it then opens.
          <span className="inline-flex min-w-14" {...(mine && judged ? { "data-tour": "rules-badge" } : {})}>
            {reminderOf(r) ? <Badge tone="gray">Reminder</Badge> : mode && <Badge tone={MODE_TONE[mode]}>{MODE_LABEL[mode]}</Badge>}
          </span>
        }
        title={mine
          ? <Button variant="tertiary" data-user-content className="block h-auto w-full truncate p-0 text-left text-sm font-semibold text-foreground hover:bg-transparent" title={text} onClick={() => edit(r)} onKeyDown={onKeyDown}>{text}</Button>
          : <span data-user-content className="block truncate font-semibold" title={text}>{text}</span>}
        description={
          <>
            <span className="block" title={reminderOf(r) ? WORKFLOW_REMINDER : undefined}>
              {scopeOf(r)} · {mine && inProbation(r)
                ? <Button variant="link" size="sm" className="h-auto p-0 text-xs font-normal" onClick={() => setProbing({ id: r.label, personal: r.authority === "personal" })}>{stateOf(r)}</Button>
                : stateOf(r)}
            </span>
            {details && <span className="block">{details}</span>}
          </>
        }
        control={mine && (
          <>
            {inProbation(r) && (
              <Button size="sm" variant="secondary" disabled={change.busy || !checkedRule(r)} title={checkedRule(r) ? undefined : "Check this rule first. Catalyst hasn’t set it up yet."} onClick={() => void arm(r)}>
                {busy && <Spinner />}
                Activate rule
              </Button>
            )}
            <Button size="sm" variant="link" disabled={compilation.running} onClick={() => edit(r, true)}>Recheck</Button>
            <Button size="sm" variant="link" className="text-tint-error-foreground" onClick={() => askDelete(r)}>Delete</Button>
            <Switch aria-label="On" checked={r.status !== "disabled"} disabled={change.busy} onCheckedChange={(on) => void setOn(r, on)} />
          </>
        )}
      />
    );
  };

  const group = (title: string, list: ShownRule[], loading?: boolean, empty = "No rules") => {
    const shown = matching(list);
    return (
      <Card key={title} title={title} label={title}>
        {loading ? (
          <CardBody><Loading label={`Loading ${title.toLowerCase()}…`} lines={2} /></CardBody>
        ) : shown.length === 0 ? (
          <CardBody className="flex flex-col gap-3">
            <p className="text-sm text-muted-foreground">{q ? "No matching rules." : empty}</p>
            {!q && canEdit && list.length === 0 && (
              <div className="flex flex-wrap gap-2">
                {RULE_EXAMPLES.map((text) => (
                  <Button key={text} variant="secondary" size="sm" onClick={() => openForm(text)}>{text}</Button>
                ))}
              </div>
            )}
          </CardBody>
        ) : (
          <Paged rows={shown} resetKey={[root, tool, q]}>{(rows) => rows.map(ruleRow)}</Paged>
        )}
      </Card>
    );
  };

  // Rules ready to arm, and rules in probation for the whole retained window, are named above the lists. An
  // offer put off with Not Now stays hidden for that revision of the rule; the reminder is never put off.
  const revisionOf = (r: ShownRule) => `${r.rule_uid}\u0000${r.rule_revision_uid}`;
  const offered = (r: ShownRule) => probationFor(r)?.offer === true && !notNow.includes(revisionOf(r)) && !offerPutOff(storage, r);
  const putOff = (r: ShownRule) => {
    putOffOffer(storage, r);
    setNotNow((hidden) => [...hidden, revisionOf(r)]);
  };
  const probationNotices = canEdit ? rules.filter((r) => editable(r) && (offered(r) || probationFor(r)?.reminder)) : [];
  const probingRule = probing ? rules.find((r) => r.label === probing.id && (r.authority === "personal") === probing.personal && inProbation(r)) : undefined;
  const hasProbation = rules.some((r) => r.status === "probation");

  let body;
  if (status.doc && sessions.doc && !root) {
    body = (
      <Card title="What should your agents never do?" label="What should your agents never do?">
        <CardBody className="flex flex-col gap-3">
          <p className="text-sm">Start from an example, or write your own. A rule belongs to a project, so you choose the project folder next.</p>
          <div className="flex flex-wrap gap-2">
            {RULE_EXAMPLES.map((text) => (
              <Button key={text} variant="secondary" size="sm" onClick={() => { setStartWith(text); void chooseRepo(); }}>{text}</Button>
            ))}
          </div>
          <div className="flex flex-wrap gap-2">
            <Button variant="tertiary" size="sm" onClick={() => { setStartWith(""); void chooseRepo(); }}>Write your own…</Button>
            <Button variant="tertiary" size="sm" onClick={() => { setStartWith(null); void chooseRepo(); }}>Add project…</Button>
          </div>
        </CardBody>
      </Card>
    );
  } else if (!showLocalRules && status.doc && root && !tool) {
    body = <Card><CardBody><p className="text-sm text-muted-foreground">No agents to show rules for.</p></CardBody></Card>;
  } else if (showLocalRules && root) {
    body = group("Your rules", rules, !loaded && !local.error, "No rules for this project yet.");
  } else if (loaded) {
    const known = new Set(ORG_SCOPES.map(([s]) => s));
    const other = rules.filter((r) => !known.has(r.scope_type));
    body = (
      <>
        {rules.length === 0 && <Card><CardBody><p className="text-sm text-muted-foreground">No rules for this project yet.</p></CardBody></Card>}
        {ORG_SCOPES.map(([scope, title]) => {
          const list = rules.filter((r) => r.scope_type === scope);
          return list.length > 0 ? group(title, list) : null;
        })}
        {other.length > 0 && group([...new Set(other.map((r) => humanize(r.scope_type)))].join(", "), other)}
      </>
    );
  } else if (!(status.error ?? sessions.error ?? org.error)) {
    body = <Loading label="Loading rules…" />;
  }

  const agentTabs = !showLocalRules && root && providers.length > 1 ? { label: "Agent", tabs: providers.map((p) => [p, toolName(p)] as [string, string]), current: tool ?? "", onChange: setProvider } : undefined;

  return (
    <Window
      toolbar={
        <Toolbar title="Rules" page="rules" views={agentTabs}>
          {repos.length > 0 && (
            <PopUp label="Project" value={root ?? ""} onChange={setRepo} items={repos.map((r) => ({ value: r, label: projectName(r) }))} other="Add project…" onOther={() => void chooseRepo()} className="max-w-48" />
          )}
          <SearchField fold value={query} onChange={setQuery} />
          {canEdit && (
            <DisabledReason reason={canRecheck ? null : recheckBlocked}>
              <Button size="sm" variant="secondary" disabled={!canRecheck} onClick={recheckAll}>
                Recheck all
              </Button>
            </DisabledReason>
          )}
          {canEdit && (
            <DisabledReason reason={root ? null : "Choose a project first."}>
              <Button size="sm" variant="primary" data-tour="rules-add" disabled={!root} aria-expanded={draft !== null} onClick={() => (draft ? setDraft(null) : openForm())}>
                <Icon name="plus" size={16} />
                Add rule
              </Button>
            </DisabledReason>
          )}
        </Toolbar>
      }
    >
      <Page gap="lg">
        <ErrorNote message={pickError ?? status.error ?? sessions.error ?? org.error ?? local.error ?? change.error} />
        {canEdit && root && model.error && <ErrorNote title="Catalyst can’t check rules right now" message="Start the local model in Settings › Resources, then choose Recheck all." />}
        {canEdit && root && modelProblem && (
          <Callout tone="warn" action={<Button variant="secondary" size="sm" onClick={() => shell.openSettings("general")}>Open Settings</Button>}>
            {modelProblem}
          </Callout>
        )}
        {draft && root && canEdit && (
          <AddRuleForm
            draft={draft}
            busy={add.busy}
            error={add.error}
            onChange={(next) => { add.setError(null); setDraft(next); }}
            onSave={() => void saveDraft()}
            onCancel={() => { add.cancel(); setDraft(null); }}
            onAdvanced={() => {
              setEditing({ personal: draft.scope === "personal", text: draft.text, action: draft.mode });
              setDraft(null);
            }}
          />
        )}
        {softened && <Note role="status">{softened}</Note>}
        {canEdit && root && checker && (
          <Collapsible data-slot="rule-checker">
            <CollapsibleTrigger asChild>
              <Button variant="link" size="sm" className="px-0">Details</Button>
            </CollapsibleTrigger>
            <CollapsibleContent className="flex flex-wrap items-center gap-x-2">
              <Note>{checker}</Note>
              <Button variant="link" size="sm" onClick={() => shell.openSettings("general")}>Change model</Button>
            </CollapsibleContent>
          </Collapsible>
        )}
        <CompilationStatus operation={compilation} />
        {savedRule?.repo === root && (
          <TeamSuggestion topic="rules" when={canEdit && !modelProblem && !model.error && !compilation.running && !compilation.error && !status.error && !local.error}>
            <span className="mt-2 block font-mono text-xs text-foreground" data-user-content>{savedRule.text}</span>
          </TeamSuggestion>
        )}
        {probationNotices.map((r) => {
          const review = <Button variant="secondary" size="sm" onClick={() => setProbing({ id: r.label, personal: r.authority === "personal" })}>Review…</Button>;
          return offered(r) ? (
            <Callout key={ruleKey(r)} tone="brand" title="Ready to activate"
              action={<div className="flex shrink-0 items-center gap-2"><Button variant="tertiary" size="sm" onClick={() => putOff(r)}>Not now</Button>{review}</div>}>
              <span data-user-content>{ruleText(r)}</span>: {probationSummary(r)}
            </Callout>
          ) : (
            <Callout key={ruleKey(r)} tone="warn" title="Still testing" action={review}>
              <span data-user-content>{ruleText(r)}</span>: {probationSummary(r)}
            </Callout>
          );
        })}
        {compilation.reference && compilation.repo && (
          <div>
            <Button variant="secondary" onClick={() => setEditing({ id: compilation.reference?.id, personal: !!compilation.reference?.personal, recompile: true, repo: compilation.repo })}>
              Open recheck
            </Button>
          </div>
        )}
        {hasProbation && (
          <Note>{TESTING_NOTE}</Note>
        )}
        {body}
        {status.doc && (
          <Card title="Built-in checks" label="Built-in checks" right={<Button variant="link" size="sm" onClick={() => shell.openSettings("safety")}>Change…</Button>}>
            <SettingRow title="Risky actions" description="Catalyst warns about risky commands and misleading instructions." control={<Badge tone="warn">Warn</Badge>} />
            <SettingRow title={`Private data leaving this ${platform.strings.device}`} description={`Catalyst asks before detected private data leaves this ${platform.strings.device}.`} control={<Badge tone="brand">Ask</Badge>} />
            <SettingRow title="Protected files" description="Agents can’t change protected files." control={<Badge tone="err">Block</Badge>} />
          </Card>
        )}
        {root && !needsConnection && <CommitStamping repo={root} providers={governed} />}
      </Page>
      {deleting && root && (
        <ConfirmDialog title="Delete this rule?" icon="trash" destructive cancelLabel="Keep rule" confirmLabel="Delete rule" busy={remove.busy} onConfirm={() => void removeRule()} onCancel={() => setDeleting(null)}>
          <p data-user-content className="text-foreground">{deleting.text}</p>
          <p>Catalyst will stop checking it.</p>
          <ErrorNote message={remove.error} />
        </ConfirmDialog>
      )}
      {probingRule && root && canEdit && (
        <ProbationDialog rule={probingRule} repo={root} systemConfirm={platform.strings.systemConfirm} onClose={() => setProbing(null)} onChanged={() => local.reload()} />
      )}
      {editing && root && canEdit && (
        <RuleEditor
          // A different rule, or a new one, starts a fresh editor instead of keeping the last one's text.
          key={editing.id ?? "new"}
          repo={editing.repo ?? root}
          id={editing.id}
          initialText={editing.text}
          initialPaths={editing.paths}
          initialSelector={editing.saved && selectorOf(editing.saved)}
          initialAction={editing.action}
          policy={editing.saved && {
            written: writtenOf(editing.saved), effective: editing.saved.on_violation,
            status: editing.saved.status, method: editing.saved.method,
            failure: editing.saved.failure_behavior, note: editing.saved.note,
          }}
          recompile={editing.recompile}
          personal={editing.personal}
          reminder={editing.reminder}
          setting={editing.setting}
          onCancel={() => setEditing(null)}
          onDelete={editing.id && !editing.recompile ? () => {
            remove.setError(null);
            setDeleting({ id: editing.id!, text: editing.text ?? "", personal: editing.personal });
            setEditing(null);
          } : undefined}
          onSaved={(text) => {
            setEditing(null);
            setSavedRule(text ? { repo: editing.repo ?? root, text } : null);
            local.reload();
          }}
        />
      )}
    </Window>
  );
}

/** A toolbar button that is off says why on hover and focus; the wrapper takes them because the disabled button cannot. */
function DisabledReason({ reason, children }: { reason: string | null; children: ReactNode }) {
  if (!reason) return <>{children}</>;
  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <span tabIndex={0} className="inline-flex cursor-not-allowed rounded-md focus-visible:outline-2 focus-visible:outline-ring">{children}</span>
        </TooltipTrigger>
        <TooltipContent side="bottom">{reason}</TooltipContent>
      </Tooltip>
    </TooltipProvider>
  );
}

/**
 * Add rule, inline above the list: the rule's words, where it applies and what happens when it matches.
 * Save rule stays off while the words are empty. The full editor (file filters, an MCP operation, a
 * preview of what the rule stops) is one click away.
 */
function AddRuleForm({ draft, busy, error, onChange, onSave, onCancel, onAdvanced }: {
  draft: Draft; busy: boolean; error: string | null;
  onChange: (draft: Draft) => void; onSave: () => void; onCancel: () => void; onAdvanced: () => void;
}) {
  const empty = !draft.text.trim();
  return (
    <Card title="Add rule">
      <CardBody>
        <form aria-label="Add rule" className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (!empty) onSave(); }}>
          <Input aria-label="Rule" data-user-content autoFocus placeholder="Ask me before changing the database structure." value={draft.text} readOnly={busy}
            onChange={(e) => onChange({ ...draft, text: e.target.value })} />
          <Row wrap className="gap-x-4 gap-y-2">
            <Field label="Applies to">
              <Row><SegmentedControl label="Applies to" options={SCOPE_OPTIONS} value={draft.scope} disabled={busy} onChange={(scope) => onChange({ ...draft, scope })} /></Row>
            </Field>
            <Field label="When it matches">
              <Row><SegmentedControl label="When it matches" options={MODE_OPTIONS} value={draft.mode} disabled={busy} onChange={(mode) => onChange({ ...draft, mode })} /></Row>
            </Field>
          </Row>
          {/* As in the full editor's Activate now, a rule saved here acts as soon as it is saved. */}
          <Note>{MODE_HINT} {draft.mode === "block" ? "Block rules start in testing: Catalyst records what they would stop until you activate them." : "Warn and Ask rules apply from the moment you save them."}</Note>
          <ErrorNote message={error} />
          <Row wrap>
            <Button type="submit" variant="primary" disabled={empty || busy}>
              {busy && <Spinner />}
              {busy ? "Saving…" : "Save rule"}
            </Button>
            <Button variant="secondary" onClick={onCancel}>Cancel</Button>
            <Button variant="link" size="sm" className="ml-auto" disabled={busy} onClick={onAdvanced}>Open in full editor…</Button>
          </Row>
        </form>
      </CardBody>
    </Card>
  );
}

/**
 * A rule in probation: what it was checked against and would have stopped, each such action the developer
 * can confirm should have been stopped (asked out of band, never by the agent), and Arm rule, which makes it
 * stop what it would have stopped. Nothing arms a rule on its own.
 */
function ProbationDialog({ rule, repo, systemConfirm, onClose, onChanged }: { rule: ShownRule; repo: string; systemConfirm: string; onClose: () => void; onChanged: () => void }) {
  const arm = useCli();
  const confirm = useCli();
  const p = probationFor(rule);
  const flags = ["--repo", repo, ...(rule.authority === "personal" ? ["--personal"] : [])];
  const busy = arm.busy || confirm.busy;

  async function armRule() {
    const out = await arm.run(["rules", "arm", ...flags, rule.label]);
    if (!out || out.kind === "error") return;
    onChanged();
    onClose();
  }

  async function confirmReal(action: string) {
    const out = await confirm.run(["rules", "confirm-real", ...flags, rule.label, action]);
    if (out && out.kind !== "error") onChanged();
  }

  return (
    <Modal label="Rule in testing" title="Rule in testing" wide scrollBody actions={
      <>
        <Button variant="secondary" onClick={onClose} disabled={busy}>Close</Button>
        <Button variant="primary" onClick={() => void armRule()} disabled={busy || !checkedRule(rule)}>Activate rule</Button>
      </>
    }>
      <Stack>
        <p data-user-content className="text-sm text-foreground">{ruleText(rule)}</p>
        <p className="text-sm text-foreground">{probationSummary(rule)}</p>
        <Note>{TESTING_NOTE}</Note>
        {p && p.actions.length > 0 && (
          <DataTable className="border-t [&_td]:px-0 [&_td+td]:pl-3">
            <TableBody>
              {p.actions.map((a) => (
                <TableRow key={a.id}>
                  <TableCell className={FIT_CELL}>{new Date(a.at).toLocaleString()}</TableCell>
                  <TableCell className="min-w-32 text-xs">{[a.tool, a.undecided ? "could not decide; would have asked" : "would have stopped"].filter(Boolean).join(" · ")}</TableCell>
                  <TableCell className={cn(FIT_CELL, "text-right")}>
                    {a.confirmed_real ? <Badge tone="ok">Confirmed</Badge> : (
                      <Button variant="tertiary" size="sm" onClick={() => void confirmReal(a.id)} disabled={busy}>Should have stopped</Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </DataTable>
        )}
        {p && p.actions.length > 0 && <Note>Marking actions it should have stopped helps Catalyst decide when to suggest activating this rule. It isn’t used for anything else. {systemConfirm}</Note>}
        <ErrorNote message={arm.error ?? confirm.error} />
      </Stack>
    </Modal>
  );
}
