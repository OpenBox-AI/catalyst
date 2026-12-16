package readindex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	decisionHistoryScope = "attention-history"
	decisionHistoryBatch = 128
)

var decisionReference = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// FindingDecision holds only evidence tied to one finding. An empty outcome
// means there is a finding to link to a legacy receipt, but no advisory
// response to show on its own.
type FindingDecision struct {
	SessionRef, SessionID, Provider, Ref, Category, RuleID string
	Mode, Actor, Outcome, Execution, Reason                string
	Tool, ReasonState, DecisionSource, FinalDecision       string
	InitialReason                                          string
	RuleScope, ConfiguredAction, CheckerProvider           string
	CheckerModel, CheckerEffort, FallbackReason, RuleLabel string
	At, ResolvedAt                                         time.Time
	evidenceID, thread, reviewInvocation                   string
}

// ID namespaces an advisory by native thread so the same provider warning
// reference in two overlapping subagents remains two distinct findings.
func (f FindingDecision) ID() string {
	if f.reviewInvocation != "" {
		hash := sha256.Sum256([]byte(f.Provider + "\x00" + f.thread + "\x00" + f.reviewInvocation))
		return fmt.Sprintf("%s:review:%x", f.SessionRef, hash[:12])
	}
	base := f.SessionRef + ":" + f.Ref
	if f.Mode != "warn" {
		return base
	}
	hash := sha256.Sum256([]byte(f.Provider + "\x00" + f.thread))
	return fmt.Sprintf("%s:%x", base, hash[:12])
}

type decisionKey struct {
	scope, provider, thread, reference string
}

type decisionRecord struct {
	trace.Record
	row          EvidenceRow
	key          decisionKey
	mode         string
	kind         string
	rule         string
	reason       string
	reasonState  string
	held         bool
	workflow     bool
	adjudication FindingDecision
}

type decisionRows struct {
	findings                  []decisionRecord
	replies, notices, retries map[decisionKey][]decisionRecord
}

type findingResult struct {
	firstAt     time.Time
	result      string
	reason      string
	reasonState string
	denied      bool
	conflict    bool
}

