package constraints

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// A whole-file write changes only the lines that differ from the disk.
func TestWriteChangesOnlyWhatDiffers(t *testing.T) {
	many := strings.Repeat("same\n", 800)
	for _, c := range []struct {
		name, disk, body string
		removed, added   []string
	}{
		{"append", "def a():\n    assert x\n", "def a():\n    assert x\n\ndef b():\n    pass\n", nil, []string{"", "def b():", "    pass"}},
		{"replace one line", "a\nb\nc\n", "a\nB\nc\n", []string{"b"}, []string{"B"}},
		{"nothing", "a\n", "a\n", nil, nil},
		{"new file", "", "a\n", nil, []string{"a"}},
		{"too large to align", "old\n" + many + "end\n", "new\n" + many + "last\n", []string{"old", "end"}, []string{"new", "last"}},
	} {
		input, _ := json.Marshal(map[string]string{"file_path": "/r/f.py", "content": c.body})
		got := Normalise("Write", input, "/r", func(string) ([]byte, error) { return []byte(c.disk), nil })
		if len(got) != 1 || got[0].Coverage != CoverageFull || len(lines(c.body)) != len(got[0].Added) {
			t.Fatalf("%s: %+v", c.name, got)
		}
		if removed, added := got[0].ChangedLines(); !slices.Equal(removed, c.removed) || !slices.Equal(added, c.added) {
			t.Errorf("%s: removed %q, added %q", c.name, removed, added)
		}
	}
}
