package constraints

import (
	"math"
	"reflect"
	"testing"
)

func TestTopK_Ranks(t *testing.T) {
	idx := Index{Components: []Component{
		{Name: "NewsFeed", Path: "src/components/NewsFeed.tsx", Props: []string{"items"}},
		{Name: "IconButton", Path: "src/components/ui/IconButton.tsx", Props: []string{"aria-label", "icon", "onClick"}},
		{Name: "Card", Path: "src/components/Card.tsx", Props: []string{"children", "title"}},
		{Name: "Button", Path: "src/components/ui/Button.tsx", Props: []string{"disabled", "label", "onClick", "variant"}},
		{Name: "Button", Path: "src/legacy/Button.tsx", Props: []string{"label", "onClick"}},
	}}

	got := TopK(idx, "NewButton", []string{"label", "onClick"}, 5)
	// nameScore = max(Jaccard, share of the candidate's name tokens in "NewButton").
	// legacy Button:  0.6*max(1/2, 1/1) + 0.4*(2/2) = 1.0
	// ui Button:      0.6*max(1/2, 1/1) + 0.4*(2/4) = 0.8
	// IconButton:     0.6*max(1/3, 1/2) + 0.4*(1/4) = 0.4
	// NewsFeed, Card: no shared name token or prop, so not candidates at all.
	want := []Candidate{
		{Name: "Button", Path: "src/legacy/Button.tsx", Props: []string{"label", "onClick"}, Score: 1},
		{Name: "Button", Path: "src/components/ui/Button.tsx", Props: []string{"disabled", "label", "onClick", "variant"}, Score: 0.8},
		{Name: "IconButton", Path: "src/components/ui/IconButton.tsx", Props: []string{"aria-label", "icon", "onClick"}, Score: 0.4},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("TopK:\n got  %+v\n want %+v", got, want)
	}

	if got := TopK(idx, "NewButton", []string{"label", "onClick"}, 1); len(got) != 1 || got[0].Path != "src/legacy/Button.tsx" {
		t.Errorf("k=1: %+v", got)
	}
	if got := TopK(idx, "NewButton", nil, 0); len(got) != 0 {
		t.Errorf("k=0: %+v", got)
	}
	// Prop names compare case-insensitively; a name with no props still
	// matches on its tokens alone.
	if got := TopK(idx, "ButtonCard", []string{"ONCLICK"}, 2); len(got) != 2 || got[0].Name != "Button" || got[1].Name != "Button" {
		t.Errorf("case folding: %+v", got)
	}
	if got := TopK(Index{}, "Button", []string{"label"}, 3); len(got) != 0 {
		t.Errorf("empty index: %+v", got)
	}
}

func TestRetrieveNameTokens(t *testing.T) {
	cases := map[string][]string{
		"NewButton":     {"new", "button"},
		"HTMLButton":    {"html", "button"},
		"IconButton2":   {"icon", "button", "2"},
		"login-form":    {"login", "form"},
		"useAuthState":  {"use", "auth", "state"},
		"":              nil,
		"Icon.Svg":      {"icon", "svg"},
		"XMLHttpLoader": {"xml", "http", "loader"},
	}
	for in, want := range cases {
		if got := nameTokens(in); !reflect.DeepEqual(got, want) {
			t.Errorf("nameTokens(%q) = %v, want %v", in, got, want)
		}
	}
	if s := jaccard(nil, nil); s != 0 || math.IsNaN(s) {
		t.Errorf("jaccard of two empty sets = %v, want 0", s)
	}
}

// A new component named after an existing one plus a modifier ("NewButton"
// for "Button") must reach the reuse threshold even when the existing
// component's props are inherited and invisible to the indexer.
func TestRetrieveContainmentReachesReuseThreshold(t *testing.T) {
	idx := Index{Components: []Component{
		{Name: "Button", Path: "src/components/ui/button.tsx", Props: []string{"asChild", "className", "size", "variant"}},
		{Name: "OPASampleInputsButton", Path: "src/components/opa/sample.tsx"},
	}}
	got := TopK(idx, "NewButton", []string{"label", "onClick"}, 5)
	if len(got) == 0 || got[0].Name != "Button" || got[0].Score < 0.5 {
		t.Fatalf("want Button first with score >= 0.5, got %+v", got)
	}
	if got[1].Score >= 0.5 {
		t.Fatalf("a longer name sharing one word must stay below the threshold, got %+v", got[1])
	}
}
