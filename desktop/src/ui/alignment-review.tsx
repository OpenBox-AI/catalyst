import { cn } from "cn";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { AlignmentReviewEntry, AlignmentSummary } from "../cli/types";
import { CardBody, DataTable, FIT_CELL, Note, Row, Sub } from "./layout";
import { Badge, Card, humanize, toolName, when, type Tone } from "./parts";

const OUTCOMES: Record<AlignmentReviewEntry["outcome"], [string, Tone]> = {
  blocked: ["Blocked", "err"],
  notify: ["Warned", "warn"],
  resolved: ["Answered", "brand"],
  retry: ["Passed the goal check on the second try", "ok"],
};

function recoveryTime(ms: number): string {
  return ms >= 1000 ? `${ms / 1000} s` : `${ms} ms`;
}

/** Local intervention totals and optional history from the same CLI projection. */
export function AlignmentReview({ summary, compact = false }: { summary: AlignmentSummary; compact?: boolean }) {
  const entries = summary.entries ?? [];
  return (
    <Card title="Goal checks" label="Goal checks">
      <CardBody className="flex flex-col gap-3">
        <Note>
          Since <time dateTime={summary.since} title={summary.since}>{when(summary.since)}</time>
        </Note>
        <Row wrap>
          <Badge>{summary.blocked} blocked</Badge>
          <Badge>{summary.notified} warned</Badge>
          <Badge>{summary.resolved} answered</Badge>
          <Badge>{summary.retried} {summary.retried === 1 ? "retry passed" : "retries passed"}</Badge>
        </Row>
        {summary.history_gap && <Note>Some goal-check history is missing for this period.</Note>}
      </CardBody>
      {!compact && entries.length > 0 && (
        <DataTable>
          <TableHeader>
            <TableRow>
              <TableHead>Time</TableHead>
              <TableHead>Agent</TableHead>
              <TableHead>Cause</TableHead>
              <TableHead>Outcome</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {entries.map((entry) => {
              const [label, tone] = OUTCOMES[entry.outcome] ?? [humanize(entry.outcome), "gray"];
              return (
                <TableRow key={entry.id}>
                  <TableCell className={cn(FIT_CELL, "font-mono")}><time dateTime={entry.at} title={entry.at}>{when(entry.at)}</time></TableCell>
                  <TableCell className={FIT_CELL}>{toolName(entry.provider)}</TableCell>
                  <TableCell className="min-w-40">
                    {humanize(entry.cause)}
                    {entry.question_id && <Sub className="font-mono wrap-anywhere">{entry.question_id}</Sub>}
                  </TableCell>
                  <TableCell className="w-px">
                    <Badge tone={tone}>{label}</Badge>
                    {entry.form && <Sub>{humanize(entry.form)}</Sub>}
                    {entry.recovery_ms !== undefined && <Sub>Recovery time {recoveryTime(entry.recovery_ms)}</Sub>}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </DataTable>
      )}
    </Card>
  );
}