// ReadDecisionHistory reads only indexed finding and reply stages, and then
// terminal observations in the exact producer sessions those findings name.
// The snapshot binds later pages to the same retained trace rows.
func (d *DB) ReadDecisionHistory(ctx context.Context, through time.Time, encoded string) ([]FindingDecision, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var previous SnapshotToken
	if encoded != "" {
		var err error
		previous, err = decodeSnapshot(encoded, decisionHistoryScope)
		if err != nil {
			return nil, "", err
		}
	}
	if d.path == "" {
		if encoded != "" {
			return nil, "", timelineError("snapshot_expired", nil)
		}
		return nil, "", nil // OpenEmpty: no store exists on this machine.
	}
	connection, tx, err := d.timelineTransaction(ctx)
	if err != nil {
		return nil, "", err
	}
	defer connection.Close()
	defer tx.Rollback()
	boundary, err := snapshotBoundary(ctx, tx, decisionHistoryScope)
	if err != nil {
		return nil, "", err
	}
	if encoded != "" {
		if previous.CacheID != boundary.CacheID || previous.Epoch != boundary.Epoch {
			return nil, "", timelineError("snapshot_expired", nil)
		}
		if previous.Watermark > boundary.Watermark {
			return nil, "", timelineError("invalid_snapshot", nil)
		}
		boundary = previous
	}
	rows, err := decisionRecords(ctx, tx, through, boundary.Watermark)
	if err != nil {
		return nil, "", err
	}
	results, err := decisionActions(ctx, tx, through, boundary.Watermark, rows)
	if err != nil {
		return nil, "", err
	}
	projected := make([]FindingDecision, 0, len(rows.findings))
	for _, f := range rows.findings {
		result := results[f.toolKey()]
		visibleAt, deliveredAt := noticeTimes(f, rows.notices[f.key])
		replies := rows.replies[f.key]
		reply, explicit := chooseDecisionReply(visibleAt, f.held, replies)
		// A workflow denial can also lead the agent to explain its decision
		// to change course. This observation never grants a retry.
		if f.workflow && !slices.ContainsFunc(replies, func(r decisionRecord) bool { return heldAnswer(r.Outcome) }) {
			reply, explicit = chooseDecisionReply(visibleAt, false, replies)
		}
		decision := FindingDecision{SessionRef: f.SessionRef, SessionID: f.SessionID, Provider: f.Provider,
			Ref: f.key.reference, Category: f.kind, RuleID: f.rule, Mode: f.mode, At: f.TS,
			Tool: f.Activity.Tool, ReasonState: reply.reasonState,
			evidenceID: f.row.EvidenceID, thread: f.key.thread}
		if f.mode == "autonomous" {
			fields := f.adjudication
			decision.Actor, decision.Outcome, decision.ResolvedAt = "model", f.Outcome, f.TS
			decision.RuleScope, decision.ConfiguredAction = fields.RuleScope, fields.ConfiguredAction
			decision.CheckerProvider, decision.CheckerModel, decision.CheckerEffort = fields.CheckerProvider, fields.CheckerModel, fields.CheckerEffort
			decision.FallbackReason, decision.RuleLabel = fields.FallbackReason, fields.RuleLabel
			decision.Reason, decision.ReasonState = fields.Reason, fields.ReasonState
			decision.Execution = "not_observed"
			if fields.Execution == "prevented" && !result.conflict && result.result == "" {
				decision.Execution = "prevented"
			}
			if !result.conflict && !result.denied && result.result != "" {
				decision.Execution = result.result
			}
			projected = append(projected, decision)
			continue
		}
		if f.held {
			if f.workflow {
				decision.DecisionSource = "catalyst"
				decision.InitialReason = f.reason
				decision.reviewInvocation = f.HookInvocationID
			}
			if explicit {
				decision.Actor, decision.Outcome, decision.Reason, decision.ResolvedAt = "agent", reply.Outcome, reply.reason, reply.TS
				if timeline.DeveloperChatAnswer(reply.Outcome) {
					decision.Actor = "human"
				}
				if reply.Outcome == "agent_proceed_once" || reply.Outcome == "developer_allow_once" {
					decision.Execution, decision.FinalDecision = retryOutcome(f, reply, rows.retries[f.key], results)
				} else {
					decision.Execution = warnExecution(result, f.TS)
				}
			}
			projected = append(projected, decision)
			continue
		}
		if !result.conflict && !result.denied {
			decision.Execution = result.result
		}
		switch {
		case explicit && (f.mode == "warn" || f.mode == "block"):
			decision.Actor, decision.Outcome, decision.Reason, decision.ResolvedAt = "agent", reply.Outcome, reply.reason, reply.TS
			if f.mode == "block" && !result.conflict && result.denied {
				decision.Execution = "prevented"
			}
		case f.mode == "warn" && !deliveredAt.IsZero() && !result.conflict && !result.firstAt.Before(deliveredAt) && result.denied:
			decision.Actor, decision.Outcome, decision.ResolvedAt = "harness", "harness_denied", result.firstAt
			decision.Execution = "prevented"
			decision.Reason, decision.ReasonState = result.reason, result.reasonState
		}
		projected = append(projected, decision)
	}
	if err := tx.Commit(); err != nil {
		return nil, "", err
	}
	return groupWorkflowReviews(projected), boundary.encode(), nil
}

// One agent submission can resolve several rule findings on the same native
// attempt. Keep a stable representative for navigation to their shared detail.
func groupWorkflowReviews(findings []FindingDecision) []FindingDecision {
	positions := map[string]int{}
	grouped := findings[:0]
	for _, f := range findings {
		if f.reviewInvocation != "" {
			id := f.ID()
			if i, exists := positions[id]; exists {
				old := grouped[i]
				// Prefer a complete finding/reply/retry chain if part of the
				// evidence for a sibling finding was not retained.
				if f.reviewEvidenceRank() > old.reviewEvidenceRank() || f.reviewEvidenceRank() == old.reviewEvidenceRank() && f.Ref < old.Ref {
					grouped[i] = f
				}
				continue
			}
			positions[id] = len(grouped)
		}
		grouped = append(grouped, f)
	}
	return grouped
}

func (f FindingDecision) reviewEvidenceRank() int {
	if f.FinalDecision != "" {
		return 2
	}
	if f.Outcome != "" {
		return 1
	}
	return 0
}

