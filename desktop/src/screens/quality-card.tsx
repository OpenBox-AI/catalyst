import { useState } from "react";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { CheckActivity, QualityItem, ReviewQuality } from "../cli/types";
import { Button, SegmentedControl } from "../ui/controls";
import { CardBody, DataTable, FIT_CELL, Note, Sub } from "../ui/layout";
import { Badge, Card, EmptyState, Metric, humanize, type Tone, when } from "../ui/parts";
import { useShell } from "../ui/window";

type Show = "all" | "stopped" | "asked" | "marked_wrong" | "restored" | "changes";
const SHOWS: { value: Show; label: string }[] = [
  { value: "all", label: "All" }, { value: "stopped", label: "Stopped" }, { value: "asked", label: "Asked" },
  { value: "marked_wrong", label: "Marked Wrong" }, { value: "restored", label: "Restored" }, { value: "changes", label: "Changes" },
];
const matches = (item: QualityItem, show: Show) => show === "all" || (show === "changes" ? item.kind === "promoted" || item.kind === "demoted" : item.kind === show);

/** A kind's word and tone: calm throughout, since nothing here is an alarm. */
const KIND: Record<string, [label: string, tone: Tone]> = {
  stopped: ["Stopped", "warn"], asked: ["Asked", "brand"], noted: ["Noted", "gray"], marked_wrong: ["Marked wrong", "gray"],
  restored: ["Restored", "ok"], promoted: ["Promoted", "brand"], demoted: ["Demoted", "warn"],
};
/** How many rows show before Show More. */
const PAGE = 10;

const plural = (n: number, one: string) => `${n.toLocaleString()} ${one}${n === 1 ? "" : "s"}`;

/** What a row is about: the check and its rule, or, for a restore or a check changing mode, the sentence the CLI wrote. */
function About({ item }: { item: QualityItem }) {
  const check = item.check ? humanize(item.check) : "";
  const rule = item.rule && item.rule !== item.check ? humanize(item.rule) : "";
  return <>
    {check || rule ? <span className="font-medium">{check || rule}</span> : null}
    {check && rule && <Sub>{rule}</Sub>}
    {item.text && <Sub className={check || rule ? undefined : "text-foreground"}>{item.text}</Sub>}
  </>;
}

/** A check group's name, in the app's words; a newer CLI's group is humanized. */
const GROUP: Record<string, string> = { all: "All calls", rules: "Rules", goal: "Goal", security: "Security", org_policy: "Organization policy" };
const GAP_SOURCE: Record<string, string> = { observation: "Worktree observation", "result-safety": "Tool result safety" };

/** n of total and its rounded share. */
const share = (n: number, total: number) => (total === 0 ? "0" : `${n.toLocaleString()} (${Math.round((n * 100) / total)}%)`);

/**
 * What the Catalyst checks did on the calls they checked, by group, and the hints about single rules: how
 * often a rule could not decide and what the call did instead, and holds of an action a rule had already
 * held in the session. Each figure says the days it covers, which are never more than the trace keeps; a
 * window longer than that says so instead of counting the missing days as none. The hints are set apart
 * from the answers and change no check.
 */
function ActivityFigures({ activity }: { activity: CheckActivity }) {
  const { window: covered } = activity;
  const gaps = Object.entries(activity.gaps ?? {});
  const from = covered.from.slice(0, 10);
  return (
    <div data-slot="quality-activity" className="border-t">
      <CardBody className="flex flex-col gap-2">
        <span className="font-medium">Calls by check group</span>
        <Note>Covers {plural(covered.days, "day")} since {from}.{covered.short && ` The trace keeps ${plural(covered.retained_days, "day")}, so this covers ${plural(covered.days, "day")} of the ${covered.requested_days.toLocaleString()} in this window. Earlier days are not counted.`}</Note>
      </CardBody>
      {gaps.length > 0 && <CardBody className="flex flex-col gap-2">
        <span className="font-medium">Checks that could not finish</span>
        <ul aria-label="Checks that could not finish">
          {gaps.map(([source, count]) => <li key={source} className="flex justify-between gap-3">
            <span>{GAP_SOURCE[source] ?? humanize(source)}</span>
            <span className="tabular-nums">{count.toLocaleString()}</span>
          </li>)}
        </ul>
      </CardBody>}
      <DataTable scrollLabel="Calls by check group" aria-label="Calls by check group">
        <TableHeader><TableRow><TableHead>Group</TableHead><TableHead>Calls checked</TableHead><TableHead>Nothing said</TableHead><TableHead>Noted</TableHead><TableHead>Held or denied</TableHead></TableRow></TableHeader>
        <TableBody>{activity.groups.map((g) => (
          <TableRow key={g.group}>
            <TableCell className="font-medium">{GROUP[g.group] ?? humanize(g.group)}</TableCell>
            <TableCell className="tabular-nums">{g.checked.toLocaleString()}</TableCell>
            <TableCell className="tabular-nums">{share(g.nothing_said, g.checked)}</TableCell>
            <TableCell className="tabular-nums">{share(g.noted, g.checked)}</TableCell>
            <TableCell className="tabular-nums">{share(g.held, g.checked)}</TableCell>
          </TableRow>
        ))}</TableBody>
      </DataTable>
      <CardBody><Note>Nothing said: the call went ahead and no finding reached the agent beyond the pass note.</Note></CardBody>
      {activity.rules.length > 0 && <div data-slot="quality-hints" className="border-t">
        <CardBody className="flex flex-col gap-2">
          <span className="font-medium">Hints</span>
          <Note>To help tune a rule. They change no check and count toward nothing. Often undecided: {activity.flag.min_evaluated} or more checks, {activity.flag.undecided_percent}% or more undecided. Repeated: holds of an action the rule already held in the same session, other than one you declined.</Note>
        </CardBody>
        <DataTable scrollLabel="Hints" aria-label="Hints">
          <TableHeader><TableRow><TableHead>Rule</TableHead><TableHead>Checked</TableHead><TableHead>Undecided</TableHead><TableHead>Repeated</TableHead><TableHead><span className="sr-only">Hint</span></TableHead></TableRow></TableHeader>
          <TableBody>{activity.rules.map((r) => (
            <TableRow key={`${r.check}:${r.rule}`}>
              <TableCell className="min-w-40"><span className="font-medium">{humanize(r.rule)}</span><Sub>{humanize(r.check)}</Sub></TableCell>
              <TableCell className="tabular-nums">{r.evaluated.toLocaleString()}</TableCell>
              <TableCell className="tabular-nums">
                {r.undecided.toLocaleString()}
                {r.undecided > 0 && <Sub>then {r.undecided_passed.toLocaleString()} passed, {r.undecided_asked.toLocaleString()} asked, {r.undecided_blocked.toLocaleString()} blocked</Sub>}
              </TableCell>
              <TableCell className="tabular-nums">{r.repeated.toLocaleString()}</TableCell>
              <TableCell className={`${FIT_CELL} text-right`}>
                <span className="flex justify-end gap-2">
                  {r.often_undecided && <Badge tone="gray">Often undecided</Badge>}
                  {r.repeated > 0 && <Badge tone="gray">Repeated</Badge>}
                </span>
              </TableCell>
            </TableRow>
          ))}</TableBody>
        </DataTable>
      </div>}
    </div>
  );
}

