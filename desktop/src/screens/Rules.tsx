import { type KeyboardEvent, useEffect, useState } from "react";
import { cn } from "cn";
import { TableBody, TableCell, TableRow } from "@/components/ui/table";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { isLocalRules, isRules, isSessionList, isStatus, type Rule, type RuleModeSetting } from "../cli/types";
import { CompilationStatus } from "../rules/CompilationStatus";
import type { OperationSelector } from "../rules/form";
import { isCompilationModel } from "../rules/compilation";
import { offerPutOff, probationAdvice, probationLine, probationOf, putOffOffer, type Probation } from "../rules/probation";
import { Callout } from "../ui/callout";
import { Button, PopUp, RowMenu, SearchField } from "../ui/controls";
import { useMenuCommand } from "../ui/menu";
import { Paged } from "../ui/Pager";
import { CardBody, DataTable, FIT_CELL, Note, OPENS, Page, SettingRow, Stack } from "../ui/layout";
import { Badge, Card, ConfirmDialog, EmptyState, ErrorNote, Loading, Modal, humanize, toolName } from "../ui/parts";
import { projectName } from "../ui/sections";
import { Icon } from "../ui/icons";
import { Toolbar, Window, useShell } from "../ui/window";
import CommitStamping from "./commit-stamping";
import { effortLabel, modelName } from "./DefaultModel";
import RuleEditor, { ActionBadge, MethodBadge, WorkflowBadge, isWorkflowReminder } from "./RuleEditor";

type ShownRule = Rule & RuleModeSetting & { authority?: string; source_file?: string; method?: unknown; explanation?: unknown; text?: unknown; on_violation_written?: unknown; note?: unknown; failure_behavior?: string; class?: unknown; probation?: unknown };

/** Whether a rule has a compiled check: exact or AI-judged. */
const checkedRule = (r: ShownRule) => r.method === "exact" || r.method === "judged";

/** A rule in probation is checked like an active one, so one with no check yet is rechecked too. */
const awaitsCheck = (r: ShownRule) => (r.status === "active" || r.status === "probation") && !checkedRule(r);

const inProbation = (r: ShownRule) => r.status === "probation";

/** A rule in probation's figures, when the CLI measured them (it reports none for a rule not checked yet). */
const probationFor = (r: ShownRule): Probation | undefined => (inProbation(r) ? probationOf(r.probation) : undefined);

/** What a rule in probation's row says under its text. */
function probationSummary(r: ShownRule): string {
  const p = probationFor(r);
  if (!p) return checkedRule(r) ? "In probation." : "In probation and not checked yet; it can be armed once it is.";
  return [probationLine(p), probationAdvice(p)].filter(Boolean).join(" ");
}

const reminderOf = (r: ShownRule) => selectorOf(r)?.version !== 2 && r.method === "judged" && (r.mode ? r.mode === "reminder" : isWorkflowReminder(r.method, r.class));

const writtenOf = (r: ShownRule): string => typeof r.on_violation_written === "string" ? r.on_violation_written : r.on_violation;

/** Rules the developer may edit here; org and group rules are read-only, as in the CLI. */
const EDITABLE = new Set(["repo", "personal"]);
const editable = (r: ShownRule) => EDITABLE.has(r.authority ?? "");

