package constraints

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestFlaggedWindowMembers(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want []string
	}{
		{`{"tool_use_id":"legacy"}`, []string{"legacy"}},
		{`{"tool_use_ids":["first","last"]}`, []string{"first", "last"}},
	} {
		var got FlaggedChange
		if err := json.Unmarshal([]byte(c.raw), &got); err != nil || !slices.Equal(got.ToolUseIDs, c.want) {
			t.Fatalf("flag %s: %+v %v", c.raw, got, err)
		}
	}
}
