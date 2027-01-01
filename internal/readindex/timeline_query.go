package readindex

import (
	"context"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func snapshotBuilder(snapshot *Snapshot, options timeline.Options) (*timeline.Builder, error) {
	for scope := range snapshot.scopes {
		options.AdditionalScopes = append(options.AdditionalScopes, scope)
	}
	return timeline.NewBuilder(snapshot.Boundary.SessionRef, options)
}

func (d *DB) projectSnapshot(ctx context.Context, dir string, snapshot *Snapshot, options timeline.Options) ([]timeline.Activity, error) {
	builder, err := snapshotBuilder(snapshot, options)
	if err != nil {
		return nil, err
	}
	err = d.visitEvidence(ctx, dir, snapshot, true, func(row EvidenceRow) error {
		// Preserve producer identity even when a related session is selected.
		r := row.Record
		r.SessionRef = row.SessionRef
		return builder.Add(row.EvidenceID, r)
	})
	if err != nil {
		return nil, err
	}
	return builder.Build(ctx)
}

// ReadTimeline projects and searches all retained scoped evidence before paging.
// A body failure returns no partial page or changed total.
func (d *DB) ReadTimeline(ctx context.Context, dir, scope, encoded string, filters timeline.Filters, cursor string, fromEnd bool) (*Snapshot, timeline.Result, error) {
	return d.ReadTimelineSized(ctx, dir, scope, encoded, filters, cursor, fromEnd, timeline.PageSize, nil)
}

// ReadTimelineSized is ReadTimeline with pages of size actions. A page that
// fits refuses is cut to half the size, down to an ordinary page, from the
// same projection: that is what a read of a long session costs.
func (d *DB) ReadTimelineSized(ctx context.Context, dir, scope, encoded string, filters timeline.Filters, cursor string, fromEnd bool, size int, fits func(*Snapshot, timeline.Result) bool) (*Snapshot, timeline.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	f, err := filters.Normalize()
	if err != nil {
		return nil, timeline.Result{}, err
	}
	snapshot, err := d.ReadSnapshot(ctx, scope, encoded)
	if err != nil {
		return nil, timeline.Result{}, err
	}
	activities, err := d.projectSnapshot(ctx, dir, snapshot, timeline.Options{Query: f.Query, BodyLimit: 512, ListOnly: true})
	if err != nil {
		return nil, timeline.Result{}, err
	}
	for {
		// Coverage gaps are reported by the raw trace modes, not the list.
		result, err := timeline.QuerySized(ctx, scope, snapshot.Encoded, activities, f, cursor, fromEnd, size)
		if err != nil {
			return nil, timeline.Result{}, err
		}
		if size == timeline.PageSize || fits == nil || fits(snapshot, result) {
			return snapshot, result, nil
		}
		size = max(size/2, timeline.PageSize)
	}
}

// ReadTurns summarizes the requested turns from the same list-only projection
// ReadTimeline pages, so it can expose no content the list view does not.
func (d *DB) ReadTurns(ctx context.Context, dir, scope, encoded string, ids []string) (*Snapshot, []timeline.TurnSummary, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	snapshot, err := d.ReadSnapshot(ctx, scope, encoded)
	if err != nil {
		return nil, nil, nil, err
	}
	activities, err := d.projectSnapshot(ctx, dir, snapshot, timeline.Options{BodyLimit: 512, ListOnly: true})
	if err != nil {
		return nil, nil, nil, err
	}
	turns, missing, err := timeline.Turns(ctx, activities, ids)
	if err != nil {
		return nil, nil, nil, err
	}
	return snapshot, turns, missing, nil
}

func (d *DB) ReadActivity(ctx context.Context, dir, scope, encoded, id string, bodyLimit int) (timeline.Activity, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	snapshot, selected, ids, err := d.activitySnapshot(ctx, scope, encoded, id)
	if err != nil {
		return timeline.Activity{}, err
	}
	builder, err := snapshotBuilder(snapshot, timeline.Options{BodyLimit: bodyLimit})
	if err != nil {
		return timeline.Activity{}, err
	}
	base := *snapshot
	base.Rows = selected
	var hold trace.Record
	findings := map[string]map[string]bool{}
	if err := d.visitEvidence(ctx, dir, &base, true, func(row EvidenceRow) error {
		r := row.Record
		r.SessionRef = row.SessionRef
		if timeline.HoldRefusal(r) && (hold.TS.IsZero() || r.TS.Before(hold.TS)) {
			hold = r
		}
		if r.Stage == trace.StageDecisionFinding {
			if ref := timeline.HoldReference(r); ref != "" {
				if findings[r.HookInvocationID] == nil {
					findings[r.HookInvocationID] = map[string]bool{}
				}
				findings[r.HookInvocationID][ref] = true
			}
		}
		return builder.Add(row.EvidenceID, r)
	}); err != nil {
		return timeline.Activity{}, err
	}
	if refs := findings[hold.HookInvocationID]; len(refs) != 0 && hold.Correlation != nil && hold.Correlation.ThreadID != "" {
		if err := d.addActivityHoldEvidence(ctx, dir, snapshot, builder, hold, refs); err != nil {
			return timeline.Activity{}, err
		}
	}
	details, err := builder.Build(ctx)
	if err != nil {
		return timeline.Activity{}, err
	}
	for _, detail := range details {
		if detail.Item.ID == id {
			actual := slices.Clone(detail.Evidence)
			slices.Sort(actual)
			if !slices.Equal(actual, ids) {
				return timeline.Activity{}, timelineError("evidence_unreadable", nil)
			}
			return detail, nil
		}
	}
	return timeline.Activity{}, timelineError("activity_not_found", nil)
}

// ActivitySnapshot selects exact activity membership without loading its bodies.
// VisitEvidence validates and streams the selected records in one traversal.
func (d *DB) ActivitySnapshot(ctx context.Context, scope, encoded, id string) (*Snapshot, error) {
	snapshot, rows, _, err := d.activitySnapshot(ctx, scope, encoded, id)
	if err != nil {
		return nil, err
	}
	snapshot.Rows = rows
	return snapshot, nil
}

func (d *DB) activitySnapshot(ctx context.Context, scope, encoded, id string) (*Snapshot, []EvidenceRow, []string, error) {
	if encoded == "" {
		return nil, nil, nil, timelineError("invalid_snapshot", nil)
	}
	snapshot, err := d.ReadSnapshot(ctx, scope, encoded)
	if err != nil {
		return nil, nil, nil, err
	}
	metadata := make([]timeline.Evidence, 0, len(snapshot.Rows))
	for _, row := range snapshot.Rows {
		metadata = append(metadata, timeline.Evidence{ID: row.EvidenceID, Record: row.routing.identityRecord(row.SessionRef)})
	}
	var scopes []string
	for producer := range snapshot.scopes {
		scopes = append(scopes, producer)
	}
	membership, err := timeline.Membership(ctx, scope, metadata, scopes...)
	if err != nil {
		return nil, nil, nil, err
	}
	ids, found := membership[id]
	if !found {
		return nil, nil, nil, timelineError("activity_not_found", nil)
	}
	evidence := make(map[string]bool, len(ids))
	for _, e := range ids {
		evidence[e] = true
	}
	selected := make([]EvidenceRow, 0, len(evidence))
	for _, row := range snapshot.Rows {
		if evidence[row.EvidenceID] {
			selected = append(selected, row)
		}
	}
	return snapshot, selected, ids, nil
}
