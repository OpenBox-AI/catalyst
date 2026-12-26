package constraints

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestCorrectionIsOfferedOncePerGoal(t *testing.T) {
	var s State
	s.Extracted.Goal = Goal{Text: "Fix the report", Revision: 1}
	if CorrectionOffered(s, "a") || !OfferCorrection(&s, "a") || !CorrectionOffered(s, "a") {
		t.Fatal("the first stopped attempt did not get its correction")
	}
	if OfferCorrection(&s, "a") || s.Corrections.Holds["a"] != 2 {
		t.Fatalf("a repeat was corrected again or not counted: %+v", s.Corrections)
	}
	if CorrectionOffered(s, "b") || !OfferCorrection(&s, "b") {
		t.Fatal("one rule used up the correction of another")
	}
	s.Extracted.Goal.Revision = 2
	if !CorrectionOffered(s, "a") {
		t.Fatal("a new revision of the same goal started the counts again")
	}
	s.Extracted.Goal.Text = "Write the release notes"
	if CorrectionOffered(s, "a") || !OfferCorrection(&s, "a") || s.Corrections.Holds["a"] != 1 {
		t.Fatalf("a new goal kept the old counts: %+v", s.Corrections)
	}
	raw, err := json.Marshal(s.Corrections)
	if err != nil || strings.Contains(string(raw), "release notes") {
		t.Fatalf("the stored counts hold content: %s, %v", raw, err)
	}
}

func TestCorrectionCountsAreBounded(t *testing.T) {
	var s State
	for i := range maxGuidedCorrections + 5 {
		if OfferCorrection(&s, strconv.Itoa(i)) != (i < maxGuidedCorrections) {
			t.Fatalf("offer %d ignored the limit", i)
		}
	}
	if len(s.Corrections.Holds) != maxGuidedCorrections {
		t.Fatalf("%d digests stored", len(s.Corrections.Holds))
	}
}