const decisionRecordsSQL = `SELECT t.rowid, t.file_key, t.offset, t.line_sha256,
	CASE WHEN length(t.line)<=65536 THEN t.line END
	FROM hook_records h JOIN trace t ON t.rowid=h.trace_rowid
	WHERE h.provider IN ('claude-code','codex','muse') AND h.stage IN ('decision.finding','decision.notice','decision.response','decision.retry')
	  AND h.ts_ns<=? AND h.trace_rowid>? AND h.trace_rowid<=? AND t.session_ref<>''
	ORDER BY h.trace_rowid LIMIT ?`

func decisionRecords(ctx context.Context, tx *sql.Tx, through time.Time, watermark int64) (decisionRows, error) {
	findings := make(map[decisionKey]decisionRecord)
	doc := decisionRows{
		replies: make(map[decisionKey][]decisionRecord),
		notices: make(map[decisionKey][]decisionRecord),
		retries: make(map[decisionKey][]decisionRecord),
	}
	for after := int64(0); ; {
		rows, err := tx.QueryContext(ctx, decisionRecordsSQL, through.UnixNano(), after, watermark, decisionHistoryBatch)
		if err != nil {
			return decisionRows{}, err
		}
		var batch []EvidenceRow
		for rows.Next() {
			var row EvidenceRow
			if err = rows.Scan(&row.RowID, &row.FileKey, &row.Offset, &row.Digest, &row.stored); err != nil {
				break
			}
			batch = append(batch, row)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return decisionRows{}, err
		}
		if len(batch) == 0 {
			break
		}
		after = batch[len(batch)-1].RowID
		for _, row := range batch {
			if len(row.stored) == 0 {
				continue
			}
			line, err := decisionSkeleton(ctx, tx, row.stored)
			if err != nil {
				return decisionRows{}, err
			}
			row.stored = nil
			record, ok := parseDecisionRecord(row, line)
			if !ok {
				continue
			}
			switch record.Stage {
			case trace.StageDecisionFinding:
				// A retry cannot create a second finding or replace its identity.
				if old, found := findings[record.key]; !found || record.TS.Before(old.TS) {
					findings[record.key] = record
				}
			case trace.StageDecisionResponse:
				doc.replies[record.key] = append(doc.replies[record.key], record)
			case trace.StageDecisionNotice:
				doc.notices[record.key] = append(doc.notices[record.key], record)
			case trace.StageDecisionRetry:
				doc.retries[record.key] = append(doc.retries[record.key], record)
			}
		}
	}
	doc.findings = make([]decisionRecord, 0, len(findings))
	for _, f := range findings {
		doc.findings = append(doc.findings, f)
	}
	return doc, nil
}

func readDecisionSkeleton(ctx context.Context, tx *sql.Tx, rowID int64) ([]byte, error) {
	var blob []byte
	if err := tx.QueryRowContext(ctx, `SELECT line FROM trace WHERE rowid=?`, rowID).Scan(&blob); err != nil {
		return nil, err
	}
	line, err := decisionSkeleton(ctx, tx, blob)
	if err != nil {
		return nil, timelineError("evidence_unreadable", err)
	}
	return line, nil
}

func decisionSkeleton(ctx context.Context, tx *sql.Tx, blob []byte) ([]byte, error) {
	if hasBodies(blob) {
		return traceSkeleton(ctx, tx, blob)
	}
	return decodeStored(ctx, tx, blob)
}

