package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func readTraceForTest(t *testing.T) []trace.Record {
	t.Helper()
	var out []trace.Record
	files, _ := filepath.Glob(filepath.Join(os.Getenv(trace.EnvDir), "*"))
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range bytes.Split(raw, []byte("\n")) {
			var r trace.Record
			if json.Unmarshal(line, &r) == nil && r.Stage != "" {
				out = append(out, r)
			}
		}
	}
	return out
}
