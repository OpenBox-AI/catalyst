//go:build !darwin && !linux && !windows

package hookflow

import (
	"encoding/json"
	"io"
	"log"
)

// There is no resource lane on this platform (docs/architecture.md):
// every hook goes on as if it were not installed.

type ResourceEvent struct {
	Agent      string
	Session    string
	Cwd        string
	Tool       string
	Input      json.RawMessage
	Background bool
	Reason     string
	Output     string
}

type ResourceNotes struct{ Text string }

func ResourceGate(*log.Logger, ResourceEvent) string { return "" }

func ResourceRenew(*log.Logger, ResourceEvent) bool { return false }

func ResourceNote(*log.Logger, ResourceEvent) ResourceNotes { return ResourceNotes{} }

func ResourceTurnEnd(*log.Logger, ResourceEvent) *CleanupAsk { return nil }

func RunLimitSessionStart(*log.Logger, string, string) {}

func ResourceEnd(*log.Logger, ResourceEvent) {}

func WithResourceNote(stdout io.Writer, _ string, _ ResourceNotes, _ int) (io.Writer, func()) {
	return stdout, func() {}
}
