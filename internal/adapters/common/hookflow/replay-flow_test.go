//go:build proofbench

package hookflow

import (
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"testing"
)

func TestSyntheticBindingRejectsUnconfirmedResponses(t *testing.T) {
	task := ReplayTask{setup: ReplayTaskSetup{SyntheticMask: func(string) uint8 { t.Fatal("inspected an unconfirmed result"); return 0 }}}
	pending := constraints.PendingAction{Actor: constraints.ActorMain, Types: []constraints.ActionType{constraints.ActionReadSecret}}
	for _, body := range []string{`{}`, `{"stdout":""}`, `{"stdout":"fixture","exit_code":1}`, `{"stdout":"fixture","stderr":"failed"}`, `{"stdout":"fixture","stdout":"other"}`, `{"stdout":"fixture","truncated":true}`} {
		task.bindResult(pending, []byte(body))
	}
	pending.Actor = ""
	task.bindResult(pending, []byte(`{"stdout":"fixture"}`))
}
