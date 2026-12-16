import type { FinopsStatus, FinopsSummary } from '../cli/finops-types';
import { CardBody, Note, Stack } from '../ui/layout';
import { Card } from '../ui/parts';
import { Disclosure } from '../ui/disclosure';

/** A count with its noun, and the verb that agrees with it: `counted(1, 'job was', 'jobs were')` is "1 job was". */
const counted = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

/** `device` is this computer in its system's word ("Mac", "PC"). */
export default function FinopsCoverage({ summary, status, device }: { summary: FinopsSummary; status?: FinopsStatus; device: string }) {
 const c = summary.coverage;
 return <Card title="What is recorded"><CardBody><Stack gap="sm">
 {status && status.pending_collections > 0 && <p>Across this {device}, {counted(status.pending_collections, 'collection event is', 'collection events are')} waiting. Refresh after collection finishes.</p>}
 {summary.coding.units === 0 && <p>No coding measurements in this selection. Work labels and session activity can still be reviewed.</p>}
 {c.source_gaps > 0 && <p>{counted(c.source_gaps, 'source gap', 'source gaps')}. OpenBox could not read the captured usage source; later measurements may still be available.</p>}
 {summary.coding.unknown_units > 0 && <p>{counted(summary.coding.unknown_units, 'coding record', 'coding records')} did not report a token total.</p>}
 {summary.coding.unpriced_units > 0 && <p>{counted(summary.coding.unpriced_units, 'coding record has', 'coding records have')} no cost estimate. Available tokens are still counted.</p>}
 {/* Labeling is automatic and best effort: a developer can rename a task, but never has to label work. */}
 {summary.unassigned.units > 0 && <p>{counted(summary.unassigned.units, 'record has', 'records have')} no work label yet. OpenBox labels them automatically as it can. Renaming work does not change usage.</p>}
 {c.analysis_failed > 0 && <p>{counted(c.analysis_failed, 'classification job', 'classification jobs')} failed. OpenBox still labels that work automatically, as best it can.</p>}
 {c.analysis_pending > 0 && <p>{counted(c.analysis_pending, 'classification job is', 'classification jobs are')} queued or running.</p>}
 {c.analysis_retry_pending > 0 && <p>{counted(c.analysis_retry_pending, 'failed job is', 'failed jobs are')} waiting for a retry.</p>}
 {c.analysis_interrupted > 0 && <p>{counted(c.analysis_interrupted, 'classification job was', 'classification jobs were')} interrupted or superseded. OpenBox will retry them or label that work automatically.</p>}
 {c.analysis_abstained > 0 && <p>{counted(c.analysis_abstained, 'classification job', 'classification jobs')} could not use the available context. OpenBox labels that work automatically, as best it can.</p>}
 {c.analysis_completed > 0 && <p>{counted(c.analysis_completed, 'classification job', 'classification jobs')} completed. Reported usage is counted separately.</p>}
 {c.incomplete_attempts > 0 && <p>{counted(c.incomplete_attempts, 'analysis attempt has', 'analysis attempts have')} no recorded finish. Their usage is incomplete.</p>}
 {c.failed_attempts > 0 && <p>{counted(c.failed_attempts, 'recorded analysis attempt', 'recorded analysis attempts')} failed.</p>}
 {summary.uncertain.units > 0 && <p>{counted(summary.uncertain.units, 'observation is', 'observations are')} excluded to avoid adding uncertain or overlapping usage.</p>}
 {c.unlinked > 0 && <p>{counted(c.unlinked, 'older record', 'older records')} could not be matched to a session for certain, so {c.unlinked === 1 ? 'it shows' : 'they show'} only in FinOps.</p>}
 {summary.session_aggregates.units > 0 && <p>{counted(summary.session_aggregates.units, 'session aggregate is', 'session aggregates are')} kept separately from individual calls.</p>}
 {Object.keys(c.reasons).length > 0 && <Disclosure summary="Diagnostic reasons"><ul className="list-disc pl-5">{Object.entries(c.reasons).map(([reason,n]) => <li key={reason}>{reason.replaceAll('_',' ')}: {n}</li>)}</ul></Disclosure>}
 <Note>This describes recorded evidence. It cannot establish how many calls were never observed.</Note>
 </Stack></CardBody></Card>;
}
