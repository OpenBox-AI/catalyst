import { useEffect, useRef } from "react";
import { useCli, useDevice, useDocument } from "../app-context";
import { isDoctor, type DoctorFinding } from "../cli/types";
import { Button } from "../ui/controls";
import { Disclosure, TechnicalDetails } from "../ui/disclosure";
import { Paged } from "../ui/Pager";
import { ListRow, Page } from "../ui/layout";
import { AdminCard, Card, ErrorNote, Loading, Spinner, StepList, adminPlanOf, adminPurposeOf, cliArgsOf, planFromResult, toolName, useAdminFlow } from "../ui/parts";
import { MOVE_HOOKS_NOTE } from "../ui/sections";
import { AgentSignInScope, type AgentSignIn } from "./AgentSignIn";
import { useShell } from "../ui/window";

const pending = (f: DoctorFinding) => f.state === "pending";
const unavailable = (f: DoctorFinding) => f.state === "unknown";
const failing = (f: DoctorFinding) => !pending(f) && !unavailable(f) && (f.severity === "warn" || f.severity === "error");
const info = (f: DoctorFinding) => !pending(f) && !unavailable(f) && f.severity === "info";
const actionable = (f: DoctorFinding) => Boolean(f.fix?.argv || f.fix?.needs_user || (f.fix?.needs_admin && f.fix.plan_path));
const POLL_EVERY_MS = 5_000;
const POLL_FOR_MS = 60_000;

/**
 * Protection → Diagnostics: `doctor`, in one card titled with what is left to do ("2 to Fix", or "All
 * Checks Passed"), Check Again in its header. Problems come first, each with the fix the CLI names;
 * then setup still in progress, checks that could not be verified, and information, never ticked.
 * The passed checks sit under a disclosure, a page at a time.
 */
export default function Health() {
  const doctor = useDocument(["doctor"], isDoctor);
  const device = useDevice();
  const { connectCodingTools } = useShell();
  const fix = useCli();
  const admin = useAdminFlow(doctor.reload);

  const findings = doctor.doc?.findings ?? [];
  const attention = findings.filter((finding) => failing(finding) && actionable(finding));
  const setup = findings.filter(pending);
  const verification = findings.filter(unavailable);
  const notes = findings.filter((finding) => info(finding) || (failing(finding) && !actionable(finding)));
  const shown = [...attention, ...setup, ...verification, ...notes];
  const passed = findings.filter((f) => !shown.includes(f));
  const loading = useRef(doctor.loading);
  loading.current = doctor.loading;

  useEffect(() => {
    if (setup.length === 0) return;
    let elapsed = 0;
    const timer = window.setInterval(() => {
      elapsed += POLL_EVERY_MS;
      if (!loading.current) doctor.reload();
      if (elapsed >= POLL_FOR_MS) window.clearInterval(timer);
    }, POLL_EVERY_MS);
    return () => window.clearInterval(timer);
  }, [setup.length > 0, doctor.reload]);

  // A command fix runs first even when a plan is named: the plan was current
  // when doctor ran, but admin-apply refuses it once it is 15 minutes old, and
  // the command writes a fresh one that the dialog then runs.
  async function runFix(f: DoctorFinding) {
    if (connectCodingTools) {
      connectCodingTools();
      return;
    }
    if (f.fix?.argv) {
      const out = await fix.run(cliArgsOf(f.fix.argv));
      if (!out || out.kind === "error") return;
      const plan = out.kind === "result" ? (adminPlanOf(out.events) ?? planFromResult(out.body)) : null;
      if (plan) return admin.request(plan, [], adminPurposeOf(out.events));
      return doctor.reload();
    }
    if (f.fix?.needs_admin && f.fix.plan_path) admin.request(f.fix.plan_path);
  }

  // A model provider that is unavailable because its own CLI is signed out is fixed by signing in.
  const row = (f: DoctorFinding) => {
    const provider = typeof f.fix?.sign_in === "string" ? f.fix.sign_in : undefined;
    return provider ? (
      <AgentSignInScope key={f.id} provider={provider} onSignedIn={doctor.reload}>
        {(account) => findingRow(f, account)}
      </AgentSignInScope>
    ) : findingRow(f);
  };

  const findingRow = (f: DoctorFinding, account?: AgentSignIn) => {
    const words = appWordsFor(f);
    const [name, rest] = words ?? splitSummary(f.summary);
    const bad = failing(f) && actionable(f);
    const review = failing(f) && !actionable(f);
    const waiting = pending(f);
    const unavailableNow = unavailable(f);
    const mark = waiting ? "…" : bad ? "!" : review || unavailableNow || info(f) ? "i" : "✓";
    const tone = bad ? (f.severity === "warn" ? "warn" : "error") : waiting || review || unavailableNow || info(f) ? "info" : "ok";
    const canFix = Boolean(f.fix?.argv || (f.fix?.needs_admin && f.fix.plan_path));
    const [detail, command] = splitCommand(f.detail ?? "");
    return (
      <ListRow
        key={f.id}
        data-severity={f.severity}
        mark={mark}
        tone={tone}
        title={readable(name)}
        actions={account ? account.action : canFix && (
          // Secondary even for an error: several rows can offer a fix at once, and a view has one primary.
          <Button variant="secondary" size="sm" aria-label={`Fix: ${f.summary}`} onClick={() => void runFix(f)} disabled={fix.busy || admin.busy}>
            Fix
          </Button>
        )}
      >
        {rest && <div>{readable(rest)}</div>}
        {detail && <div>{readable(detail)}</div>}
        {command && <TechnicalDetails items={[{ label: "Command", value: command, mono: true }]} />}
        {words && <TechnicalDetails items={[{ label: "Report", value: f.summary }]} />}
        {/* Sign In… does what a signed-out provider's instruction says, so the instruction is not repeated. */}
        {f.fix?.needs_user && !account && <div className="text-secondary-foreground">{f.fix.needs_user}</div>}
        {account?.panel}
        {review && <div>Review recommended</div>}
      </ListRow>
    );
  };

  let title = "All Checks Passed";
  if (attention.length > 0) title = `${attention.length} to Fix`;
  else if (setup.length > 0) title = "Setup in Progress";
  else if (verification.length > 0) title = "Verification Unavailable";
  else if (notes.some(failing)) title = "Review Recommended";

  return (
    <Page>
      <ErrorNote title="Couldn't run diagnostics" message={doctor.error} />
      {!doctor.doc && !doctor.error && <Loading label={`Checking this ${device}…`} />}
      {doctor.doc && (
        <Card
          title={title}
          label={title}
          right={
            <Button variant="secondary" size="sm" disabled={doctor.loading} onClick={doctor.reload}>
              {doctor.loading && <Spinner />}
              Check Again
            </Button>
          }
        >
          {shown.map(row)}
          {passed.length > 0 && (
            <div className="px-6 py-4">
              <Disclosure summary={`Show ${passed.length}${shown.length ? " Passed" : ""} ${passed.length === 1 ? "Check" : "Checks"}`}>
                <div className="-mx-6 mt-2 border-t">
                  <Paged rows={passed}>{(rows) => rows.map(row)}</Paged>
                </div>
              </Disclosure>
            </div>
          )}
        </Card>
      )}
      <StepList events={fix.events} />
      <ErrorNote message={fix.error} />
      <AdminCard flow={admin} />
    </Page>
  );
}

