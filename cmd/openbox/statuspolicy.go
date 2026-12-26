package main

import (
	"bytes"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// policyReachWindow is how far back status looks for a tool's last delivery to the control plane. Older
// than that, nothing is known: a tool idle for a while is not called unreachable.
const policyReachWindow = 10 * time.Minute

// policyUnreachableSummary is said wherever the app shows the reason. The engine fails closed while the
// organization's policy cannot be reached (hookflow.ResolveFailurePolicy), so it is a denial, never a fall
// back to personal rules.
const policyUnreachableSummary = "Organization policy unreachable — actions that need an organization decision are denied"

// policyUnreachableTools are the tools whose most recent delivery to the control plane, within
// policyReachWindow, failed for want of reaching it (network, timeout, 5xx). A later accepted delivery
// clears it. It reads only what the hooks already traced: no request is made here.
func policyUnreachableTools(db *readindex.DB, now time.Time) ([]string, error) {
	since := now.Add(-policyReachWindow)
	needle := []byte(`"` + trace.StageDeliverResult + `"`)
	recs, _, err := traceRecords(db, readindex.TraceScan{Since: since},
		func(line []byte) bool { return bytes.Contains(line, needle) },
		func(r trace.Record) bool {
			return r.Stage == trace.StageDeliverResult && r.Provider != "" && !r.TS.Before(since)
		})
	if err != nil {
		return nil, err
	}
	latest := map[string]trace.Record{}
	for _, r := range recs {
		if cur, ok := latest[r.Provider]; !ok || r.TS.After(cur.TS) {
			latest[r.Provider] = r
		}
	}
	var out []string
	for tool, r := range latest {
		if r.Outcome == "error" && unreachableClass(r.ErrClass) {
			out = append(out, tool)
		}
	}
	sort.Strings(out)
	return out, nil
}

// unreachableClass: the failure classes (client.FailureClass) that mean the control plane did not answer,
// as opposed to answering with a refusal.
func unreachableClass(class string) bool {
	switch class {
	case "network", "timeout", "5xx":
		return true
	}
	return false
}
