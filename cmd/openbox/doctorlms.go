package main

import (
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func (a *app) reportLMS() {
	statuses := a.providers(true)
	if len(statuses) == 0 {
		a.rowSeverity("info")
		a.row("inference providers", "none installed")
	}
	for _, p := range statuses {
		a.row("inference provider", "%s", describeProvider(p))
	}
}

// reportJevGPU says why the local scorer is slower than usual. A suspended
// GPU changes no decision, because the CPU scores instead.
func (a *app) reportJevGPU(until time.Time, disagreed bool) {
	if until.IsZero() {
		return
	}
	reason := "the GPU stopped answering"
	if disagreed {
		reason = "the GPU gave different answers from the CPU"
	}
	a.rowSeverity("info")
	a.row("local scorer", "using the CPU: %s; next GPU attempt after %s", reason, until.Local().Format("2006-01-02 15:04"))
	if disagreed {
		a.row("", "a graphics driver update may fix this")
	}
}

func (a *app) reportLocalScorer() { a.reportJevGPU(lms.JevGPUSuspended()) }

func onOff(on bool) string {
	return map[bool]string{true: "on", false: "off"}[on]
}
