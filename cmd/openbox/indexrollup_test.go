package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// dayFindingRows reads the raw findings lines recorded on one UTC day, as
// the index stores them.
func dayFindingRows(t *testing.T, home string, from, to time.Time) []readindex.FindingRow {
	t.Helper()
	dir := store.FindingsDir(store.Dir(home))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []readindex.FindingRow
	for _, e := range entries {
		ref := strings.TrimSuffix(e.Name(), ".jsonl")
		f, err := os.Open(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			rec, ok := store.ParseLine(sc.Bytes(), ref)
			if ok && !rec.TS.Before(from) && rec.TS.Before(to) {
				out = append(out, readindex.FindingRow{Ref: ref, Line: append([]byte(nil), sc.Bytes()...)})
			}
		}
		f.Close()
	}
	return out
}

// dayEnforcementLines reads the raw enforcement sink lines recorded on one
// UTC day, from every segment, as the index stores them.
func dayEnforcementLines(t *testing.T, from, to time.Time) [][]byte {
	t.Helper()
	raw, err := hookflow.ReadSegments(hookflow.DefaultEnforcementPath())
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, l := range bytes.Split(raw, []byte("\n")) {
		if l = bytes.TrimSpace(l); len(l) == 0 {
			continue
		}
		var rec struct {
			TS string `json:"ts"`
		}
		if json.Unmarshal(l, &rec) != nil {
			continue
		}
		if at, err := time.Parse(time.RFC3339Nano, rec.TS); err == nil && !at.Before(from) && at.Before(to) {
			out = append(out, l)
		}
	}
	return out
}

func TestRollupDayMatchesReview(t *testing.T) {
	home := todayHome(t)
	reviewWeek(t, home)
	db := testStore(t, home, todayNow)
	for _, back := range []int{4, 5} {
		day := readindex.UTCDay(todayNow.AddDate(0, 0, -back))
		end := day.AddDate(0, 0, 1)

		got, err := rollupDay(home)(day, dayFindingRows(t, home, day, end), dayEnforcementLines(t, day, end))
		if err != nil {
			t.Fatal(err)
		}

		recs, err := store.ReadAll(store.Dir(home), day)
		if err != nil {
			t.Fatal(err)
		}
		var dayRecs []store.Record
		for _, r := range recs {
			if r.TS.Before(end) {
				dayRecs = append(dayRecs, r)
			}
		}
		ruleBlocks, err := readRuleBlocks(home, day, db)
		if err != nil {
			t.Fatal(err)
		}
		var blocks []ruleBlock
		for _, b := range ruleBlocks {
			if b.At.Before(end) {
				blocks = append(blocks, b)
			}
		}
		want := map[string]*reviewRule{}
		accumulateReview(want, dayRecs, blocks)

		if len(got) != len(want) || len(want) == 0 {
			t.Fatalf("day %s: %d rollups, want %d (non-zero)", day.Format(time.DateOnly), len(got), len(want))
		}
		for _, g := range got {
			w := want[g.Kind+"|"+g.Rule]
			if w == nil {
				t.Fatalf("day %s: unexpected rollup %s|%s", day.Format(time.DateOnly), g.Kind, g.Rule)
			}
			if g.Blocked != w.Blocked || g.AllowedOnce != w.AllowedOnce || g.AllowedAlways != w.AllowedAlways ||
				g.FalseAlarm != w.FalseAlarm || g.RealAttack != w.RealAttack || g.Category != w.Category {
				t.Errorf("day %s %s|%s: got %+v, want %+v", day.Format(time.DateOnly), g.Kind, g.Rule, g, *w)
			}
			if g.LastAt.Before(day) || !g.LastAt.Before(end) {
				t.Errorf("day %s %s|%s: last_at %v outside the day", day.Format(time.DateOnly), g.Kind, g.Rule, g.LastAt)
			}
		}
	}
}