/**
 * The app's own title and detail for a finding whose report is written for a terminal (file paths, a
 * command to run); null for the rest. The report itself stays under Technical details. An agent whose
 * hooks are still in the developer's own settings: its Fix runs the `init` that moves them.
 */
function appWordsFor(f: DoctorFinding): [string, string] | null {
  if (!/^hooks\..+_needs_admin_install$/.test(f.id)) return null;
  const argv = f.fix?.argv ?? [];
  const provider = argv[argv.indexOf("--provider") + 1];
  const name = argv.includes("--provider") && provider ? toolName(provider) : "An agent";
  return [`${name}'s hooks are still in your own settings`, MOVE_HOOKS_NOTE];
}

/** The CLI's report lines read "name: value"; split them into a title and a detail. */
function splitSummary(summary: string): [string, string] {
  const i = summary.indexOf(": ");
  return i > 0 && i < 40 ? [summary.slice(0, i), summary.slice(i + 2)] : [summary, ""];
}

const TIMESTAMP = /\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})/g;
const LOCAL_TIME = new Intl.DateTimeFormat("en-US", { month: "short", day: "numeric", hour: "numeric", minute: "2-digit" });

/** Report text with its machine timestamps in local words ("Nov 19, 4:40 PM"). */
function readable(text: string): string {
  return text.replace(TIMESTAMP, (stamp) => {
    const date = new Date(stamp);
    return Number.isNaN(date.getTime()) ? stamp : LOCAL_TIME.format(date);
  });
}

/** A detail that ends in "run `openbox …`": the sentence to show, and the command for Technical details. */
function splitCommand(detail: string): [string, string | null] {
  const match = /;?\s*run `(openbox [^`]+)`/.exec(detail);
  return match ? [detail.replace(match[0], "").trim(), match[1]!] : [detail, null];
}
