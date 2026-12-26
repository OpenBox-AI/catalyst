package muse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestExternalConversations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const id = "00e38b31-938b-424e-a989-0258fc4af922"
	ids := map[string]string{id: home}
	dir := filepath.Dir(sessionLogRoot())
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tui-history.jsonl")
	if got := ExternalConversations(ids); len(got) != 0 {
		t.Fatal(got)
	}
	raw, err := json.Marshal(map[string]string{"project": home, "session": id})
	if err != nil {
		t.Fatal(err)
	}
	marker := string(raw)
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"typed", "\"one turn\"\n" + marker + "\n", true},
		{"different words", "\"different\\ntext\"\r\n" + marker + "\r\n", true},
		{"no input", marker + "\n", false},
		{"truncated", "\"turn\"\n" + marker, false},
		{"embedded marker", strconv.Quote(marker) + "\n", false},
		{"invalid input", "\"bad\n" + marker + "\n", false},
		{"wrong project", "\"turn\"\n" + strings.Replace(marker, "project\":\"", "project\":\"/other", 1) + "\n", false},
		{"oversized pair skipped then valid input", strconv.Quote(strings.Repeat("x", 300<<10)) + "\n" + marker + "\n\"turn\"\n" + marker + "\n", true},
		{"unlisted", "\"turn\"\n" + strings.Replace(marker, id, "00e38b31-938b-424e-a989-0258fc4af923", 1) + "\n", false},
		{"new schema", "\"turn\"\n" + strings.Replace(marker, "{", "{\"other\":1,", 1) + "\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			got := ExternalConversations(ids)
			if got[id] != tc.want || len(got) > 1 || (!tc.want && len(got) > 0) {
				t.Fatal(got)
			}
		})
	}
}
