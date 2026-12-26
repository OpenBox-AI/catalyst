import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { useEffect, useId, useRef, useState } from "react";
import { cn } from "cn";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { pathsOf, ruleActionHint, type OperationSelector } from "../rules/form";
import { TableBody, TableCell, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { useApp, useCli } from "../app-context";
import type { CliOutcome } from "../cli/bridge";
import type { RuleModeSetting } from "../cli/types";
import { RuleModeControls } from "../rules/rule-mode-controls";
import { RuleScopeControls, scopePreview } from "../rules/rule-scope-controls";
import { CompilationStatus } from "../rules/CompilationStatus";
import { JUDGED_ACTIONS_HINT, NEW_RULE_ACTION, RULE_ACTIONS, compileInput, judgedAllows, flip, historyLines, parseCompiled, ruleActionLabel, ruleActionOf, setInput, unsupported, type Compiled, type Draft, type Example, type ReplayHistory, type RuleAction } from "../rules/form";
import { Button, Field, PopUp, SegmentedControl } from "../ui/controls";
import { CardBody, DataTable, FIT_CELL, Note, Row, Stack } from "../ui/layout";
import { Badge, Card, ErrorNote, Modal, Spinner, type Tone } from "../ui/parts";

const NEEDS_NEWER_CLI = "Update Catalyst to edit rules.";

/** A rule file or its check, in the design system's code block. */
const CODE = "max-h-85 overflow-auto rounded-md border bg-secondary p-3 font-mono text-xs text-foreground";

/** Who a rule applies to: everyone in the repository (its rule file), or only this developer (their personal file). */
const SCOPES = [{ value: "repo", label: "This project" }, { value: "personal", label: "Only me" }];

function bodyOf(out: CliOutcome): Record<string, unknown> | null {
  if (out.kind === "result") return out.body;
  if (out.kind === "document") return out.body;
  return null;
}

/** How a rule is checked, in a few words: a clear rule, one that needs judgement, or not yet. */
export function methodLabel(method: unknown): string {
  if (method === "exact") return "Clear rule";
  if (method === "judged") return "Needs judgment";
  return "Not ready yet";
}

/** How a rule is checked, as a badge; "Rechecking…" with a spinner while it is being checked again. */
export function MethodBadge({ method, rechecking }: { method: unknown; rechecking?: boolean }) {
  const tone: Tone = !rechecking && method !== "exact" && method !== "judged" ? "warn" : "gray";
  return (
    <Badge tone={tone}>
      {rechecking && <Spinner />}
      {rechecking ? "Rechecking…" : methodLabel(method)}
    </Badge>
  );
}

/** What a workflow reminder is, wherever its badge is shown. */
export const WORKFLOW_REMINDER = "Catalyst reminds the agent of this rule at the time you choose.";

/** An AI-judged rule that compilation on this Mac classed as workflow: OpenBox reminds the agent of it instead of checking each action. */
export const isWorkflowReminder = (method: unknown, ruleClass: unknown) => method === "judged" && ruleClass === "workflow";

/** The read-only badge of a workflow reminder, its explanation as the badge's help text. */
export function WorkflowBadge() {
  return (
    <span className="inline-flex" title={WORKFLOW_REMINDER}>
      <Badge>Reminder</Badge>
    </span>
  );
}

/** How many recorded actions the editor names; `openbox rules test` lists them all. */
const SHOWN_ACTIONS = 5;

/** The check replayed over this repository's recorded actions, beside the model's examples. */
function RecordedHistory({ history }: { history: ReplayHistory }) {
  const samples = [
    ...(history.diff?.newly_passed ?? []).map(a => ({ ...a, change: "Would stop → would allow" })),
    ...(history.diff?.newly_held ?? []).map(a => ({ ...a, change: "Would allow → would stop" })),
    ...(history.diff?.marked_real_passed ?? []).map(a => ({ ...a, change: "Would stop → would allow" })),
    ...(history.matches ?? []).map(a => ({ ...a, change: "" })),
  ];
  const actions = history.counts_only ? [] : samples.filter((a, i) =>
    samples.findIndex(b => b.at === a.at && b.action === a.action) === i).slice(0, SHOWN_ACTIONS);
  return (
    <Stack gap="sm" className="border-t pt-3">
      <p className="text-sm font-medium text-foreground">On recorded history</p>
      {historyLines(history).map((line) => <p key={line} className="text-sm text-muted-foreground">{line}</p>)}
      {actions.length > 0 && (
        <ul className="space-y-1">
          {actions.map((a, i) => (
            <li key={`${a.at}-${i}`} className="font-mono text-xs wrap-anywhere text-foreground" data-user-content>
              {a.change && `${a.change} · `}{a.at.slice(0, 16).replace("T", " ")} {a.action}{a.marked_real ? " (you said it should have stopped)" : a.held_then ? " (stopped at the time)" : ""}
            </li>
          ))}
        </ul>
      )}
    </Stack>
  );
}

const ACTION_TONE: Record<RuleAction, Tone> ={ warn: "warn", acknowledge: "brand", block: "err", approve: "gray" };

export function ActionBadge({ onViolation, method }: { onViolation: unknown; method?: unknown }) {
  const action = ruleActionOf(onViolation, method);
  return action ? <Badge tone={ACTION_TONE[action]}>{ruleActionLabel(action)}</Badge> : null;
}

interface Policy {
  written?: string;
  effective?: string;
  method?: unknown;
  status?: string;
  failure?: string;
  note?: unknown;
}

function PolicySummary({ policy, title }: { policy: Policy; title: string }) {
  const action = ruleActionOf(policy.effective, policy.method);
  return <Stack gap="sm">
    <Row className="flex-wrap">
      <span className="text-sm font-medium">{title}</span>
      {policy.status && <Badge>{policy.status}</Badge>}
      {action && <ActionBadge onViolation={action} />}
    </Row>
    {policy.failure && <Note>When unavailable: {policy.failure}</Note>}
    {typeof policy.note === "string" && policy.note && <Note>{policy.note}</Note>}
  </Stack>;
}

function selectorError(selector?: OperationSelector): string | undefined {
  if (!selector) return;
  if (![selector.server, selector.operation].every(s => /^[a-zA-Z0-9_.-]{1,128}$/.test(s) && !s.includes("__"))) {
    return "Enter exact names up to 128 characters. Use letters, numbers, dots, hyphens or single underscores.";
  }
  if (selector.version === 1 && selector.review_above_pence === undefined) return;
  if (selector.version !== 2 || selector.operation !== "transfer_funds") return "Catalyst can’t limit a rule to this action yet.";
  if (!Number.isSafeInteger(selector.review_above_pence) || (selector.review_above_pence ?? 0) <= 0) return "Enter an amount in pounds, for example 50.00.";
}

export default function RuleEditor(props: { repo: string; id?: string; initialText?: string; initialPaths?: string[]; initialSelector?: OperationSelector; policy?: Policy; personal?: boolean; /** A new rule's response, as chosen on the Rules page's Add rule form. */ initialAction?: RuleAction; recompile?: boolean; reminder?: boolean; setting?: RuleModeSetting; /** After a save; a rule's own text saved through review comes with it. */ onSaved: (savedText?: string) => void; onCancel?: () => void; onDelete?: () => void }) {
  const id = useId();
  const { platform, compilation } = useApp();
  const compile = useCli();
  const { cancel: cancelDraftCheck } = compile;
  const save = useCli();
  const modeSave = useCli();
  const [draft, setDraft] = useState<Draft>({ text: props.initialText ?? "", paths: props.initialPaths?.join(", ") ?? "", selector: props.initialSelector });
  const [choice, setChoice] = useState<RuleAction | undefined>(props.id ? undefined : props.initialAction);
  /** Whether a new Block rule stops actions from the start, or only records what it would have stopped. */
  const [enforceNow, setEnforceNow] = useState(true);
  /** The check turned out to be AI-judged, so a chosen Block became Ask Me. */
  const [softened, setSoftened] = useState(false);
  const [personal, setPersonal] = useState(Boolean(props.personal));
  /** The payment limit as typed, in pounds; the rule stores it in pence. */
  const [pounds, setPounds] = useState(props.initialSelector?.review_above_pence !== undefined ? String(props.initialSelector.review_above_pence / 100) : "");
  const [current, setCurrent] = useState<{ check: Compiled | null } | null>(null);
  const [corrections, setCorrections] = useState<Example[]>([]);
  const [showExpr, setShowExpr] = useState(false);
  const [review, setReview] = useState<{ file: string; text: string; policy: Policy } | null>(null);
  const [checking, setChecking] = useState(false);
  const [showErrors, setShowErrors] = useState(false);
  const reviewStart = useRef<HTMLDivElement>(null);
  const revision = useRef(0);
  const inFlight = useRef(false);
  const committing = useRef(false);
  const localRecheck = useRef(false);
  useEffect(() => () => {
    revision.current += 1;
    cancelDraftCheck();
  }, [cancelDraftCheck]);
  useEffect(() => {
    if (review) reviewStart.current?.scrollIntoView?.({ block: "start" });
  }, [review]);
  const repoFlags = ["--repo", props.repo];
  const setFlags = personal ? [...repoFlags, "--personal"] : repoFlags;
  const close = props.onCancel ?? (() => undefined);
  const ownOperation = props.recompile && compilation.repo === props.repo && compilation.reference?.id === props.id && compilation.reference?.personal === personal;
  const busy = checking || save.busy || modeSave.busy || Boolean(props.recompile && compilation.running);
  const title = props.recompile ? "Recheck rule" : props.id ? "Edit rule" : "Add rule";
  // The class belongs to the saved words: rewording the rule classifies it again once it is saved.
  const reminder = Boolean(props.reminder) && (current?.check?.candidate?.rule.text ?? draft.text) === (props.initialText ?? "");
  const source = current?.check?.candidate?.rule;
  const selector = source?.selector ?? draft.selector;
  const transfer = selector?.version === 2;
  const method = current?.check?.method ?? props.policy?.method;
  const written = source?.on_violation ?? props.policy?.written;
  const action = choice ?? (props.id && written !== undefined ? ruleActionOf(written, method) : NEW_RULE_ACTION);
  const requiresAsk = transfer && (choice ?? written) !== "acknowledge";
  const paths = source ? source.paths ?? [] : pathsOf(draft);
  const transferHasFilter = transfer && paths.length > 0 && !(paths.length === 1 && paths[0] === "**");
  const invalidScope = selectorError(selector) ?? (transferHasFilter
    ? "Payment rules don’t use files. Clear the files box so the rule can check payments."
    : requiresAsk ? "Payment rules can only use Ask." : undefined);
  // How the words on screen are checked: by the latest check, or as saved while they are unchanged.
  const unchanged = draft.text === (props.initialText ?? "") && draft.paths === (props.initialPaths?.join(", ") ?? "");
  const judged = (current?.check?.method ?? (props.id && unchanged ? props.policy?.method : undefined)) === "judged";
  // Approval Required is shown only on a rule that already has it.
  // A rule that needs judgement never offers Block (unless it is already saved with it): no greyed-out choice.
  const actionOptions = [...RULE_ACTIONS, ...(written === "approve" ? (["approve"] as const) : [])].filter((value) => !(judged && !transfer && !judgedAllows(value) && written !== value)).map((value) => ({
    value,
    label: ruleActionLabel(value),
    disabled: Boolean(props.recompile || busy || (transfer ? value !== "acknowledge" : judged && !judgedAllows(value) && written !== value)),
  }));
  const newBlock = !props.id && !transfer && action === "block";
  const actionHint = transfer
    ? "Only a person can approve a paused payment. An agent can’t approve it."
    : [
        softened ? "This rule needs judgement, so Block changed to Ask." : "",
        action ? ruleActionHint(action) : "Catalyst didn’t recognize that answer, so your saved choice stays.",
        judged ? JUDGED_ACTIONS_HINT : "",
      ].filter(Boolean).join(" ");
  useEffect(() => {
    if (localRecheck.current || !ownOperation || compilation.running || !compilation.outcome) return;
    const body = bodyOf(compilation.outcome);
    const check = body ? parseCompiled(body) : null;
    if (check?.candidate) setCurrent({ check });
  }, [ownOperation, compilation.outcome, compilation.running]);

  function invalidate() {
    revision.current += 1;
    setCurrent(null);
    setReview(null);
    setShowExpr(false);
    setShowErrors(false);
    setSoftened(false);
  }

  function updateSelector(next?: OperationSelector) {
    invalidate();
    setCorrections([]);
    setDraft({ ...draft, selector: next });
  }

  function saveInput(check: Compiled, feedback: Example[], chosen = choice) {
    if (props.recompile && check.candidate) return { id: props.id, recompile: check.candidate };
    const onViolation = chosen ?? (props.id ? undefined : NEW_RULE_ACTION);
    const status = !props.id && onViolation === "block" && enforceNow ? { status: "active" } : {};
    return { ...setInput(draft, props.id, feedback, onViolation), ...status, compiled: check.payload };
  }

  async function compileRule(feedback: Example[]): Promise<Compiled | null> {
    if (props.recompile) localRecheck.current = true;
    const out = props.recompile && props.id
      ? await compilation.start(props.repo, { id: props.id, personal }, { feedback: feedback.map(e => ({ example: e.action, expected: e.expect })) })
      : await compile.run(["rules", "compile", ...repoFlags], compileInput(draft, feedback, props.id ? { id: props.id, personal } : undefined));
    if (!out) return null;
    if (unsupported(out)) {
      compile.setError(NEEDS_NEWER_CLI);
      return null;
    }
    if (out.kind === "error") {
      compile.setError(out.message || "Catalyst couldn’t check this rule. Make sure your default model is signed in (Settings › General).");
      return null;
    }
    const body = bodyOf(out);
    const check = body ? parseCompiled(body) : null;
    if (props.recompile && !check?.candidate) {
      compile.setError(NEEDS_NEWER_CLI);
      return null;
    }
    if (!check) {
      compile.setError("This version of Catalyst can’t show this check.");
      return null;
    }
    return check;
  }

  async function check(feedback: Example[] = corrections, reuse = false) {
    if (inFlight.current || committing.current) return;
    inFlight.current = true;
    setChecking(true);
    setReview(null);
    setShowErrors(true);
    compile.setError(null);
    save.setError(null);
    const run = ++revision.current;
    try {
      const result = reuse && current?.check?.candidate ? current.check : await compileRule(feedback);
      if (run !== revision.current) return;
      setCurrent({ check: result });
      // A judged check cannot block, so the review shows Ask instead of failing on save. That includes a
      // new rule left on its default, Block.
      const effective = choice ?? (props.id ? undefined : NEW_RULE_ACTION);
      const soften = result?.method === "judged" && effective === "block" && written !== "block";
      const chosen = soften ? "acknowledge" : choice;
      if (soften) {
        setChoice("acknowledge");
        setSoftened(true);
      }
      // An omitted compiled check would let the CLI compile again on save, outside this review.
      if (!result) return;
      const out = await save.run(["rules", "set", ...setFlags, "--dry-run"], saveInput(result, feedback, chosen));
      if (run !== revision.current) return;
      const body = out ? bodyOf(out) : null;
      if (!body) return;
      const file = typeof body.file === "string" ? body.file : personal ? "~/.openbox/rules.yaml" : ".openbox/constraints.yaml";
      const candidate = result.candidate;
      const policy = {
        status: typeof body.status === "string" ? body.status : candidate?.rule.status,
        effective: typeof body.on_violation === "string" ? body.on_violation : action ?? "unknown",
        failure: typeof body.failure_behavior === "string" ? body.failure_behavior : undefined,
        note: body.note, method: result.method,
      };
      setReview(candidate
        ? { policy, file: typeof body.lock_file === "string" ? body.lock_file : file,
            text: candidate.rule.selector?.version === 2 || transfer
              ? candidate.rule.text
              : [candidate.rule.text, `Files: ${candidate.rule.paths?.join(", ") || "all files"}`, `Current: ${methodLabel(candidate.current?.method)}`, `Proposed: ${methodLabel(result.method)}`, result.explanation].join("\n\n") }
        : { policy, file, text: typeof body.rule_file === "string" ? body.rule_file : JSON.stringify(body, null, 2) });
    } finally {
      inFlight.current = false;
      setChecking(false);
    }
  }

  function markWrong(e: Example) {
    const next = [...corrections.filter((c) => c.action !== e.action), flip(e)];
    setCorrections(next);
    void check(next);
  }

  async function commit() {
    if (!review || !current?.check || inFlight.current || committing.current) return;
    committing.current = true;
    try {
      const out = await save.run(["rules", "set", ...setFlags], saveInput(current.check, corrections));
      if (out && bodyOf(out)) props.onSaved(draft.text.trim() || undefined);
    } finally {
      committing.current = false;
    }
  }

  const actions = (
    <>
      {props.onDelete && props.id && !props.recompile && (
        <Button variant="danger-secondary" className="mr-auto" onClick={props.onDelete} disabled={save.busy || modeSave.busy}>
          Delete…
        </Button>
      )}
      <Button variant="secondary" onClick={() => { revision.current += 1; close(); }} disabled={modeSave.busy || (save.busy && !checking)} data-tour="rule-editor-cancel">
        Cancel
      </Button>
      <Button variant="primary" data-tour="rule-editor-check" disabled={busy || Boolean(invalidScope) || (!props.recompile && !draft.text.trim())}
        onClick={() => void (review ? commit() : check(corrections, true))}>
        {checking && <Spinner />}
        {checking ? "Checking…" : review ? "Confirm" : title}
      </Button>
    </>
  );

  const fileReview = review && (
    <Stack gap="sm">
      <p className="font-mono text-xs text-muted-foreground wrap-anywhere" data-user-content>{review.file}</p>
      <pre className={CODE} data-user-content>{review.text}</pre>
      <Note>
        Catalyst saves your rule and this check together.{" "}
        {platform.strings.systemConfirm}
      </Note>
    </Stack>
  );

  return (
    <Modal label={title} title={title} wide scrollBody actions={actions}>
      <Stack>
        {/* What the rule says and where it applies: the product tour points at this group. */}
        <Stack data-tour="rule-editor-text">
          <Field label="What should your agents never do?" htmlFor={`${id}-text`} hint={reminder ? WORKFLOW_REMINDER : "Catalyst’s model turns your rule into a check. The preview uses what’s already been recorded."}>
            <Textarea
              id={`${id}-text`}
              rows={4}
              placeholder="For example: Never commit .env files"
              readOnly={modeSave.busy || props.recompile || (save.busy && !checking)}
              autoFocus={!props.recompile}
              value={current?.check?.candidate?.rule.text ?? draft.text}
              onChange={(e) => { invalidate(); setCorrections([]); setDraft({ ...draft, text: e.target.value }); }}
            />
          </Field>
          <Field label="Only for these files (optional)" htmlFor={`${id}-paths`} hint="File or folder names, separated by commas. Use * to match any name.">
            <Input
              id={`${id}-paths`}
              className="font-mono text-xs"
              readOnly={modeSave.busy || props.recompile || (save.busy && !checking)}
              value={current?.check?.candidate?.rule.paths?.join(", ") ?? draft.paths}
              onChange={(e) => { invalidate(); setCorrections([]); setDraft({ ...draft, paths: e.target.value }); }}
              placeholder="desktop/**/*.tsx"
            />
          </Field>
          <Collapsible defaultOpen={Boolean(props.initialSelector)}>
            <CollapsibleTrigger asChild>
              <Button variant="link" size="sm" className="self-start px-0">Advanced</Button>
            </CollapsibleTrigger>
            <CollapsibleContent className="flex flex-col gap-3">
              <label className="flex items-center gap-2 text-sm">
                <Switch size="sm" checked={Boolean(selector)} disabled={busy || props.recompile || Boolean(props.initialSelector)}
                  onCheckedChange={enabled => updateSelector(enabled ? { version: 1, server: "", operation: "" } : undefined)} />
                Limit to one connected app’s action
              </label>
              {selector && <>
                <div className="grid grid-cols-2 gap-3">
                  <Field label="Connected app" htmlFor={`${id}-server`}>
                    <Input id={`${id}-server`} value={selector.server} readOnly={busy || props.recompile}
                      onChange={e => updateSelector({ ...selector, server: e.target.value })} />
                  </Field>
                  <Field label="Action" htmlFor={`${id}-operation`}>
                    <Input id={`${id}-operation`} value={selector.operation} readOnly={busy || props.recompile || selector.version === 2}
                      onChange={e => updateSelector({ ...selector, operation: e.target.value })} />
                  </Field>
                </div>
                {selector.operation === "transfer_funds" && import.meta.env.DEV && <label className="flex items-center gap-2 text-sm">
                  <Switch size="sm" checked={selector.version === 2} disabled={busy || props.recompile || props.initialSelector?.version === 2}
                    onCheckedChange={enabled => updateSelector({ version: enabled ? 2 : 1, server: selector.server, operation: selector.operation })} />
                  Check amount and whether I’ve paid them before
                </label>}
                {selector.version === 2 && <Field label="Ask me for payments over (£)" htmlFor={`${id}-limit`}
                  hint="Once active, the rule pauses payments over this amount, payments to someone new, and any payment Catalyst can’t check properly.">
                  <Input id={`${id}-limit`} inputMode="decimal" value={pounds} readOnly={busy || props.recompile}
                    onChange={e => {
                      if (!/^\d*(\.\d{0,2})?$/.test(e.target.value)) return;
                      setPounds(e.target.value);
                      updateSelector({ ...selector, review_above_pence: e.target.value ? Math.round(Number(e.target.value) * 100) : undefined });
                    }} />
                </Field>}
                {invalidScope && <Note>{invalidScope}</Note>}
              </>}
            </CollapsibleContent>
          </Collapsible>
          <Field label="Applies to">
            {/* A rule stays in the file it lives in; only a new one chooses. */}
            <PopUp label="Applies to" value={personal ? "personal" : "repo"} onChange={(v) => { invalidate(); setPersonal(v === "personal"); }} items={SCOPES} disabled={Boolean(props.id) || (save.busy && !checking)} className="w-48" />
          </Field>
          {props.policy && <PolicySummary title="Now" policy={props.policy} />}
          <Field label="What happens" hint={actionHint}>
            {/* The Row keeps the switch as wide as its choices instead of the whole field. */}
            <Row>
              <SegmentedControl
                label="What happens"
                options={actionOptions}
                value={requiresAsk && !written && !choice && props.id ? null : action}
                onChange={v => { if (v !== action || requiresAsk) { invalidate(); setChoice(v === written ? undefined : v); } }}
              />
            </Row>
          </Field>
          {newBlock && (
            <div className="flex flex-col gap-1">
              <label className="flex items-center gap-2 text-sm">
                <Switch size="sm" checked={enforceNow} disabled={busy} onCheckedChange={on => { invalidate(); setEnforceNow(on); }} />
                Activate now
              </label>
              <Note>{enforceNow
                ? "Matching actions are stopped as soon as you save."
                : "Nothing is stopped yet. Catalyst records what the rule would have stopped until you choose Activate rule."}</Note>
            </div>
          )}
          {!transfer && props.id && props.setting?.mode && props.setting.text_hash && !props.recompile && !review &&
            !choice && draft.selector === props.initialSelector && draft.text === props.initialText && draft.paths === (props.initialPaths ?? []).join(", ") && <>
              <RuleModeControls setting={props.setting} disabled={busy} save={async args => {
                const out = await modeSave.run(["rules", "mode", props.id!, ...args, ...setFlags, "--expected-text-hash", props.setting!.text_hash!]);
                if (out?.kind === "document" || (out?.kind === "result" && out.ok)) props.onSaved();
              }} />
              {props.setting.scope_review && props.setting.mode === "enforcement" && <RuleScopeControls setting={props.setting} disabled={busy}
                preview={async about => scopePreview(await modeSave.run(["rules", "scope", props.id!, ...about, "--preview", ...setFlags, "--expected-text-hash", props.setting!.text_hash!]))}
                save={async about => {
                  const out = await modeSave.run(["rules", "scope", props.id!, ...about, ...setFlags, "--expected-text-hash", props.setting!.text_hash!]);
                  if (out?.kind === "document" || (out?.kind === "result" && out.ok)) props.onSaved();
                }} />}
              {modeSave.busy && <p role="status" className="text-sm text-muted-foreground">Saving…</p>}
              <ErrorNote message={modeSave.error} />
            </>}
        </Stack>
        <p role="status" className="sr-only">{checking ? "Checking rule" : review ? "Rule review ready. Review the proposed change before confirming." : ""}</p>
        {ownOperation && <CompilationStatus operation={compilation} />}
        {showErrors && <ErrorNote message={compile.error} />}
        {current && (
          <div ref={reviewStart}>
            <Card title="How Catalyst checks it" right={<Row className="flex-wrap justify-end">
              <MethodBadge method={transfer && current.check ? "exact" : current.check?.method} rechecking={checking} />
              {!transfer && reminder && !checking && current.check?.method === "judged" && <WorkflowBadge />}
              <Button variant="secondary" size="sm" onClick={() => void check()} disabled={busy || Boolean(invalidScope)}>Check again</Button>
            </Row>}>
              <CardBody>
                {current.check ? (
                  <Stack gap="sm">
                    {review && <PolicySummary title="After this change" policy={review.policy} />}
                    {transfer && <p className="text-sm text-foreground">
                      Payments over £{((selector.review_above_pence ?? 0) / 100).toFixed(2)}, or to someone new, are paused for you to approve. Catalyst also pauses a payment it can’t check properly.
                    </p>}
                    {!transfer && current.check.model && <Note>Model: {current.check.model}</Note>}
                    {!transfer && current.check.candidate && (
                      <p className="text-sm text-foreground">
                        Current: {current.check.candidate.current ? methodLabel(current.check.candidate.current.method) : "Not ready yet"}. Proposed: {methodLabel(current.check.method)}.
                      </p>
                    )}
                    {!transfer && <p className="text-sm text-foreground">{current.check.explanation}</p>}
                    {!transfer && current.check.examples.length > 0 && (
                      <DataTable className="border-t [&_td]:px-0 [&_td+td]:pl-3">
                        <TableBody>
                          {current.check.examples.map((e) => (
                            <TableRow key={e.action}>
                              <TableCell className={FIT_CELL}>
                                {e.expect === "block"
                                  ? <Badge tone="warn" dot>{action === "warn" ? "Would warn" : "Stops"}</Badge>
                                  : <Badge tone="ok" dot>{action === "warn" ? "No warning" : "Lets through"}</Badge>}
                              </TableCell>
                              <TableCell className="min-w-32 font-mono text-xs wrap-anywhere">{e.action}</TableCell>
                              <TableCell className={cn(FIT_CELL, "text-right")}>
                                <Button variant="tertiary" size="sm" onClick={() => markWrong(e)} disabled={busy}>
                                  Wrong?
                                </Button>
                              </TableCell>
                            </TableRow>
                          ))}
                        </TableBody>
                      </DataTable>
                    )}
                    {!transfer && corrections.length > 0 && <Note>(corrected)</Note>}
                    {current.check.history ? <RecordedHistory history={current.check.history} /> : <Note>Recorded history unavailable.</Note>}
                    {!transfer && current.check.expression && (
                      <>
                        <Row>
                          <Button variant="link" className="h-auto px-0" onClick={() => setShowExpr((v) => !v)}>
                            {showExpr ? "Hide technical check" : "Show technical check"}
                          </Button>
                        </Row>
                        {showExpr && <pre className={`${CODE} whitespace-pre-wrap wrap-anywhere`}>{current.check.expression}</pre>}
                      </>
                    )}
                  </Stack>
                ) : (
                  <p className="text-sm text-foreground">Catalyst couldn’t check this rule. Try again to review the change before confirming.</p>
                )}
              </CardBody>
            </Card>
          </div>
        )}
        {review && (
          <Card title="Review change">
            <CardBody>{fileReview}</CardBody>
          </Card>
        )}
        {showErrors && <ErrorNote message={save.error} />}
      </Stack>
    </Modal>
  );
}
