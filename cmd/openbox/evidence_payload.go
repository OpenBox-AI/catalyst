package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var errPreservationTooLarge = errors.New("activity exceeds the preservation size budget; select a smaller activity")

// Each half reserves space for one representation: source records and their
// projection. The final envelope check remains independent defense in depth.
var preservationPartBytes = trace.ArchivePayloadBytes / 2

func archiveJSON(redactor *decision.Redactor, value any, limit int) (json.RawMessage, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, errPreservationTooLarge
	}
	safe, _, _ := redactor.RedactText(string(raw))
	if len(safe) > limit {
		return nil, errPreservationTooLarge
	}
	if !json.Valid([]byte(safe)) {
		return nil, errors.New("saved evidence could not be safely redacted")
	}
	return json.RawMessage(safe), nil
}

func preservedActivityRecords(ctx context.Context, db *readindex.DB, dir string, in evidenceInput) (timeline.Activity, []json.RawMessage, error) {
	var empty timeline.Activity
	snapshot, err := db.ActivitySnapshot(ctx, in.SessionRef, in.Snapshot, in.ActivityID)
	if err != nil {
		return empty, nil, err
	}
	if len(snapshot.Rows) > 256 {
		return empty, nil, errPreservationTooLarge
	}
	scopes := []string{}
	for _, row := range snapshot.Rows {
		if !slices.Contains(scopes, row.SessionRef) {
			scopes = append(scopes, row.SessionRef)
		}
	}
	builder, err := timeline.NewBuilder(in.SessionRef, timeline.Options{BodyLimit: trace.MaxBodyBytes, AdditionalScopes: scopes})
	if err != nil {
		return empty, nil, err
	}
	redactor := decision.NewRedactor()
	records := []json.RawMessage{}
	remaining := preservationPartBytes - 2
	err = db.VisitEvidence(ctx, dir, snapshot, func(row readindex.EvidenceRow) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		raw, err := archiveJSON(redactor, row.Record, remaining-1)
		if err != nil {
			return err
		}
		remaining -= len(raw) + 1
		var safe trace.Record
		if err = json.Unmarshal(raw, &safe); err != nil {
			return err
		}
		// Producer scope comes from the validated snapshot, not body text.
		safe.SessionRef = row.SessionRef
		if err = builder.Add(row.EvidenceID, safe); err != nil {
			return err
		}
		records = append(records, raw)
		return nil
	})
	if err != nil {
		return empty, nil, err
	}
	details, err := builder.Build(ctx)
	if err != nil {
		return empty, nil, err
	}
	for _, detail := range details {
		if detail.Item.ID == in.ActivityID && len(detail.Evidence) == len(records) {
			return detail, records, nil
		}
	}
	return empty, nil, errors.New("activity evidence changed or is unavailable")
}
