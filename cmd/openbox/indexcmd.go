package main

import (
	"fmt"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// indexNow is the clock `openbox index` stamps its heartbeat with.
var indexNow = time.Now

// indexRefreshView is `openbox index refresh --json`.
type indexRefreshView struct {
	// Ran is false when another process held the ingest lock throughout:
	// the index is then as that process left it.
	Ran         bool       `json:"ran"`
	TookMS      int64      `json:"took_ms"`
	HeartbeatAt *time.Time `json:"heartbeat_at,omitempty"`
	// RetiredJournals is how many fully ingested journals the refresh
	// deleted.
	RetiredJournals int `json:"retired_journals"`
}

// runIndex is `openbox index refresh --json`: one ingest that writes the
// heartbeat, then the deletion of the journals it has fully ingested and the
// desktop's documents, as the daemon's tick runs them, for machines with no
// daemon (Windows, no lane enabled) and for the desktop when a read reports
// the index stale. A source it cannot read is reported on stderr; only the
// store itself failing fails the command.
func (a *app) runIndex(args []string) int {
	const usage = "usage: openbox index refresh --json"
	if len(args) == 0 || args[0] != "refresh" {
		return a.errorf(usage)
	}
	fs := a.newFlagSet("openbox index refresh")
	asJSON := fs.Bool("json", false, "print the result as JSON (required)")
	if _, ok := parseFlags(fs, args[1:]); !ok || fs.NArg() > 0 || !*asJSON {
		return a.errorf(usage)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	src := indexSources(home)
	src.Heartbeat = true
	start, now := time.Now(), indexNow()
	// The ingest also deletes the journals it has fully ingested, at most
	// once a minute (readindex.OpenForRead).
	db, _, st, err := readindex.OpenForRead(home, src, now, readindex.ForceIngest)
	if db != nil {
		defer db.Close()
	}
	if db == nil || readindex.StoreFailed(err) {
		return a.errorf("index refresh: %v", err)
	}
	if err != nil {
		// Sources the pass could not read; what it read stands.
		fmt.Fprintf(a.stderr, "openbox: index refresh: %v\n", err)
	}
	v := indexRefreshView{Ran: st.Ingested, RetiredJournals: st.Retired}
	if st.Ingested && readindex.PassComplete(err) {
		if _, err := rebuildDocCache(db, home, now); err != nil {
			fmt.Fprintf(a.stderr, "openbox: index refresh: desktop documents: %v\n", err)
		}
	}
	v.TookMS = time.Since(start).Milliseconds()
	if !st.AsOf.IsZero() {
		at := st.AsOf.UTC()
		v.HeartbeatAt = &at
	}
	return a.printDocument(v)
}
