package timeline

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// SnapshotRef names the snapshot taken before a tool call: its id (what
// `openbox restore` takes) and how many files it holds.
type SnapshotRef struct {
	ID    string `json:"id"`
	Files int    `json:"files"`
}

var snapshotID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// snapshotDetail is the content-free structural facts of a snapshot.taken
// record, and the key of the tool call it names.
func snapshotDetail(r trace.Record) (judgementKey, SnapshotRef, bool) {
	none := SnapshotRef{}
	if r.Stage != trace.StageSnapshot {
		return judgementKey{}, none, false
	}
	var d struct {
		ID        string `json:"id"`
		Files     int    `json:"files"`
		ToolUseID string `json:"tool_use_id"`
	}
	raw, err := json.Marshal(r.Detail)
	if err != nil || json.Unmarshal(raw, &d) != nil {
		return judgementKey{}, none, false
	}
	if d.ToolUseID == "" || len(d.ToolUseID) > 512 || strings.IndexFunc(d.ToolUseID, unsafeRune) >= 0 {
		return judgementKey{}, none, false
	}
	return judgementKey{r.Provider, d.ToolUseID}, SnapshotRef{ID: d.ID, Files: d.Files}, true
}

// readSnapshot reads one snapshot.taken record that succeeded: content-free
// structural facts only.
func readSnapshot(r trace.Record) (judgementKey, SnapshotRef, bool) {
	if r.Outcome != "ok" {
		return judgementKey{}, SnapshotRef{}, false
	}
	key, d, ok := snapshotDetail(r)
	if !ok || !snapshotID.MatchString(d.ID) {
		return judgementKey{}, SnapshotRef{}, false
	}
	if d.Files < 0 {
		d.Files = 0
	}
	return key, SnapshotRef{ID: d.ID, Files: d.Files}, true
}

// readSnapshotMiss reads a snapshot.taken record that skipped or failed, for
// the tool call it names. The gate writes the call's id on a record only when
// it knows it; a record without one names no call and is not read.
func readSnapshotMiss(r trace.Record) (judgementKey, bool) {
	if r.Outcome != "skipped" && r.Outcome != "failed" {
		return judgementKey{}, false
	}
	key, _, ok := snapshotDetail(r)
	return key, ok
}

// maxSnapshotsPerCall bounds the snapshots one call keeps on the timeline.
const maxSnapshotsPerCall = 8

// addSnapshot keeps the snapshots a tool call ran on the strength of, in the
// order they were taken: a call that saved several work trees keeps every id.
func (b *Builder) addSnapshot(r trace.Record) error {
	key, ref, ok := readSnapshot(r)
	if !ok {
		if miss, isMiss := readSnapshotMiss(r); isMiss {
			b.bytes += 64 + len(miss.call)
			if b.bytes > maxProjectionBytes {
				return &Error{Code: "query_budget_exceeded"}
			}
			if b.snapshotMisses == nil {
				b.snapshotMisses = map[judgementKey]bool{}
			}
			b.snapshotMisses[miss] = true
		}
		return nil
	}
	b.bytes += 128 + len(key.call)
	if b.bytes > maxProjectionBytes {
		return &Error{Code: "query_budget_exceeded"}
	}
	if b.snapshots == nil {
		b.snapshots = map[judgementKey][]SnapshotRef{}
	}
	for _, have := range b.snapshots[key] {
		if have.ID == ref.ID {
			return nil
		}
	}
	if len(b.snapshots[key]) < maxSnapshotsPerCall {
		b.snapshots[key] = append(b.snapshots[key], ref)
	}
	return nil
}

// snapshotOf is the snapshots of the tool call an activity's rows name, the
// first taken first.
func (b *Builder) snapshotOf(rows []*compactEvidence) []SnapshotRef {
	if len(b.snapshots) == 0 {
		return nil
	}
	for _, row := range rows {
		r := row.record
		if r.Activity == nil || r.Activity.Kind != "tool" || r.Correlation == nil || r.Correlation.ToolCallID == "" {
			continue
		}
		if refs, ok := b.snapshots[judgementKey{r.Provider, r.Correlation.ToolCallID}]; ok {
			return refs
		}
	}
	return nil
}

// snapshotMissed reports a tool call that a snapshot was skipped or failed
// for, besides the ones it saved: it ran with some of its work not saved.
func (b *Builder) snapshotMissed(rows []*compactEvidence) bool {
	if len(b.snapshotMisses) == 0 {
		return false
	}
	for _, row := range rows {
		r := row.record
		if r.Activity == nil || r.Activity.Kind != "tool" || r.Correlation == nil || r.Correlation.ToolCallID == "" {
			continue
		}
		if b.snapshotMisses[judgementKey{r.Provider, r.Correlation.ToolCallID}] {
			return true
		}
	}
	return false
}

// snapshotStatus is the mark a call that ran on a snapshot gets, unless
// something that needs a look is already on it.
func snapshotStatus(status string) string {
	switch status {
	case "", "ok", notChecked, "warning":
		return "snapshotted"
	}
	return status
}
