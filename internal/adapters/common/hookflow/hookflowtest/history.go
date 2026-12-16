// Package hookflowtest builds persisted state produced by the legacy local gate.
package hookflowtest

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// PreviousPreTool records a pre-upgrade call with its native identity. Tests
// use its persisted question, review or reservation with the current hook.
func PreviousPreTool(t *testing.T, scope constraints.Scope, contract hookflow.OutputContract, payload, thread, agent string) string {
	t.Helper()
	var ev struct {
		Cwd   string
		Tool  string          `json:"tool_name"`
		Input json.RawMessage `json:"tool_input"`
		ID    string          `json:"tool_use_id"`
	}
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		t.Fatal(err)
	}
	if thread == "" {
		thread = scope.SessionID
	}
	ctx := hookflow.WithProviderToolIdentity(t.Context(), thread, agent)
	logger := log.New(io.Discard, "", 0)
	var output bytes.Buffer
	gate := hookflow.LocalGate(ctx, &output, logger, contract, scope, ev.Cwd, ev.Tool, ev.Input, ev.ID)
	if gate.Handled {
		return output.String()
	}
	pc := hookflow.PerCallGate(ctx, &output, logger, hookflow.PerCallInput{Contract: contract, Scope: scope, Cwd: ev.Cwd, Tool: ev.Tool, Input: ev.Input, ToolUseID: ev.ID, AlignmentPolicy: gate.AlignmentPolicy, AlignmentNote: gate.Notification, GoalWarned: gate.GoalWarned, Reservation: gate})
	if pc.Handled {
		gate.SettleBeforeDispatch(logger, pc)
		return output.String()
	}
	note := hookflow.JoinNotes(gate.Notification, pc.Notification)
	response := hookflow.ApplyResult{WriteState: "complete"}
	gate.SettleResponse(logger, response, note)
	pc.SettleResponse(logger, response, note)
	return note
}
