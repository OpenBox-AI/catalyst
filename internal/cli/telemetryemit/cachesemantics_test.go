package telemetryemit

import "testing"

// The reader of a tool's usage numbers says how they count cache tokens:
// Muse and Codex count cached tokens inside input ("subset"), Anthropic-style
// usage counts them apart ("separate"). FinOps prices from that declaration.
func TestMuseUsageDeclaresItsCacheAccounting(t *testing.T) {
	events, out := museMapper().EventsFor(museModelCall(nil))
	if out != Emitted || len(events) != 2 {
		t.Fatalf("outcome %v, %d events", out, len(events))
	}
	if got := events[1].UsageCacheSemantics; got != "subset" {
		t.Fatalf("Muse usage cache accounting %q, want subset", got)
	}
	if got := events[0].UsageCacheSemantics; got != "" {
		t.Fatalf("the opening half, which has no usage, declares %q", got)
	}
}

func TestFieldMapCacheAccounting(t *testing.T) {
	for name, c := range map[string]struct {
		fm   FieldMap
		want string
	}{
		"muse":    {MuseFieldMap, "subset"},
		"default": {FieldMap{}, "separate"},
	} {
		if got := c.fm.cacheSemantics(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
