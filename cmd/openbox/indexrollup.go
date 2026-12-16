package main

import (
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// rollupDay folds one UTC day of raw rows into rule rollups with the counting
// code review uses, so a review window that reaches past the raw window adds
// up the same way. A REQUIRE_APPROVAL block's answered state is taken as of
// the fold.
func rollupDay(home string) readindex.RollupFunc {
	return func(day time.Time, findings []readindex.FindingRow, lines [][]byte) ([]readindex.RuleRollup, error) {
		var recs []store.Record
		for _, f := range findings {
			if rec, ok := store.ParseLine(f.Line, f.Ref); ok {
				recs = append(recs, rec)
			}
		}
		blocks := ruleBlocksFromLines(lines, day, ackAnswers(home))
		rows := map[string]*reviewRule{}
		accumulateReview(rows, recs, blocks)

		keys := make([]string, 0, len(rows))
		for k := range rows {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]readindex.RuleRollup, 0, len(keys))
		for _, k := range keys {
			r := rows[k]
			out = append(out, readindex.RuleRollup{Kind: r.Kind, Rule: r.Rule, Category: r.Category, LastAt: r.LastAt,
				Blocked: r.Blocked, AllowedOnce: r.AllowedOnce, AllowedAlways: r.AllowedAlways,
				FalseAlarm: r.FalseAlarm, RealAttack: r.RealAttack, UsefulBlock: r.UsefulBlock})
		}
		return out, nil
	}
}
