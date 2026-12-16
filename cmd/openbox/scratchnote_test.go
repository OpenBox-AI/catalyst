package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// scratchNotePrefix starts the note storage cleanup gives a session at
// SessionStart (storage.StartText), naming its scratch folder.
const scratchNotePrefix = "OpenBox: keep scratch files for this session"

// requireOnlyScratchNote fails unless a SessionStart hook's stdout is empty
// or exactly the scratch-folder note: an ungated SessionStart carries no
// decision and nothing else.
func requireOnlyScratchNote(t *testing.T, label, stdout string) {
	t.Helper()
	if stdout == "" {
		return
	}
	var out struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil ||
		out.HookSpecificOutput.HookEventName != "SessionStart" ||
		!strings.HasPrefix(out.HookSpecificOutput.AdditionalContext, scratchNotePrefix) ||
		strings.Contains(stdout, "decision") {
		t.Fatalf("%s: SessionStart stdout must be empty or only the scratch-folder note, got %q", label, stdout)
	}
}
