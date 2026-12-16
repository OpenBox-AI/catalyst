package finops

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// projectionRow uses projectionColumns order for raw units and daily aggregates.
type projectionRow []any

var projectionColumns = strings.Fields("id project provider model session source_time item work_type activity purpose accounting day week month input output cache_read cache_write reasoning total estimated reported currency data units unknown_units priced_units aggregated cache_read_estimated split_estimated split_units")

func projectionInsert(rebuild bool) string {
	columns := strings.Join(projectionColumns, ",")
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(projectionColumns)), ",")
	query := "INSERT INTO finops_units (" + columns + ") VALUES (" + placeholders + ")"
	if rebuild {
		return query
	}
	// SQLite compares row values with IS NOT so two NULLs compare equal,
	// including nullable costs, token dimensions and aggregate receipt data.
	fields := strings.Join(projectionColumns[1:], ",")
	incoming := "excluded." + strings.Join(projectionColumns[1:], ",excluded.")
	return query + " ON CONFLICT(id) DO UPDATE SET (" + fields + ")=(" + incoming + ") WHERE (" + fields + ") IS NOT (" + incoming + ")"
}

func existingProjectionIDs(tx *sql.Tx) (map[string]struct{}, error) {
	rows, err := tx.Query("SELECT id FROM finops_units")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = struct{}{}
	}
	return ids, rows.Err()
}

func writeProjectionRows(tx *sql.Tx, st state, loc *time.Location, rebuild bool) error {
	var remaining map[string]struct{}
	if rebuild {
		if _, err := tx.Exec("DROP TABLE IF EXISTS finops_units;" + unitsSchema); err != nil {
			return err
		}
	} else {
		var err error
		remaining, err = existingProjectionIDs(tx)
		if err != nil {
			return err
		}
	}
	stmt, err := tx.Prepare(projectionInsert(rebuild))
	if err != nil {
		return err
	}
	defer stmt.Close()
	write := func(row projectionRow, err error) error {
		if err != nil {
			return err
		}
		delete(remaining, row[0].(string))
		_, err = stmt.Exec(row...)
		return err
	}
	for _, unit := range canonicalUnits(st) {
		if err := write(unitProjectionRow(st, unit, loc)); err != nil {
			return err
		}
	}
	for key, a := range st.Aggregates {
		if err := write(aggregateProjectionRow(st, key, a)); err != nil {
			return err
		}
	}
	for id := range remaining {
		if _, err := tx.Exec("DELETE FROM finops_units WHERE id=?", id); err != nil {
			return err
		}
	}
	return nil
}

func unitProjectionRow(st state, u ReceiptUnit, loc *time.Location) (projectionRow, error) {
	itemID := ""
	typ := "unknown"
	activity := "unknown"
	if u.Allocation != nil {
		// Usage of folded work counts under the work it was folded into,
		// as aggregates already do.
		itemID = survivingItem(st.Items, u.Allocation.WorkItemID)
		if itemID != u.Allocation.WorkItemID {
			resolved := *u.Allocation
			resolved.WorkItemID = itemID
			u.Allocation = &resolved
		}
		activity = u.Allocation.Activity
		// A legacy or damaged item with no type reads as unknown.
		if item, ok := st.Items[itemID]; ok && item.Type != "" {
			typ = item.Type
		}
	}
	day, week, month := calendar(u.SourceTime.In(loc))
	var estimated, reported *int64
	currency := ""
	if u.Estimate != nil && u.Estimate.Currency == "USD" {
		estimated = &u.Estimate.Nanos
	}
	if u.Reported != nil {
		reported = &u.Reported.Nanos
		currency = u.Reported.Currency
	}
	unknown, priced := 0, 0
	if u.Tokens.Total == nil {
		unknown = 1
	}
	var cacheRead, splitEstimated *int64
	splitUnits := 0
	if estimated != nil {
		priced = 1
		if cacheRead = cacheReadPart(u.Observation, st.Head.Control.Rates); cacheRead != nil {
			splitEstimated, splitUnits = estimated, 1
		}
	}
	b, err := json.Marshal(u)
	if err != nil {
		return nil, err
	}
	return projectionRow{u.ID, u.Project, u.Provider, u.Model, u.SessionID, sqlTime(u.SourceTime), itemID, typ, activity, u.Purpose, u.Accounting, day, week, month, u.Tokens.Input, u.Tokens.Output, u.Tokens.CacheRead, u.Tokens.CacheWrite, u.Tokens.Reasoning, u.Tokens.Total, estimated, reported, currency, b, 1, unknown, priced, 0, cacheRead, splitEstimated, splitUnits}, nil
}

// A daily aggregate keeps the civil day it was folded under.
func aggregateProjectionRow(st state, key string, a aggregate) (projectionRow, error) {
	date, e := time.Parse("2006-01-02", a.Day)
	if e != nil {
		return nil, fmt.Errorf("%w: aggregate day %q", ErrUnavailable, a.Day)
	}
	day, week, month := calendar(date)
	itemID := survivingItem(st.Items, a.WorkItemID)
	typ := a.WorkType
	if item, ok := st.Items[itemID]; ok && itemID != "" {
		typ = item.Type
	}
	if typ == "" {
		typ = "unknown"
	}
	var reported *int64
	if a.Currency != "" {
		reported = a.ReportedNanos
	}
	var activity any
	if a.Activity != "" {
		activity = a.Activity
	}
	return projectionRow{"aggregate:" + key, a.Project, a.Provider, a.Model, nil, sqlTime(a.Start), itemID, typ, activity, a.Purpose, a.Accounting, day, week, month, a.Tokens.Input, a.Tokens.Output, a.Tokens.CacheRead, a.Tokens.CacheWrite, a.Tokens.Reasoning, a.Tokens.Total, a.EstimatedUSDNanos, reported, a.Currency, nil, a.Units, a.UnknownUnits, a.PricedUnits, 1, a.EstimatedCacheReadUSDNanos, a.SplitRecordedUSDNanos, a.SplitRecordedUnits}, nil
}