func parseDecisionRecord(row EvidenceRow, line []byte) (decisionRecord, bool) {
	var r trace.Record
	if json.Unmarshal(line, &r) != nil || r.Activity == nil || r.Activity.Source != "hook" || r.TS.IsZero() {
		return decisionRecord{}, false
	}
	route := timelineRoute(r)
	if route.SessionRef == "" || route.Provider == "" || route.Unsupported || route.Action == nil || route.Action.Thread == "" {
		return decisionRecord{}, false
	}
	ref, _ := r.Detail["finding_ref"].(string)
	if !decisionReference.MatchString(ref) {
		return decisionRecord{}, false
	}
	rec := decisionRecord{Record: r, row: row, key: decisionKey{r.SessionRef, r.Provider, route.Action.Thread, ref}}
	// The projection keeps only structural correlation and the bounded reason.
	rec.Detail = nil
	rec.row.EvidenceID = evidenceIdentity(r.SessionRef, row.FileKey, row.Offset, row.Digest)
	if r.Stage == trace.StageDecisionFinding {
		rec.kind, _ = r.Detail["category"].(string)
		rec.mode, _ = r.Detail["mode"].(string)
		rec.held, _ = r.Detail["decision_required"].(bool)
		rec.workflow = timeline.CatalystHoldFinding(r)
		if rec.workflow {
			rec.reason = timeline.DecisionReasonPreview(capturedContent(line, r.Activity)["reason"])
		}
		rec.rule, _ = r.Detail["rule_id"].(string)
		if !decisionReference.MatchString(rec.rule) {
			rec.rule = ""
		}
		if rec.mode == "autonomous" {
			read := func(key string) string {
				value, _ := r.Detail[key].(string)
				return timeline.DecisionReasonPreview(value)
			}
			rec.adjudication.RuleScope = read("rule_scope")
			rec.adjudication.ConfiguredAction = read("configured_action")
			rec.adjudication.CheckerProvider = read("checker_provider")
			rec.adjudication.CheckerModel = read("checker_model")
			rec.adjudication.CheckerEffort = read("checker_effort")
			rec.adjudication.FallbackReason = read("fallback_reason")
			rec.adjudication.Execution = r.Activity.Execution
			content := capturedContent(line, r.Activity)
			rec.adjudication.RuleLabel = timeline.DecisionReasonPreview(content["label"])
			rec.adjudication.Reason = timeline.DecisionReasonPreview(content["reason"])
			if r.Activity.Content["reason"].State == "not_recorded" && rec.adjudication.FallbackReason == "" {
				rec.adjudication.ReasonState = "withheld"
			}
			return rec, route.Action.Hook == "PreToolUse" &&
				slices.Contains([]string{"goal", "constraint", "rule"}, rec.kind) &&
				slices.Contains([]string{"autonomous_allow", "autonomous_deny", "autonomous_warn"}, r.Outcome)
		}
		return rec, slices.Contains([]string{"goal", "constraint", "rule", "security"}, rec.kind) &&
			slices.Contains([]string{"warn", "block", "ask", "ask_user"}, rec.mode)
	}
	if r.Stage == trace.StageDecisionNotice {
		return rec, r.Outcome == "model" || r.Outcome == "developer"
	}
	if r.Stage == trace.StageDecisionRetry {
		return rec, (r.Outcome == "admitted" || r.Outcome == "authorized") && route.Action.Hook == "PreToolUse" && route.Action.ToolCall != ""
	}
	if r.Stage == trace.StageDecisionResponse && timeline.DeveloperChatAnswer(r.Outcome) {
		// The developer's answer in the chat is a prompt, not a tool call.
		return rec, route.Action.Hook == "UserPromptSubmit"
	}
	if r.Stage != trace.StageDecisionResponse || !(agentWarnAnswer(r.Outcome) || r.Outcome == "agent_false_positive" || r.Outcome == "agent_changed_course") {
		return decisionRecord{}, false
	}
	rec.reason = timeline.DecisionReasonPreview(capturedContent(line, r.Activity)["reason"])
	if agentWarnAnswer(r.Outcome) && r.Activity.Content["reason"].State == "not_recorded" {
		rec.reasonState = "withheld"
	}
	return rec, true
}

func noticeTimes(f decisionRecord, notices []decisionRecord) (model, delivered time.Time) {
	for _, notice := range notices {
		if notice.TS.Before(f.TS) && (notice.HookInvocationID == "" || notice.HookInvocationID != f.HookInvocationID) {
			continue
		}
		if delivered.IsZero() || notice.TS.Before(delivered) {
			delivered = notice.TS
		}
		if notice.Outcome == "model" && (model.IsZero() || notice.TS.Before(model)) {
			model = notice.TS
		}
	}
	return model, delivered
}

func agentWarnAnswer(outcome string) bool {
	return outcome == "agent_proceed_once" || outcome == "agent_stopped"
}

// heldAnswer is an answer to a hold: the agent's, or the developer's in chat.
func heldAnswer(outcome string) bool { return timeline.HeldAnswer(outcome) }

