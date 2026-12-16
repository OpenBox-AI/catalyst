package finops

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
)

// Coverage decodes only the fields it counts. Each must read exactly what a
// whole stored unit holds, set or absent.
func TestCoverageUnitReadsWhatAStoredUnitHolds(t *testing.T) {
	full := ReceiptUnit{Observation: Observation{SessionRef: "sref1_x", Purpose: "openbox_analysis", Overlap: "collection_gap",
		Issues: []string{"timeout", "timeout", "rate_limited"}, MeasurementState: "partial",
		Tokens: Tokens{Input: Ptr(3), Total: Ptr(9)}, Model: "m", Evidence: "e"}, Accounting: "additive"}
	for _, u := range []ReceiptUnit{full, {Accounting: "uncertain"}, {Observation: Observation{Tokens: Tokens{Total: Ptr(0)}}}} {
		raw, err := json.Marshal(u)
		if err != nil {
			t.Fatal(err)
		}
		var got coverageUnit
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		want := coverageUnit{SessionRef: u.SessionRef, Overlap: u.Overlap, Accounting: u.Accounting, Issues: u.Issues,
			Purpose: u.Purpose, MeasurementState: u.MeasurementState}
		want.Tokens.Total = u.Tokens.Total
		if !reflect.DeepEqual(got, want) || !slices.Equal(got.Issues, u.Issues) {
			t.Fatalf("coverage read %+v from %s, want %+v", got, raw, want)
		}
	}
}
