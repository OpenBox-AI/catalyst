import { useState } from "react";
import { useApp, useCli } from "../app-context";
import type { TodayEntry } from "../cli/types";
import { USEFUL_BLOCK_LABEL, actionDetailsText, actionOf, headlineOf, outcomeText, verdictOf } from "../ui/findings";
import { Callout } from "../ui/callout";
import { Textarea } from "@/components/ui/textarea";
import { Button, Field } from "../ui/controls";
import { TechnicalDetails } from "../ui/disclosure";
import { FormActions, Heading, KeyValue, Note, Row, Stack, type KeyValueItem } from "../ui/layout";
import { Drawer, ErrorNote, Verdict, humanize, when } from "../ui/parts";
import { categoryName } from "./scan-guidance";

type Kind = "false-alarm" | "real-attack" | "useful-block";

const KIND_TEXT: Record<Kind, { label: string; title: string; hint: string }> = {
  "false-alarm": { label: "False alarm", title: "Mark as a false alarm", hint: "Say why this was fine. It helps tune the rule." },
  "real-attack": { label: "Real problem", title: "Mark as a real attack", hint: "Describe what you saw. This finding is kept as evidence." },
  "useful-block": { label: USEFUL_BLOCK_LABEL, title: "Describe the mistake it prevented", hint: "Describe what this block helped you avoid." },
};

const REPORTED: Record<NonNullable<TodayEntry["report"]>, { label: string; message: string }> = {
  false_alarm: { label: "As a false alarm", message: "You reported this finding as a false alarm." },
  real_attack: { label: "As a real attack", message: "You reported this finding as a real attack." },
  useful_block: { label: USEFUL_BLOCK_LABEL, message: "You marked this block as helpful." },
};

/**
 * One finding in a side drawer. Marking a safety finding runs
 * `safety report <id> <outcome> <reason>`; the reason is
 * required, and a finding already reported says so instead. A rule block is
 * answered on its session's page.
 */
export default function FindingDetail(props: { findingId: string; entry?: TodayEntry; onDone: () => void; onClose?: () => void }) {
  const { platform } = useApp();
  const cli = useCli();
  const [kind, setKind] = useState<Kind | null>(null);
  const [reason, setReason] = useState("");
  const e = props.entry;
  const rule = e?.kind === "rule";
  const reported = e?.report ? REPORTED[e.report] : undefined;
  // Catalyst's own block has no safety finding behind it to report on.
  const catalyst = e?.kind === "catalyst";
  const canReport = !rule && !catalyst && !reported;
  const choices: Kind[] = ["false-alarm", "real-attack"];
  if (e && verdictOf(e) === "BLOCK") choices.push("useful-block");
  const ready = kind !== null && reason.trim() !== "";

  async function send() {
    if (!kind || !ready) return;
    const out = await cli.run(["safety", "report", props.findingId, kind, reason.trim()]);
    if (out && out.kind === "result" && out.ok) props.onDone();
  }

  const head = (
    <Stack gap="sm">
      <Row>
        {e && <Verdict verdict={verdictOf(e)} />}
        {e && <span className="text-xs text-muted-foreground">{outcomeText(e.outcome)}</span>}
      </Row>
      <Heading>{e ? headlineOf(e) : "Safety check"}</Heading>
      {e && <Note>Recorded at {when(e.ts)}</Note>}
    </Stack>
  );

  const facts: KeyValueItem[] = e ? [
    { label: "Action", value: actionOf(e) },
    { label: "Outcome", value: outcomeText(e.outcome) },
    { label: "Details", value: actionDetailsText(e) },
    ...(reported ? [{ label: "Reported", value: reported.label }] : []),
    ...(e.answer ? [{ label: "Your answer", value: humanize(e.answer) }] : []),
  ] : [];

  const technical: KeyValueItem[] = [
    { label: "Finding ID", value: props.findingId, mono: true },
    ...(e ? [
      { label: "Rule ID", value: e.rule_id, mono: true },
      ...(!rule && !catalyst ? [{ label: "Category", value: categoryName(e.category, humanize) }, { label: "Severity", value: humanize(e.severity) }] : []),
      ...(e.path ? [{ label: "Path", value: e.path, mono: true }] : []),
      ...(e.command
        ? [{ label: "Command", value: <pre tabIndex={0} aria-label="Command text" className="font-mono text-xs whitespace-pre-wrap wrap-anywhere">{e.command}</pre> }]
        : e.path === "tool_input.command" ? [{ label: "Command", value: "Not saved" }] : []),
    ] : []),
  ];

  const foot = canReport && (
    <div className="flex w-full flex-wrap gap-2" role="group" aria-label="Report this finding">
      {choices.map((k) => (
        <Button key={k} variant="secondary" className="flex-auto" aria-pressed={kind === k} onClick={() => setKind(k)} disabled={cli.busy}>
          {KIND_TEXT[k].label}
        </Button>
      ))}
    </div>
  );

  return (
    <Drawer wide modal label="Finding details" onClose={props.onClose ?? props.onDone} head={head} foot={foot}>
      <Stack>
        {/* What happened and its technical details: the product tour points at both. */}
        <div data-tour="finding-detail" className="flex flex-col gap-4">
          {e && <KeyValue variant="plain" items={facts} />}
          <TechnicalDetails items={technical} className="border-t pt-2" />
        </div>
        {catalyst && (
          <Callout tone="brand" title="Catalyst stopped this action">
            Open its chat to see why. The agent was told.
          </Callout>
        )}
        {e?.outcome === "blocked" && !rule && !catalyst && (
          <Callout tone="brand" title="The agent was told why">
            It may ask you to allow it once or always. Reply in the agent’s chat.
          </Callout>
        )}
        {e?.outcome === "held" && (
          <Callout tone="brand" title="The prompt never reached the model">
            Catalyst stopped it. Remove what it found and send it again, or reply in the agent’s chat to allow it.
          </Callout>
        )}
        {rule && !e?.answer && (
          <Callout tone="brand" title="Your rule stopped this action">
            Answer it in its chat on the Goal &amp; rules tab, or reply in the agent’s chat.
          </Callout>
        )}
        {reported && <Callout title="Already reported">{reported.message}</Callout>}
        {canReport &&
          (kind ? (
            <section className="flex flex-col gap-2 border-t pt-4" aria-label={KIND_TEXT[kind].title}>
              <Heading level={4}>{KIND_TEXT[kind].title}</Heading>
              <Note>{KIND_TEXT[kind].hint}</Note>
              <Field label="Reason" htmlFor="finding-reason">
                <Textarea id="finding-reason" placeholder="Reason (required)" autoFocus value={reason} onChange={(ev) => setReason(ev.target.value)} />
              </Field>
              <Note>{platform.strings.systemConfirm}</Note>
              <FormActions>
                <Button variant="secondary" onClick={() => setKind(null)} disabled={cli.busy}>
                  Cancel
                </Button>
                <Button variant="primary" onClick={() => void send()} disabled={!ready || cli.busy}>
                  Save
                </Button>
              </FormActions>
            </section>
          ) : (
            <Note>Your feedback helps tune this rule.</Note>
          ))}
        <ErrorNote message={cli.error} />
      </Stack>
    </Drawer>
  );
}
