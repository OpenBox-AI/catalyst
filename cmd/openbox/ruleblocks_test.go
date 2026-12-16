package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// One enforcement line over the line limit is left out of the store; the
// newer lines after it are still read as rule blocks.
func TestRuleBlocksSkipAnOversizedLine(t *testing.T) {
	home := todayHome(t)
	path := filepath.Join(t.TempDir(), "enforcements.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, path)
	at := func(h int) string {
		return todayNow.Add(time.Duration(h-12) * time.Hour).UTC().Format(time.RFC3339Nano)
	}
	line := func(h int, policy string) string {
		return fmt.Sprintf(`{"ts":%q,"verdict":"BLOCK","session_id":"s","policy_id":%q}`, at(h), policy)
	}
	huge := fmt.Sprintf(`{"ts":%q,"verdict":"BLOCK","policy_id":"huge","detail":"%s"}`, at(9), strings.Repeat("x", 1<<20+10))
	body := line(8, "p1") + "\n" + huge + "\n" + line(10, "p2") + "\n" + line(11, "p3") + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	blocks, err := readRuleBlocks(home, time.Time{}, testStore(t, home, todayNow))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, b := range blocks {
		got = append(got, b.Rule)
	}
	if strings.Join(got, "|") != "p1|p2|p3" {
		t.Fatalf("rule blocks = %q, want p1, p2 and p3", got)
	}
}
