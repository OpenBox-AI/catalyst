import { useEffect, useId, useRef, useState } from "react";
import { cn } from "cn";
import { Input } from "@/components/ui/input";
import { TableBody, TableCell, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { useApp, useCli } from "../app-context";
import type { CliOutcome } from "../cli/bridge";
import type { RuleModeSetting } from "../cli/types";
import { RuleModeControls } from "../rules/rule-mode-controls";
import { CompilationStatus } from "../rules/CompilationStatus";
import { NEW_RULE_ACTION, compileInput, flip, historyLines, parseCompiled, ruleActionLabel, ruleActionOf, setInput, unsupported, type Compiled, type Draft, type Example, type ReplayHistory, type RuleAction } from "../rules/form";
import { Button, Field, PopUp, SegmentedControl } from "../ui/controls";
import { CardBody, DataTable, FIT_CELL, Note, Row, Stack } from "../ui/layout";
import { Badge, Card, ErrorNote, Modal, Spinner, type Tone } from "../ui/parts";

const NEEDS_NEWER_CLI = "Editing rules needs a newer OpenBox command-line tool. Update OpenBox, then try again.";

/** A rule file or its check, in the design system's code block. */
const CODE = "max-h-85 overflow-auto rounded-md border bg-secondary p-3 font-mono text-xs text-foreground";

/** Who a rule applies to: everyone in the repository (its rule file), or only this developer (their personal file). */
const SCOPES = [{ value: "repo", label: "This Repository" }, { value: "personal", label: "Only Me" }];

function bodyOf(out: CliOutcome): Record<string, unknown> | null {
  if (out.kind === "result") return out.body;
  if (out.kind === "document") return out.body;
  return null;
}

/** How a rule is checked, in a word or two: exactly, by an AI model, or not yet. */
export function methodLabel(method: unknown): string {
  if (method === "exact") return "Exact";
  if (method === "judged") return "AI-judged";
  return "Not Ready";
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
export const WORKFLOW_REMINDER = "OpenBox tells the agent this rule at its reminder moment.";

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
  const marked = history.diff?.marked_real_passed ?? [];
  const actions = [...marked, ...(history.matches ?? [])].slice(0, SHOWN_ACTIONS);
  return (
    <Stack gap="sm" className="border-t pt-3">
      <p className="text-sm font-medium text-foreground">On Recorded History</p>
      {historyLines(history).map((line) => <p key={line} className="text-sm text-muted-foreground">{line}</p>)}
      {actions.length > 0 && (
        <ul className="space-y-1">
          {actions.map((a, i) => (
            <li key={`${a.at}-${i}`} className="font-mono text-xs wrap-anywhere text-foreground" data-user-content>
              {a.at.slice(0, 16).replace("T", " ")} {a.action}{a.marked_real ? " (you marked it real)" : a.held_then ? " (held at the time)" : ""}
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

export default function RuleEditor(props: { repo: string; id?: string; initialText?: string; initialPaths?: string[]; personal?: boolean; recompile?: boolean; reminder?: boolean; setting?: RuleModeSetting; onSaved: () => void; onCancel?: () => void; onDelete?: () => void }) {
  const id = useId();
  const { platform, compilation } = useApp();
  const compile = useCli();
  const { cancel: cancelDraftCheck } = compile;
  const save = useCli();
  const modeSave = useCli();
  const [draft, setDraft] = useState<Draft>({ text: props.initialText ?? "", paths: props.initialPaths?.join(", ") ?? "" });
  const [personal, setPersonal] = useState(Boolean(props.personal));
  const [current, setCurrent] = useState<{ check: Compiled | null } | null>(null);
  const [corrections, setCorrections] = useState<Example[]>([]);
  const [showExpr, setShowExpr] = useState(false);
  const [review, setReview] = useState<{ file: string; text: string } | null>(null);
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
  const title = props.recompile ? "Recheck Rule" : props.id ? "Edit Rule" : "Add Rule";
  // The class belongs to the saved words: rewording the rule classifies it again once it is saved.
  const reminder = Boolean(props.reminder) && (current?.check?.candidate?.rule.text ?? draft.text) === (props.initialText ?? "");
  const actionOptions = (["warn", "block", "approve"] as const).map((value) => ({
    value,
    label: ruleActionLabel(value),
    disabled: value !== NEW_RULE_ACTION,
  }));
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
  }

  function saveInput(check: Compiled, feedback: Example[]) {
    if (props.recompile && check.candidate) return { id: props.id, recompile: check.candidate };
    return { ...setInput(draft, props.id, feedback, props.id ? undefined : NEW_RULE_ACTION), compiled: check.payload };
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
      compile.setError(out.message || "The rule could not be checked. Check the selected model in Settings.");
      return null;
    }
    const body = bodyOf(out);
    const check = body ? parseCompiled(body) : null;
    if (props.recompile && !check?.candidate) {
      compile.setError(NEEDS_NEWER_CLI);
      return null;
    }
    if (!check) {
      compile.setError("OpenBox returned a check this app cannot show.");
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
      // An omitted compiled check would let the CLI compile again on save, outside this review.
      if (!result) return;
      const out = await save.run(["rules", "set", ...setFlags, "--dry-run"], saveInput(result, feedback));
      if (run !== revision.current) return;
      const body = out ? bodyOf(out) : null;
      if (!body) return;
      const file = typeof body.file === "string" ? body.file : personal ? "~/.openbox/rules.yaml" : ".openbox/constraints.yaml";
      const candidate = result.candidate;
      setReview(candidate
        ? { file: typeof body.lock_file === "string" ? body.lock_file : file,
            text: [candidate.rule.text, `Files: ${candidate.rule.paths?.join(", ") || "all files"}`, `Current: ${methodLabel(candidate.current?.method)}`, `Proposed: ${methodLabel(result.method)}`, result.explanation].join("\n\n") }
        : { file, text: typeof body.rule_file === "string" ? body.rule_file : JSON.stringify(body, null, 2) });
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
      if (out && bodyOf(out)) props.onSaved();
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
      <Button variant="primary" data-tour="rule-editor-check" disabled={busy || (!props.recompile && !draft.text.trim())}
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
        {props.recompile ? "OpenBox saves the proposed check to the rule lockfile."
          : "OpenBox writes your words to the rule file and exactly this check to its lockfile."}{" "}
        {platform.strings.systemConfirm}
      </Note>
    </Stack>
  );

  return (
    <Modal label={title} title={title} wide scrollBody actions={actions}>
      <Stack>
        {/* What the rule says and where it applies: the product tour points at this group. */}
        <Stack data-tour="rule-editor-text">
          <Field label="Rule" htmlFor={`${id}-text`} hint={reminder ? WORKFLOW_REMINDER : "An AI model checks changes against this rule."}>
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
          <Field label="Only for these files (optional)" htmlFor={`${id}-paths`} hint="Paths or patterns, separated by commas.">
            <Input
              id={`${id}-paths`}
              className="font-mono text-xs"
              readOnly={modeSave.busy || props.recompile || (save.busy && !checking)}
              value={current?.check?.candidate?.rule.paths?.join(", ") ?? draft.paths}
              onChange={(e) => { invalidate(); setCorrections([]); setDraft({ ...draft, paths: e.target.value }); }}
              placeholder="desktop/**/*.tsx"
            />
          </Field>
          <Field label="Applies to">
            {/* A rule stays in the file it lives in; only a new one chooses. */}
            <PopUp label="Applies to" value={personal ? "personal" : "repo"} onChange={(v) => { invalidate(); setPersonal(v === "personal"); }} items={SCOPES} disabled={Boolean(props.id) || (save.busy && !checking)} className="w-48" />
          </Field>
          <Field label="When broken" hint={props.setting?.mode ? "In Personal mode, enforcement checks warn the agent when they find a violation." : "In Personal mode, Catalyst sends a warning to the coding harness. The agent decides how to respond."}>
            {/* The Row keeps the switch as wide as its choices instead of the whole field. */}
            <Row>
              <SegmentedControl
                label="When broken"
                options={actionOptions}
                value={NEW_RULE_ACTION}
                onChange={() => {}}
              />
            </Row>
          </Field>
          {props.id && props.setting?.mode && props.setting.text_hash && !props.recompile && !review &&
            draft.text === props.initialText && draft.paths === (props.initialPaths ?? []).join(", ") && <>
              <RuleModeControls setting={props.setting} disabled={busy} save={async args => {
                const out = await modeSave.run(["rules", "mode", props.id!, ...args, ...setFlags, "--expected-text-hash", props.setting!.text_hash!]);
                if (out?.kind === "document" || (out?.kind === "result" && out.ok)) props.onSaved();
              }} />
              {modeSave.busy && <p role="status" className="text-sm text-muted-foreground">Waiting for system confirmation…</p>}
              <ErrorNote message={modeSave.error} />
            </>}
        </Stack>
        <p role="status" className="sr-only">{checking ? "Checking rule" : review ? "Rule review ready. Review the proposed change before confirming." : ""}</p>
        {ownOperation && <CompilationStatus operation={compilation} />}
        {showErrors && <ErrorNote message={compile.error} />}
        {current && (
          <div ref={reviewStart}>
            <Card title="How OpenBox Checks It" right={<Row className="flex-wrap justify-end">
              <MethodBadge method={current.check?.method} rechecking={checking} />
              {reminder && !checking && current.check?.method === "judged" && <WorkflowBadge />}
              <Button variant="secondary" size="sm" onClick={() => void check()} disabled={busy}>Check Again</Button>
            </Row>}>
              <CardBody>
                {current.check ? (
                  <Stack gap="sm">
                    {current.check.model && <Note>Model: {current.check.model}</Note>}
                    {current.check.candidate && (
                      <p className="text-sm text-foreground">
                        Current: {current.check.candidate.current ? methodLabel(current.check.candidate.current.method) : "Not Ready"}. Proposed: {methodLabel(current.check.method)}.
                      </p>
                    )}
                    <p className="text-sm text-foreground">{current.check.explanation}</p>
                    {current.check.examples.length > 0 && (
                      <DataTable className="border-t [&_td]:px-0 [&_td+td]:pl-3">
                        <TableBody>
                          {current.check.examples.map((e) => (
                            <TableRow key={e.action}>
                              <TableCell className={FIT_CELL}>
                                {e.expect === "block" ? <Badge tone="warn" dot>Would warn</Badge> : <Badge tone="ok" dot>No warning</Badge>}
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
                    {corrections.length > 0 && <Note>(corrected)</Note>}
                    {current.check.history && <RecordedHistory history={current.check.history} />}
                    {current.check.expression && (
                      <>
                        <Row>
                          <Button variant="link" className="h-auto px-0" onClick={() => setShowExpr((v) => !v)}>
                            {showExpr ? "Hide Expression" : "Show Expression"}
                          </Button>
                        </Row>
                        {showExpr && <pre className={`${CODE} whitespace-pre-wrap wrap-anywhere`}>{current.check.expression}</pre>}
                      </>
                    )}
                  </Stack>
                ) : (
                  <p className="text-sm text-foreground">OpenBox could not check this rule. Try again to review the proposed change before confirming.</p>
                )}
              </CardBody>
            </Card>
          </div>
        )}
        {review && (
          <Card title="Review Change">
            <CardBody>{fileReview}</CardBody>
          </Card>
        )}
        {showErrors && <ErrorNote message={save.error} />}
      </Stack>
    </Modal>
  );
}
