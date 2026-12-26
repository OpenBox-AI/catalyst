import { useState } from "react";
import { useDocument } from "../app-context";
import { isRuleReview, type RuleReviewItem } from "../cli/rule-review";
import { Button } from "../ui/controls";
import { Page, SettingRow } from "../ui/layout";
import { Paged } from "../ui/Pager";
import { Badge, Card, ErrorNote, Loading, humanize, when } from "../ui/parts";
import { MarkWrongDialog } from "./mark-wrong";

const actions = { allow: "Allowed", record: "Recorded only", warn: "Warned", hold: "Held", deny: "Denied" };
const outcome = { allow: "", record: "", warn: "note", hold: "ask", deny: "block" };
const missLabels: Record<string, string> = {
  no_worker: "Could not hand off to Jev", no_spare_stream: "No spare scorer was ready",
  busy: "Jev was busy", no_slot: "Capacity reserved for live checks", preempted: "Interrupted by live work",
  inconclusive: "Inconclusive answer", oversize: "Input too large", unavailable: "Scoring unavailable",
};

export default function RuleReview() {
  const { doc, error, loading, reload } = useDocument(["checks", "review"], isRuleReview);
  const [asking, setAsking] = useState<RuleReviewItem | null>(null);
  const [marked, setMarked] = useState<ReadonlySet<string>>(new Set());
  const checked = doc?.rows.reduce((sum, row) => sum + row.agreed + row.disagreed, 0) ?? 0;
  const missed = doc?.rows.reduce((sum, row) => sum + row.missed, 0) ?? 0;

  return <Page>
    <ErrorNote title="Couldn’t load rule review" message={error} />
    {!doc && !error && <Loading label="Reading local decisions…" />}
    <Card title="Rule review" right={<Button size="sm" variant="secondary" disabled={loading} onClick={reload}>Refresh</Button>}>
      <SettingRow title={doc ? `${checked} scored · ${missed} missed` : "Local review"}
        description="Jev reviews recent decisions when a spare scorer is available. A disagreement leaves the original decision in place. Only your feedback can mark a rule wrong." />
      {doc && <SettingRow title="Review coverage" description="Up to 8,192 observations from the last 7 days. Agreement rates exclude missed reviews.">
        {Object.entries(doc.miss_reasons).map(([reason, n]) => <p className="mt-1 text-xs text-muted-foreground" key={reason}>
          {missLabels[reason] ?? humanize(reason)} · {n}
        </p>)}
      </SettingRow>}
    </Card>
    {doc && <>
      <Card title="Disagreements">
        {doc.items.length === 0 && <SettingRow title={checked ? "No disagreements found" : "No scored decisions yet"} />}
        {doc.items.length < doc.total_items && <SettingRow title={`Showing the latest ${doc.items.length} of ${doc.total_items}`} />}
        <Paged rows={doc.items}>{(shown) => shown.map((item) =>
          <SettingRow key={item.decision_id} title={item.rule_id ?? humanize(item.row_id)}
            description={`${actions[item.action]} · Jev assessed ${item.jev === "risk" ? "a risk" : "the action as safe"} · ${when(item.at)}`}
            control={item.rule_id && item.jev === "safe" && (marked.has(item.decision_id)
              ? <Badge>Marked wrong</Badge>
              : <Button size="sm" variant="secondary" onClick={() => setAsking(item)}>Mark rule wrong…</Button>)}>
            <p className="mt-1 text-xs wrap-anywhere text-muted-foreground">Row {item.row_id} · Decision {item.decision_id}</p>
          </SettingRow>)}</Paged>
      </Card>
      {doc.rows.length > 0 && <Card title="Agreement by row">
        <Paged rows={doc.rows}>{(shown) => shown.map((row) =>
          <SettingRow key={row.row_id} title={row.row_id}
            description={`${row.agreed} agreed · ${row.disagreed} disagreed · ${row.missed} missed`}
            control={<Badge>{row.agreement_rate === null ? "No scores" : `${(100 * row.agreement_rate).toFixed(1)}%`}</Badge>} />)}</Paged>
      </Card>}
    </>}
    {asking?.rule_id && <MarkWrongDialog labelOnly={!asking.occurrence_id}
      occurrence={{ occurrence_id: asking.occurrence_id ?? asking.decision_id, rule: asking.rule_id, action: outcome[asking.action], check: "safety", marked_wrong: false }}
      onClose={() => setAsking(null)} onMarked={() => setMarked((current) => new Set(current).add(asking.decision_id))} />}
  </Page>;
}
