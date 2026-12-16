package readindex

import (
	"context"
	"database/sql"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// activityDecisionStages uses the existing hook index to skip unrelated bodies.
// A pending hook-index backfill falls back to the snapshot's scoped metadata
// for the affected row IDs, so earlier evidence remains available.
const activityDecisionStages = `SELECT h.trace_rowid
	FROM hook_records h JOIN trace t ON t.rowid=h.trace_rowid
	WHERE h.provider=? AND h.stage IN ('decision.response','decision.retry')
	AND h.ts_ns>=? AND t.session_ref=? AND t.rowid<=?`

func (d *DB) indexedHoldEvidence(ctx context.Context, snapshot *Snapshot, hold trace.Record) (map[int64]bool, int64, error) {
	db, tx, err := d.timelineTransaction(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer db.Close()
	defer tx.Rollback()

	current, err := snapshotBoundary(ctx, tx, snapshot.Boundary.SessionRef)
	if err != nil {
		return nil, 0, err
	}
	if current.CacheID != snapshot.Boundary.CacheID || current.Epoch != snapshot.Boundary.Epoch ||
		current.Watermark < snapshot.Boundary.Watermark {
		return nil, 0, timelineError("snapshot_expired", nil)
	}

	var backfill int64
	err = tx.QueryRowContext(ctx, `SELECT CAST(value AS INTEGER) FROM meta WHERE key=?`, hookBackfillKey).Scan(&backfill)
	if err != nil && err != sql.ErrNoRows {
		return nil, 0, normalizeTimelineDBError(err)
	}
	indexed := map[int64]bool{}
	rows, err := tx.QueryContext(ctx, activityDecisionStages, hold.Provider, hold.TS.UnixNano(), hold.SessionRef, snapshot.Boundary.Watermark)
	if err != nil {
		return nil, 0, normalizeTimelineDBError(err)
	}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			break
		}
		indexed[id] = true
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return nil, 0, normalizeTimelineDBError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, normalizeTimelineDBError(err)
	}
	return indexed, backfill, nil
}

func (d *DB) addActivityHoldEvidence(ctx context.Context, dir string, snapshot *Snapshot, builder *timeline.Builder, hold trace.Record, refs map[string]bool) error {
	indexed, backfill, err := d.indexedHoldEvidence(ctx, snapshot, hold)
	if err != nil {
		return err
	}
	inThread := func(row EvidenceRow) bool {
		a := row.routing.Action
		return row.SessionRef == hold.SessionRef && row.routing.Provider == hold.Provider &&
			row.recorded >= hold.TS.UnixNano() && a != nil && a.Source == "hook" &&
			a.Thread == hold.Correlation.ThreadID
	}
	selectRows := func(include func(EvidenceRow) bool) *Snapshot {
		selected := *snapshot
		selected.Rows = nil
		for _, row := range snapshot.Rows {
			if inThread(row) && include(row) {
				selected.Rows = append(selected.Rows, row)
			}
		}
		return &selected
	}

	// An agent's answer and a retry are tool calls; a developer's chat
	// answer is a prompt.
	decisions := selectRows(func(row EvidenceRow) bool {
		a := row.routing.Action
		return (a.Hook == "PreToolUse" && a.ToolCall != "" || a.Hook == "UserPromptSubmit") && (indexed[row.RowID] || row.RowID <= backfill)
	})
	retries := map[string]bool{}
	err = d.visitEvidence(ctx, dir, decisions, true, func(row EvidenceRow) error {
		r := row.Record
		r.SessionRef = row.SessionRef
		if !refs[timeline.HoldReference(r)] {
			return nil
		}
		switch r.Stage {
		case trace.StageDecisionRetry:
			if r.Correlation != nil && r.Correlation.ToolCallID != "" {
				retries[r.Correlation.ToolCallID] = true
			}
		case trace.StageDecisionResponse:
		default:
			return nil
		}
		return builder.AddHoldSupport(row.EvidenceID, r)
	})
	if err != nil || len(retries) == 0 {
		return err
	}

	results := selectRows(func(row EvidenceRow) bool {
		a := row.routing.Action
		if a.ToolCall == "" || !retries[a.ToolCall] {
			return false
		}
		// Older result rows carry the native ToolResult event and execution
		// fields, but may have no explicit hook label in routing.
		return a.Hook == "" || a.Hook == "PostToolUse" || a.Hook == "PostToolUseFailure" || a.Hook == "PermissionDenied"
	})
	return d.visitEvidence(ctx, dir, results, true, func(row EvidenceRow) error {
		r := row.Record
		r.SessionRef = row.SessionRef
		return builder.AddHoldSupport(row.EvidenceID, r)
	})
}