/**
 * The window's quality, from the review document already read: what the checks checked, stopped, asked
 * and noted, what you marked wrong or restored, and the checks your answers promoted or demoted, with
 * the rows behind those counts under a filter. A row with a session opens that session's timeline.
 * Absent from the document, it says nothing was checked or stopped.
 */
export default function QualityCard({ quality, since }: { quality: ReviewQuality | undefined; since: "7d" | "30d" }) {
  const shell = useShell();
  const [show, setShow] = useState<Show>("all");
  const [shown, setShown] = useState(PAGE);
  const title = since === "7d" ? "This week's quality" : "Quality over the last 30 days";
  if (!quality) {
    return <Card title={title} label={title}><EmptyState title="Nothing was checked or stopped in this window" /></Card>;
  }
  const rows = quality.items.filter((item) => matches(item, show));
  const stats: [string, number][] = [
    ["Calls checked", quality.calls_checked], ["Stopped", quality.stopped], ["Asked", quality.asked],
    ...(quality.noted > 0 ? [["Noted", quality.noted] as [string, number]] : []),
    ["Marked wrong", quality.marked_wrong], ["Restored", quality.restored],
  ];
  return (
    <Card title={title} label={title}>
      <CardBody className="flex flex-col gap-4">
        <div data-slot="quality-stats" className="grid grid-cols-2 gap-x-6 gap-y-4 sm:grid-cols-3 [&>*]:min-w-0">
          {stats.map(([label, value]) => <Metric key={label} variant="inline" label={label} value={value.toLocaleString()} />)}
        </div>
        {(quality.promoted > 0 || quality.demoted > 0) && (
          <div data-slot="quality-changes" className="flex flex-wrap items-center gap-2">
            {quality.promoted > 0 && <Badge tone="brand">{plural(quality.promoted, "check")} promoted</Badge>}
            {quality.demoted > 0 && <Badge tone="warn">{plural(quality.demoted, "check")} demoted</Badge>}
          </div>
        )}
        <SegmentedControl label="Show rows" options={SHOWS} value={show} onChange={(next) => { setShow(next); setShown(PAGE); }} />
      </CardBody>
      {rows.length === 0
        ? <div className="border-t"><EmptyState title="Nothing here for this filter" /></div>
        : <div className="border-t">
          <DataTable scrollLabel="What the counts are made of">
            <TableHeader><TableRow><TableHead>Time</TableHead><TableHead>What happened</TableHead><TableHead>Check</TableHead><TableHead><span className="sr-only">Session</span></TableHead></TableRow></TableHeader>
            <TableBody>{rows.slice(0, shown).map((item, index) => {
              const [label, tone] = KIND[item.kind] ?? [humanize(item.kind), "gray" as Tone];
              const session = item.session_ref;
              return <TableRow key={`${item.at}:${item.kind}:${item.occurrence_id ?? index}`}>
                <TableCell className={`${FIT_CELL} text-xs text-muted-foreground tabular-nums`}><time dateTime={item.at}>{when(item.at)}</time></TableCell>
                <TableCell className={FIT_CELL}><Badge tone={tone}>{label}</Badge></TableCell>
                <TableCell className="min-w-40"><About item={item} /></TableCell>
                <TableCell className={`${FIT_CELL} text-right`}>
                  {session && <Button variant="link" size="sm" className="h-auto px-0" aria-label={`View session: ${label}, ${item.check ? humanize(item.check) : when(item.at)}`} onClick={() => shell.openSession(session, "timeline")}>View Session</Button>}
                </TableCell>
              </TableRow>;
            })}</TableBody>
          </DataTable>
          {rows.length > shown && <div className="flex justify-center border-t p-3"><Button variant="tertiary" size="sm" onClick={() => setShown(shown + PAGE)}>Show More ({rows.length - shown} left)</Button></div>}
        </div>}
      {quality.activity && <ActivityFigures activity={quality.activity} />}
    </Card>
  );
}
