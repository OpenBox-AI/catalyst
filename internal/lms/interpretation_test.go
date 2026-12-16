package lms

import (
	"encoding/json"
	"testing"
)

func TestInterpretationVersionRequired(t *testing.T) {
	for _, version := range []string{"", `"interpretation_version":1,`} {
		var extraction ExtractResult
		if err := json.Unmarshal([]byte(`{`+version+`"uncertainties":[],"revision":1,"op":"preserve","goal":"","new_constraints":[],"released":[],"non_goals":[],"requirements":[],"area_paths":[]}`), &extraction); err == nil {
			t.Fatal("old extraction response accepted")
		}
		var check ConstraintCheckResult
		if err := json.Unmarshal([]byte(`{`+version+`"kind":"advisory","deny_targets":[],"allow_targets":[],"needs_judge":false}`), &check); err == nil {
			t.Fatal("old classification response accepted")
		}
	}
}
