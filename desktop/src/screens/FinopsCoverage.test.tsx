// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { readFileSync } from 'node:fs';
import FinopsCoverage from './FinopsCoverage';
import type { FinopsStatus, FinopsSummary } from '../cli/finops-types';
const fixture = () => JSON.parse(readFileSync('src/cli/testdata/finops-summary.json','utf8')).data as FinopsSummary;
afterEach(cleanup);
it('shows failed, queued and interrupted classification without inventing measurements', () => {
 const summary = fixture();
 Object.assign(summary.coverage,{analysis_failed:2,analysis_retry_pending:1,analysis_pending:3,analysis_interrupted:4,incomplete_attempts:5});
 render(<FinopsCoverage summary={summary} device="Mac"/>);
 expect(screen.getByText(/2 classification jobs failed/)).toBeTruthy();
 expect(screen.getByText(/1 failed job is waiting/)).toBeTruthy();
 expect(screen.getByText(/3 classification jobs are queued/)).toBeTruthy();
 expect(screen.getByText(/4 classification jobs were interrupted/)).toBeTruthy();
 expect(screen.getByText(/5 analysis attempts have no recorded finish/)).toBeTruthy();
});
it('says labeling is automatic and never asks the developer to label work by hand', () => {
 const summary = fixture();
 Object.assign(summary.coverage,{analysis_failed:2,analysis_interrupted:4,analysis_abstained:1});
 summary.unassigned = { ...summary.unassigned, units: 3 };
 render(<FinopsCoverage summary={summary} device="Mac"/>);
 expect(screen.getByText('2 classification jobs failed. OpenBox still labels that work automatically, as best it can.')).toBeTruthy();
 expect(screen.getByText('4 classification jobs were interrupted or superseded. OpenBox will retry them or label that work automatically.')).toBeTruthy();
 expect(screen.getByText('1 classification job could not use the available context. OpenBox labels that work automatically, as best it can.')).toBeTruthy();
 expect(screen.getByText(/^3 records have no work label yet\. OpenBox labels them automatically/)).toBeTruthy();
 expect(document.body.textContent).not.toMatch(/manual|by hand|categorize/i);
});
it('agrees each count with its noun and says in plain words why older records are left out', () => {
 const summary = fixture();
 Object.assign(summary.coverage,{analysis_completed:1,unlinked:2});
 render(<FinopsCoverage summary={summary} device="Mac"/>);
 expect(screen.getByText('1 classification job completed. Reported usage is counted separately.')).toBeTruthy();
 expect(screen.getByText('2 older records could not be matched to a session for certain, so they show only in FinOps.')).toBeTruthy();
 cleanup();
 Object.assign(summary.coverage,{analysis_completed:3,unlinked:1});
 render(<FinopsCoverage summary={summary} device="Mac"/>);
 expect(screen.getByText('3 classification jobs completed. Reported usage is counted separately.')).toBeTruthy();
 expect(screen.getByText('1 older record could not be matched to a session for certain, so it shows only in FinOps.')).toBeTruthy();
 expect(document.body.textContent).not.toMatch(/verified session link|global FinOps/);
});
it('lists diagnostic reasons behind a disclosure', () => {
 const summary = fixture();
 summary.coverage.reasons = {missing_usage_field:3};
 render(<FinopsCoverage summary={summary} device="Mac"/>);
 fireEvent.click(screen.getByText('Diagnostic reasons'));
 expect(screen.getByText('missing usage field: 3')).toBeTruthy();
});
it('names this computer in its system\'s word', () => {
 const status = { pending_collections: 2 } as FinopsStatus;
 render(<FinopsCoverage summary={fixture()} status={status} device="PC"/>);
 expect(screen.getByText(/^Across this PC, 2 collection events are waiting\./)).toBeTruthy();
});