/** Where an organization-mode rule comes from, in the order the cards appear. */
const ORG_SCOPES: [string, string][] = [
  ["org", "Organization"],
  ["group", "Your Groups"],
  ["repo", "This Repository"],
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
 * effort when the CLI reports one other than the agent's default. Jev, not this model, checks each action.
 */
function checkerLine(provider: string, model: string | undefined, effort: string | undefined, device: string): string {
  const name = !model || model === "default" ? `${toolName(provider)}'s default model` : `${modelName(model)} · ${toolName(provider)}`;
  return `New rules are checked with ${name}${effort && effort !== "default" ? `, ${effortLabel(effort)} effort` : ""}. Jev checks each action against them on this ${device}.`;
}

/** A rule not checked yet has no rule_uid; its file and id name it. */
const ruleKey = (r: ShownRule) => r.rule_uid || `${r.source_file ?? r.scope_type}#${r.label}`;

const selectorOf = (r: ShownRule) => (r.trigger as { selector?: OperationSelector } | null)?.selector;

type Editing = { id?: string; text?: string; personal: boolean; recompile?: boolean; paths?: string[]; repo?: string; reminder?: boolean; setting?: RuleModeSetting; saved?: ShownRule };
type Deleting = { id: string; text: string; personal: boolean };

/**
 * The rules in effect for a repository: in Personal mode the repository's own and the developer's
 * (each opens Edit Rule; ⋯ also rechecks or deletes it), in organization mode the organization's,
 * read-only, per agent. The toolbar picks the repository (or adds one), searches, rechecks the rules
 * not checked yet and adds a rule. Commit stamping for the repository sits underneath.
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
  // The rule in probation whose figures are open, by id and file; read from the current rules on each render.
  const [probing, setProbing] = useState<{ id: string; personal: boolean } | null>(null);
  // Arming offers put off in this view ("Not Now"), by rule and revision: hidden here even where storage cannot keep them.
  const [notNow, setNotNow] = useState<string[]>([]);
  // A rule the window asked to open (from its activity), waiting for the repository's rules to be read.
  const [wanted, setWanted] = useState<string | null>(null);
  const remove = useCli();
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
  useEffect(() => {
    if (!compilation.revision || !compilation.repo) return;
    documents.reloadArgs(["rules", "show", "--local", "--repo", compilation.repo]);
  }, [compilation.revision, compilation.repo, documents]);

  /** `rules compile --all`: every rule not checked yet, here and in the developer's own file. */
  const recheckAll = () => {
    if (canRecheck && root) void compilation.start(root);
  };

  // Removing a rule loosens protection: the CLI asks macOS to confirm it out of band.
  async function removeRule() {
    if (!deleting || !root) return;
    const flags = ["--repo", root, ...(deleting.personal ? ["--personal"] : [])];
    const out = await remove.run(["rules", "set", ...flags], { id: deleting.id, remove: true });
    if (!out || out.kind === "error") return;
    setDeleting(null);
    local.reload();
  }

  async function chooseRepo() {
    setPickError(null);
    try {
      const picked = await platform.chooseFolder("Choose a repository");
      if (!picked) return;
      setChosen((list) => (list.includes(picked) ? list : [picked, ...list]));
      setRepo(picked);
    } catch {
      setPickError("OpenBox could not open the folder picker. Try again.");
    }
  }

  // File → New Rule waits until the screen knows whether it can add a rule (Personal, with a
  // repository), then opens Add Rule or is dropped, so it never opens one later on its own.
  const [wantsNew, setWantsNew] = useState(false);
  if (wantsNew && status.doc && (root || sessions.doc || sessions.error)) {
    setWantsNew(false);
    if (canEdit && root) setEditing({ personal: false });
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
  // Once the rules are read, the wanted rule opens in Edit Rule if this repository has it; either way it is no longer wanted.
  if (wanted !== null && loaded) {
    const rule = rules.find((r) => r.label === wanted && editable(r));
    setWanted(null);
    if (rule && canEdit) edit(rule);
  }
  const askDelete = (r: ShownRule) => {
    remove.setError(null);
    setDeleting({ id: r.label, text: ruleText(r), personal: r.authority === "personal" });
  };

  const ruleRow = (r: ShownRule) => {
    const text = ruleText(r);
    const mine = canEdit && editable(r);
    const onKeyDown = (e: KeyboardEvent<HTMLElement>) => {
      if (e.target !== e.currentTarget) return;
      if (e.key === "Enter" || e.key === " ") {
        e.preventDefault();
        edit(r);
      } else if (e.key === "Backspace" || e.key === "Delete") {
        e.preventDefault();
        askDelete(r);
      }
    };
    return (
      <SettingRow
        key={ruleKey(r)}
        // The product tour opens an AI-judged rule's editor, whose words ("An AI model checks…") fit it; a workflow reminder's do not.
        {...(mine ? { role: "button", tabIndex: 0, onClick: () => edit(r), onKeyDown, "data-tour": r.method === "judged" && !reminderOf(r) ? "rules-rule-judged" : "rules-rule" } : {})}
        className={cn("items-center", mine && OPENS, r.status === "disabled" && "opacity-60")}
        title={<span data-user-content className="block truncate font-normal" title={text}>{text}</span>}
        // An organization's rule has no editor to open, so how it is checked stays on its row.
        description={[
          selectorOf(r) && `${selectorOf(r)?.server} / ${selectorOf(r)?.operation}`,
          mine && inProbation(r) ? probationSummary(r)
            : !mine && typeof r.explanation === "string" ? r.explanation : undefined,
        ].filter(Boolean).join(" · ") || undefined}
        control={
          <>
            {/* The product tour points at the badge of the AI-judged rule it then opens. */}
            <span className="inline-flex" {...(mine && r.method === "judged" && !reminderOf(r) ? { "data-tour": "rules-badge" } : {})}>
              {r.status === "disabled" ? <Badge>Disabled</Badge> : <MethodBadge method={selectorOf(r)?.version === 2 && checkedRule(r) ? "exact" : r.method} rechecking={rechecking(r)} />}
            </span>
            {r.status !== "disabled" && !rechecking(r) && reminderOf(r) && <WorkflowBadge />}
            {r.status !== "disabled" && !rechecking(r) && r.method === "judged" && r.mode === "enforcement" && <Badge>Enforcement</Badge>}
            {mine && inProbation(r) && <Badge tone="warn">Probation</Badge>}
            {r.status !== "disabled" && !(r.method === "uncompiled" && (standalone || writtenOf(r) === "")) && (
              <ActionBadge onViolation={r.on_violation} method={r.method} />
            )}
            {mine && (
              <RowMenu
                label="Rule Actions"
                items={[
                  { label: "Edit…", shortcut: "↩", onSelect: () => edit(r) },
                  { label: "Recheck", disabled: compilation.running, onSelect: () => edit(r, true) },
                  ...(inProbation(r) ? [{ label: "Probation…", onSelect: () => setProbing({ id: r.label, personal: r.authority === "personal" }) }] : []),
                  "-",
                  { label: "Delete…", shortcut: "⌫", destructive: true, onSelect: () => askDelete(r) },
                ]}
              />
            )}
          </>
        }
      />
    );
  };

  const group = (title: string, list: ShownRule[], loading?: boolean) => {
    const shown = matching(list);
    return (
      <Card key={title} title={title} right={<Badge>{shown.length}</Badge>}>
        {loading ? (
          <CardBody><Loading label={`Loading ${title} rules…`} lines={2} /></CardBody>
        ) : shown.length === 0 ? (
          <EmptyState title={q ? "No matching rules" : "No rules"} />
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

  let body;
  if (status.doc && sessions.doc && !root) {
    body = (
      <Card>
        <EmptyState title="No repository yet">
          <p>Rules belong to a repository.</p>
          <Button variant="secondary" onClick={() => void chooseRepo()}>Add Repository…</Button>
        </EmptyState>
      </Card>
    );
  } else if (!showLocalRules && status.doc && root && !tool) {
    body = <Card><EmptyState title="No agents to show rules for" /></Card>;
  } else if (showLocalRules && root) {
    const waiting = !loaded && !local.error;
    body = (
      <>
        {group("This Repository", rules.filter((r) => r.authority !== "personal"), waiting)}
        {group("Only Me", rules.filter((r) => r.authority === "personal"), waiting)}
      </>
    );
  } else if (loaded) {
    const known = new Set(ORG_SCOPES.map(([s]) => s));
    const other = rules.filter((r) => !known.has(r.scope_type));
    body = (
      <>
        {rules.length === 0 && <Card><EmptyState title="No rules" /></Card>}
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
            <PopUp label="Repository" value={root ?? ""} onChange={setRepo} items={repos.map((r) => ({ value: r, label: projectName(r) }))} other="Add Repository…" onOther={() => void chooseRepo()} className="max-w-48" />
          )}
          <SearchField fold value={query} onChange={setQuery} />
          {canEdit && (
            <Button size="sm" variant="secondary" disabled={!canRecheck} onClick={recheckAll}>
              Recheck All
            </Button>
          )}
          {canEdit && (
            <Button size="sm" variant="primary" data-tour="rules-add" disabled={!root} onClick={() => setEditing({ personal: false })}>
              <Icon name="plus" size={16} />
              Add Rule
            </Button>
          )}
        </Toolbar>
      }
    >
      <Page gap="lg">
        <ErrorNote message={pickError ?? status.error ?? sessions.error ?? org.error ?? local.error} />
        {canEdit && root && <ErrorNote title="Couldn't read the rule model" message={model.error} />}
        {canEdit && root && modelProblem && (
          <Callout tone="warn" action={<Button variant="secondary" size="sm" onClick={() => shell.openSettings("general")}>Open Settings</Button>}>
            {modelProblem}
          </Callout>
        )}
        {canEdit && root && checker && (
          <div data-slot="rule-checker" className="flex flex-wrap items-center gap-x-2">
            <Note>{checker}</Note>
            <Button variant="link" size="sm" onClick={() => shell.openSettings("general")}>Change Model</Button>
          </div>
        )}
        <CompilationStatus operation={compilation} />
        {probationNotices.map((r) => {
          const review = <Button variant="secondary" size="sm" onClick={() => setProbing({ id: r.label, personal: r.authority === "personal" })}>Review…</Button>;
          return offered(r) ? (
            <Callout key={ruleKey(r)} tone="brand" title="Ready to Arm"
              action={<div className="flex shrink-0 items-center gap-2"><Button variant="tertiary" size="sm" onClick={() => putOff(r)}>Not Now</Button>{review}</div>}>
              <span data-user-content>{ruleText(r)}</span>: {probationSummary(r)}
            </Callout>
          ) : (
            <Callout key={ruleKey(r)} tone="warn" title="Still in Probation" action={review}>
              <span data-user-content>{ruleText(r)}</span>: {probationSummary(r)}
            </Callout>
          );
        })}
        {compilation.reference && compilation.repo && (
          <div>
            <Button variant="secondary" onClick={() => setEditing({ id: compilation.reference?.id, personal: !!compilation.reference?.personal, recompile: true, repo: compilation.repo })}>
              Open Recheck
            </Button>
          </div>
        )}
        {body}
        {root && !needsConnection && <CommitStamping repo={root} providers={governed} />}
      </Page>
      {deleting && root && (
        <ConfirmDialog title="Delete this rule?" icon="trash" destructive confirmLabel="Delete" busy={remove.busy} onConfirm={() => void removeRule()} onCancel={() => setDeleting(null)}>
          <p data-user-content className="text-foreground">{deleting.text}</p>
          <p>It's removed from the rule file and stops being checked.</p>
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
          onSaved={() => {
            setEditing(null);
            local.reload();
          }}
        />
      )}
    </Window>
  );
}

/**
 * A rule in probation: what it was checked against and would have stopped, each such action the developer
 * can confirm should have been stopped (asked out of band, never by the agent), and Arm Rule, which makes it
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
    <Modal label="Rule in Probation" title="Rule in Probation" wide scrollBody actions={
      <>
        <Button variant="secondary" onClick={onClose} disabled={busy}>Close</Button>
        <Button variant="primary" onClick={() => void armRule()} disabled={busy || !checkedRule(rule)}>Arm Rule</Button>
      </>
    }>
      <Stack>
        <p data-user-content className="text-sm text-foreground">{ruleText(rule)}</p>
        <p className="text-sm text-foreground">{probationSummary(rule)}</p>
        <Note>A rule in probation is checked on every call and stops nothing. Armed, it stops what it would have stopped.</Note>
        {p && p.actions.length > 0 && (
          <DataTable className="border-t [&_td]:px-0 [&_td+td]:pl-3">
            <TableBody>
              {p.actions.map((a) => (
                <TableRow key={a.id}>
                  <TableCell className={FIT_CELL}>{new Date(a.at).toLocaleString()}</TableCell>
                  <TableCell className="min-w-32 text-xs">{[a.tool, a.undecided ? "could not decide; would have asked" : "would have stopped"].filter(Boolean).join(" · ")}</TableCell>
                  <TableCell className={cn(FIT_CELL, "text-right")}>
                    {a.confirmed_real ? <Badge tone="ok">Confirmed Real</Badge> : (
                      <Button variant="tertiary" size="sm" onClick={() => void confirmReal(a.id)} disabled={busy}>Should Have Stopped</Button>
                    )}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </DataTable>
        )}
        {p && p.actions.length > 0 && <Note>Marking an action it should have stopped counts toward offering to arm this rule, and toward nothing else. {systemConfirm}</Note>}
        <ErrorNote message={arm.error ?? confirm.error} />
      </Stack>
    </Modal>
  );
}
