package session

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// The identifiers are built at run time, like every value a secret
// detector could read.
var (
	fileKey = strings.Repeat("Ab3dE", 4) + "x9"
	docID   = "1" + strings.Repeat("qW7", 9)
)

func TestURLValuesReadsPathSegmentsAndQueryValues(t *testing.T) {
	text := "open https://design.example.invalid/design/" + fileKey + "/Onboarding-Flows?node-id=12-34&mode=dev, then " +
		"(https://docs.example.invalid/document/d/" + docID + "/edit?usp=sharing_link)."
	got := URLValues(text)
	for _, want := range []string{fileKey, "Onboarding-Flows", docID, "sharing_link"} {
		if !slices.Contains(got, want) {
			t.Errorf("URLValues missed %q; got %q", want, got)
		}
	}
	for _, not := range []string{"design", "12-34", "dev", "edit", "design.example.invalid"} {
		if slices.Contains(got, not) {
			t.Errorf("URLValues kept %q, which is a host or under %d characters", not, minURLValueLen)
		}
	}
	if got := URLValues("no link, just " + fileKey); len(got) != 0 {
		t.Errorf("a value outside a URL was read: %q", got)
	}
	// The user info of a URL is not a path segment or a query value.
	if got := URLValues("https://deploy:" + docID + "@registry.example.invalid/v2/"); slices.Contains(got, docID) {
		t.Errorf("a URL's password was read as an identifier: %q", got)
	}
	// Percent-encoding is decoded, so the value matches its plain form.
	if got := URLValues("https://x.example.invalid/a/" + fileKey[:4] + "%2D" + fileKey[4:]); !slices.Contains(got, fileKey[:4]+"-"+fileKey[4:]) {
		t.Errorf("a percent-encoded segment was not decoded: %q", got)
	}
}

func TestURLValuesIsBounded(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 3*maxURLValues; i++ {
		fmt.Fprintf(&b, "https://x.example.invalid/item/value-%08d ", i)
	}
	if got := URLValues(b.String()); len(got) != maxURLValues {
		t.Errorf("URLValues returned %d values, want the bound %d", len(got), maxURLValues)
	}
	if got := URLValues("https://x.example.invalid/" + strings.Repeat("a", maxURLValueLen+1)); len(got) != 0 {
		t.Errorf("an over-long segment was kept")
	}
}

func TestURLIdentifiersAreFingerprintsOnly(t *testing.T) {
	dir := t.TempDir()
	ref := "sess-url-ids"
	fp := "fp-" + strings.Repeat("0", 60)
	if err := Update(dir, ref, func(st *State) error {
		RecordURLIdentifiers(st, []string{fp, "", fp})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st, err := Load(dir, ref)
	if err != nil {
		t.Fatal(err)
	}
	if !SeenInURL(st, fp) || SeenInURL(st, "other") || SeenInURL(st, "") {
		t.Errorf("SeenInURL = %v for the recorded fingerprint; state %+v", SeenInURL(st, fp), st.URLIdentifiers)
	}
	if len(st.URLIdentifiers) != 1 {
		t.Errorf("a repeated fingerprint was kept twice: %q", st.URLIdentifiers)
	}
	raw, err := os.ReadFile(Path(dir, ref))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), fileKey) {
		t.Error("the state file holds a raw identifier")
	}
}

func TestURLIdentifiersKeepTheNewest(t *testing.T) {
	var st State
	for i := 0; i < urlIdentifiersKept+10; i++ {
		RecordURLIdentifiers(&st, []string{fmt.Sprintf("fp-%d", i)})
	}
	if len(st.URLIdentifiers) != urlIdentifiersKept {
		t.Fatalf("kept %d, want %d", len(st.URLIdentifiers), urlIdentifiersKept)
	}
	if SeenInURL(st, "fp-0") || !SeenInURL(st, fmt.Sprintf("fp-%d", urlIdentifiersKept+9)) {
		t.Error("the oldest fingerprint should be dropped and the newest kept")
	}
	// Seeing an old one again makes it the newest.
	RecordURLIdentifiers(&st, []string{"fp-10"})
	if st.URLIdentifiers[len(st.URLIdentifiers)-1] != "fp-10" {
		t.Error("a re-recorded fingerprint did not move to the end")
	}
}
