package readindex

import (
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Sources names the files the store ingests. An empty path skips that source.
type Sources struct {
	FindingsDir string
	AuditDir    string // local security review only, never a transfer journal
	// EnforcementPath and AdvisoryPath are the configured sink paths; their
	// dated segments beside them are ingested with them (segments.go).
	EnforcementPath string
	AdvisoryPath    string
	TraceDir        string
	AlignmentDir    string
	// SessionDirs maps a tool to its session state directory.
	SessionDirs map[string]string
	// TraceLMS reports whether a trace record belongs to the inference model
	// (what `trace --lms` keeps). Nil marks none.
	TraceLMS func(trace.Record) bool
	// Rollup folds a day leaving the retention window into rule rollups. Nil
	// keeps every raw findings and enforcement row.
	Rollup RollupFunc
	// RetentionDays is the machine's local retention window
	// (devconfig.RetentionDays): content rows are kept for today and the
	// RetentionDays-1 UTC days before it (devconfig.RetentionStartDay), and
	// advisories and rollups for devconfig.AggregateRetentionDaysFor of it.
	// Outside devconfig's accepted range it reads as
	// devconfig.DefaultRetentionDays.
	RetentionDays int
	// Heartbeat is set by a continuous ingester (the daemon's tick, `index
	// refresh`): its passes write the heartbeat readers skip ingesting on. A
	// read verb's own ingest leaves it alone, so the next read on a machine
	// with no daemon ingests again.
	Heartbeat bool
}

func (s Sources) retentionDays() int {
	if !devconfig.ValidRetentionDays(s.RetentionDays) {
		return devconfig.DefaultRetentionDays
	}
	return s.RetentionDays
}

// alignmentWindow is the alignment history window the index keeps.
func (s Sources) alignmentWindow() time.Duration {
	return time.Duration(s.retentionDays()) * 24 * time.Hour
}