func chooseDecisionReply(visibleAt time.Time, held bool, replies []decisionRecord) (decisionRecord, bool) {
	if visibleAt.IsZero() {
		return decisionRecord{}, false
	}
	var selected decisionRecord
	for _, reply := range replies {
		if reply.TS.Before(visibleAt) || heldAnswer(reply.Outcome) != held {
			continue
		}
		if selected.Outcome != "" && selected.Outcome != reply.Outcome {
			return decisionRecord{}, false
		}
		if selected.Outcome == "" || reply.TS.Before(selected.TS) {
			selected = reply
		}
	}
	return selected, selected.Outcome != ""
}

func retryOutcome(finding, reply decisionRecord, retries []decisionRecord, results map[decisionKey]findingResult) (execution, final string) {
	var admitted decisionRecord
	for _, retry := range retries {
		if finding.workflow && (retry.Outcome != "authorized" || !timeline.DistinctRetry(finding.Record, reply.Record, retry.Record)) {
			continue
		}
		if !finding.workflow && retry.Outcome != "admitted" {
			continue
		}
		if retry.TS.Before(reply.TS) || retry.toolKey() == finding.toolKey() || retry.toolKey() == reply.toolKey() {
			continue
		}
		if !admitted.TS.IsZero() && (admitted.toolKey() != retry.toolKey() || admitted.HookInvocationID != retry.HookInvocationID || admitted.Outcome != retry.Outcome) {
			return "not_observed", ""
		}
		if admitted.TS.IsZero() || retry.TS.Before(admitted.TS) {
			admitted = retry
		}
	}
	if admitted.TS.IsZero() {
		return "not_observed", ""
	}
	if finding.workflow {
		final = "allow"
	}
	return warnExecution(results[admitted.toolKey()], admitted.TS), final
}

func warnExecution(result findingResult, since time.Time) string {
	if result.conflict || result.firstAt.IsZero() || result.firstAt.Before(since) {
		return "not_observed"
	}
	if result.denied {
		return "prevented"
	}
	return result.result
}

func (r decisionRecord) toolKey() decisionKey {
	return decisionKey{r.SessionRef, r.Provider, r.key.thread, r.Correlation.ToolCallID}
}

const decisionCandidatesSQL = `SELECT t.rowid,t.routing
	FROM trace t JOIN trace_search r ON r.trace_rowid=t.rowid
	WHERE t.session_ref=? AND t.rowid>? AND t.rowid<=? AND t.ts_ns<=?
	AND (r.result IN ('succeeded','failed','cancelled','result_received') OR r.result GLOB 'failure:*'
		OR (r.result GLOB 'echo:*' AND NOT ` + precedingClaudeFailure + `)
		OR (t.provider='claude-code' AND r.kind='observation'))
	ORDER BY t.rowid LIMIT ?`

