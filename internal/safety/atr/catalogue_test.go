package atr

import "testing"

func TestCatalogue_Counts(t *testing.T) {
	cat, err := LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	eff := 0
	for _, r := range cat.Rules {
		if r.Effective {
			eff++
		}
	}
	if len(cat.Rules) != 844 || eff != 836 {
		t.Fatalf("catalogue lists %d rules, %d effective; want 844 and 836", len(cat.Rules), eff)
	}
	if cat.Version != "v4.3.1" || CorpusVersion() != "atr-v4.3.1" {
		t.Fatalf("version %q / %q", cat.Version, CorpusVersion())
	}
}

// TestCatalogue_LanesAgreeWithCompiled holds rules.json, the embedded lane
// table and the compiled engine to one answer per rule.
func TestCatalogue_LanesAgreeWithCompiled(t *testing.T) {
	cat, err := LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	table, err := loadLaneTable()
	if err != nil {
		t.Fatal(err)
	}
	c := testCorpus(t)
	e := New(c, Options{AsTested: true})
	for _, r := range c.Rules {
		row, ok := cat.Rules[r.ID]
		if !ok {
			t.Errorf("%s: not in the catalogue", r.ID)
			continue
		}
		entry, ok := table.Rules[r.ID]
		if !ok {
			t.Errorf("%s: not in the lane table", r.ID)
			continue
		}
		lane, gap, _ := e.RuleLane(r.ID)
		if row.Lane != lane || entry.Lane != lane {
			t.Errorf("%s: compiled lane %s, lane table %s, catalogue %s", r.ID, lane, entry.Lane, row.Lane)
		}
		if gap && !entry.EngineGap {
			t.Errorf("%s: a pattern compiles in neither lane but the table says no gap", r.ID)
		}
		if row.EngineGap != entry.EngineGap || row.SyncEligible != entry.SyncEligible {
			t.Errorf("%s: catalogue gap=%t sync=%t, lane table gap=%t sync=%t", r.ID, row.EngineGap, row.SyncEligible, entry.EngineGap, entry.SyncEligible)
		}
	}
}