func decisionActions(ctx context.Context, tx *sql.Tx, through time.Time, watermark int64, rows decisionRows) (map[decisionKey]findingResult, error) {
	scopes, needed := map[string]bool{}, map[decisionKey]bool{}
	for _, f := range rows.findings {
		if f.held {
			if key := f.toolKey(); key.reference != "" {
				scopes[f.SessionRef] = true
				needed[key] = true
			}
			for _, retry := range rows.retries[f.key] {
				scopes[f.SessionRef] = true
				needed[retry.toolKey()] = true
			}
			continue
		}
		if key := f.toolKey(); key.reference != "" {
			scopes[f.SessionRef] = true
			needed[key] = true
		}
	}
	out := map[decisionKey]findingResult{}
	for scope := range scopes {
		if err := addDecisionActions(ctx, tx, scope, through.UnixNano(), watermark, needed, out); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func addDecisionActions(ctx context.Context, tx *sql.Tx, scope string, at, watermark int64, needed map[decisionKey]bool, out map[decisionKey]findingResult) error {
	for after := int64(0); ; {
		rows, err := tx.QueryContext(ctx, decisionCandidatesSQL, scope, after, watermark, at, watermark, decisionHistoryBatch)
		if err != nil {
			return err
		}
		type stored struct {
			id      int64
			routing []byte
		}
		var batch []stored
		for rows.Next() {
			var row stored
			if err = rows.Scan(&row.id, &row.routing); err != nil {
				break
			}
			batch = append(batch, row)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		after = batch[len(batch)-1].id
		for _, row := range batch {
			b, err := decodeRouting(ctx, tx, row.routing)
			if err != nil {
				return err
			}
			var route timelineRouting
			if err := json.Unmarshal(b, &route); err != nil {
				return err
			}
			a := route.Action
			if a == nil {
				continue
			}
			key := decisionKey{route.SessionRef, route.Provider, a.Thread, a.ToolCall}
			if !needed[key] || !slices.Contains([]string{"PostToolUse", "PostToolUseFailure", "PermissionDenied"}, a.Hook) {
				continue
			}
			if err := addDecisionResult(ctx, tx, row.id, key, out); err != nil {
				return err
			}
		}
	}
}

func addDecisionResult(ctx context.Context, tx *sql.Tx, rowID int64, key decisionKey, out map[decisionKey]findingResult) error {
	line, err := readDecisionSkeleton(ctx, tx, rowID)
	if err != nil {
		return err
	}
	var r trace.Record
	if json.Unmarshal(line, &r) != nil {
		return nil
	}
	execution := timeline.ObservedToolResult(r)
	denied := execution == "prevented"
	if denied {
		execution = ""
	}
	if denied || execution != "" {
		previous := out[key]
		merged := mergeFindingResult(previous, r.TS, execution, denied)
		if denied && (previous.firstAt.IsZero() || r.TS.Before(previous.firstAt)) {
			merged.reason = timeline.DecisionReasonPreview(capturedContent(line, r.Activity)["reason"])
			if r.Activity.Content["reason"].State == "capture_disabled" {
				merged.reasonState = "withheld"
			}
		}
		out[key] = merged
	}
	return nil
}

// DecisionActivityIDs resolves navigation only for displayed findings. A scope
// beyond the timeline's read budget still gets its decision row.
func (d *DB) DecisionActivityIDs(ctx context.Context, encoded string, findings map[string]FindingDecision) (map[string]string, error) {
	if len(findings) == 0 {
		return nil, nil
	}
	boundary, err := decodeSnapshot(encoded, decisionHistoryScope)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, tx, err := d.timelineTransaction(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer tx.Rollback()
	current, err := snapshotBoundary(ctx, tx, decisionHistoryScope)
	if err != nil {
		return nil, err
	}
	if current.CacheID != boundary.CacheID || current.Epoch != boundary.Epoch || current.Watermark < boundary.Watermark {
		return nil, timelineError("snapshot_expired", nil)
	}
	targets := make(map[string]string, len(findings))
	scopes := map[string]bool{}
	for id, f := range findings {
		targets[f.evidenceID] = id
		scopes[f.SessionRef] = true
	}
	activities := make(map[string]string, len(findings))
	for scope := range scopes {
		rows, owners, related, _, err := readScopedMetadata(ctx, tx, scope, boundary.Watermark)
		if errors.Is(err, context.DeadlineExceeded) {
			return activities, nil
		}
		if TimelineErrorCode(err) == "query_budget_exceeded" {
			continue
		}
		if err != nil {
			return nil, err
		}
		var metadata []timeline.Evidence
		for i, row := range rows {
			ref := owners[i]
			if related[ref] {
				id := evidenceIdentity(ref, row.FileKey, row.Offset, row.Digest)
				metadata = append(metadata, timeline.Evidence{ID: id, Record: row.routing.identityRecord(ref)})
			}
		}
		additional := make([]string, 0, len(related))
		for ref := range related {
			additional = append(additional, ref)
		}
		groups, err := timeline.Membership(ctx, scope, metadata, additional...)
		if errors.Is(err, context.DeadlineExceeded) {
			return activities, nil
		}
		if e, ok := err.(*timeline.Error); ok && e.Code == "query_budget_exceeded" {
			continue
		}
		if err != nil {
			return nil, err
		}
		for activity, evidence := range groups {
			for _, id := range evidence {
				if key := targets[id]; key != "" {
					activities[key] = activity
				}
			}
		}
	}
	return activities, tx.Commit()
}

func mergeFindingResult(old findingResult, at time.Time, result string, denied bool) findingResult {
	switch {
	case old.firstAt.IsZero():
		return findingResult{firstAt: at, result: result, denied: denied}
	case old.denied != denied:
		old.conflict = true
	case old.result == "result_received":
		old.result = result
	case result != "result_received" && old.result != result:
		old.conflict = true
	}
	if at.Before(old.firstAt) {
		old.firstAt = at
	}
	return old
}
