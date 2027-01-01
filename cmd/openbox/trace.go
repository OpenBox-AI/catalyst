// Command openbox trace prints the local, full-fidelity process trace
// (internal/trace) for one session or run, or reconciles it against core's
// own agent logs (tracecore.go). It never mutates the trace: rotation and
// pruning stay the exclusive job of the daemons' own Sweep tickers.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// traceExitClean/traceExitFindings/traceExitError are the exit codes
// `--against-core` (tracecore.go) reports: 0 nothing to flag, 1 flagged
// something, 2 the reconciliation itself could not run (bad args, network,
// unreadable trace). The plain timeline/--list forms only ever use
// traceExitClean/exitError (usage mistakes), never traceExitFindings -- a
// timeline has nothing to "flag" on its own.
const (
	traceExitClean    = exitOK
	traceExitFindings = 1
	traceExitError    = 2
)

// traceNow is the clock trace reads; a seam for tests.
var traceNow = time.Now

// readTrace is trace.Read answered by the store: the records at or after
// since (zero: all) of session or run id (empty: all) that match keeps, in
// trace.Read's order, and how many lines did not decode as a record.
func readTrace(db *readindex.DB, since time.Time, id string, match func(trace.Record) bool) ([]trace.Record, int, error) {
	lines, err := db.TraceLines("", since, id)
	if err != nil {
		return nil, 0, err
	}
	recs, skipped := matchingRecords(lines, match)
	return recs, skipped, nil
}

// matchingRecords decodes lines and keeps the records match does, and counts
// those that are no record.
func matchingRecords(lines [][]byte, match func(trace.Record) bool) ([]trace.Record, int) {
	var recs []trace.Record
	skipped := 0
	for _, line := range lines {
		var r trace.Record
		if json.Unmarshal(line, &r) != nil {
			skipped++
			continue
		}
		if match == nil || match(r) {
			recs = append(recs, r)
		}
	}
	return recs, skipped
}

func (a *app) runTrace(args []string) int {
	fs := a.newFlagSet("openbox trace")
	var (
		dirFlag     string
		jsonOut     bool
		since       string
		bodies      bool
		lmsOnly     bool
		list        bool
		againstCore bool
		agentID     string
		backendFlag string
		apiKeyFile  string
	)
	fs.StringVar(&dirFlag, "dir", "", "trace directory (default: $OPENBOX_TRACE_DIR, else <config dir>/trace)")
	fs.BoolVar(&jsonOut, "json", false, "print each record as one JSON line instead of a formatted line")
	fs.StringVar(&since, "since", "", "only records newer than this far back (e.g. 24h)")
	fs.BoolVar(&bodies, "bodies", false, "include each record's detail (bodies), elided by default")
	fs.BoolVar(&lmsOnly, "lms", false, "only Apple-helper processing and local gate decisions")
	fs.BoolVar(&list, "list", false, "list sessions seen in the trace, instead of one session/run's timeline")
	fs.BoolVar(&againstCore, "against-core", false, "reconcile the local trace against core's agent logs")
	fs.StringVar(&agentID, "agent", "", "agent id to query core for (required with --against-core)")
	fs.StringVar(&backendFlag, "backend", "", "OpenBox base URL (default: devconfig's resolver, else "+devconfig.DefaultBackendURL+")")
	fs.StringVar(&apiKeyFile, "api-key-file", "", "file holding the core API key (else $OPENBOX_API_KEY)")
	source := fs.String("source", "", "only records from one source: hook, model, inference or other")
	getPage := pageFlags(fs)
	readMode := noIngestFlag(fs)
	fs.Usage = func() {
		fmt.Fprint(a.stderr, `usage:
  openbox trace <session-or-run-id> [--dir D] [--json] [--since 24h] [--lms] [--bodies]
                [--source hook|model|inference|other] [--page N] [--as-of T] [--no-ingest]
  openbox trace --list [--dir D] [--since 24h] [--json]
  openbox trace <session-or-run-id> --against-core --agent <id> [--dir D]
                [--backend URL] [--api-key-file F]
`)
	}
	if code, ok := parseFlags(fs, reorderFlagsFirst(fs, args)); !ok {
		return code
	}

	dir := dirFlag
	if dir == "" {
		dir = resolveTraceDir(a.getenv)
	}

	var sinceCut time.Time
	if since != "" {
		d, err := time.ParseDuration(since)
		if err != nil {
			return a.errorf("invalid --since %q: %v", since, err)
		}
		sinceCut = traceNow().Add(-d)
	}

	// The store answers for the trace directory it ingests. A --dir naming
	// any other directory (a copy from another machine, say) is read as the
	// files it holds: the store has never seen it, so db stays nil.
	var db *readindex.DB
	var indexState readindex.ReadState
	if dir == resolveTraceDir(os.Getenv) {
		var err error
		if db, indexState, err = openHomeIndex(traceNow(), readMode()); err != nil {
			if againstCore {
				return a.traceCoreErrorf("reading local trace: %v", err)
			}
			return a.errorf("%v", err)
		}
		defer db.Close()
	}

	if list {
		return a.traceList(dir, sinceCut, jsonOut, lmsOnly, db)
	}

	rest := fs.Args()
	if len(rest) < 1 {
		fs.Usage()
		return exitError
	}
	target := rest[0]

	if againstCore {
		if agentID == "" {
			return a.errorf("--against-core requires --agent <id>")
		}
		return a.traceAgainstCore(dir, db, target, agentID, backendFlag, apiKeyFile)
	}

	switch *source {
	case "", readindex.SourceHook, readindex.SourceModel, readindex.SourceInference, readindex.SourceOther:
	default:
		a.errorf("--source must be one of hook, model, inference, other")
		return exitUsage
	}
	req, err := getPage(traceNow())
	if err != nil {
		a.errorf("%v", err)
		return exitUsage
	}
	return a.traceTimeline(dir, target, sinceCut, jsonOut, bodies, lmsOnly, db, indexState, req, *source)
}

// reorderFlagsFirst moves every recognized flag (and, for a non-bool flag,
// the value token immediately after it) ahead of everything else, so
// `openbox trace <target> --dir D` parses the same as
// `openbox trace --dir D <target>`. Go's flag package stops scanning at the
// first non-flag token, which would otherwise make the positional
// session-or-run-id argument (documented first in the usage) swallow
// every flag that follows it into fs.Args() unparsed. A token this scan does
// not recognize as a defined flag is left as positional -- including a
// bare "--", which flag.Parse itself still treats as the args terminator.
func reorderFlagsFirst(fs *flag.FlagSet, args []string) []string {
	isBool := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if bv, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && bv.IsBoolFlag() {
			isBool[f.Name] = true
		}
	})

	var flags, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || !strings.HasPrefix(a, "-") {
			positional = append(positional, a)
			continue
		}
		name := strings.TrimLeft(a, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq] // "--flag=value" is self-contained; nothing more to consume.
		} else if !isBool[name] && i+1 < len(args) {
			flags = append(flags, a, args[i+1])
			i++
			continue
		}
		flags = append(flags, a)
	}
	return append(flags, positional...)
}

// traceTimeline prints one page of the records matching target (by session
// or run id), newest first: the exact reverse of trace.Read's order. In JSON
// the page's records are followed by one {"page": ...} document, always, so
// an empty page is that document alone.
func (a *app) traceTimeline(dir, target string, since time.Time, jsonOut, bodies, lmsOnly bool, db *readindex.DB, indexState readindex.ReadState, req pageReq, source string) int {
	q := readindex.TraceQuery{ID: target, Source: source, LMSOnly: lmsOnly, Since: since, AsOf: req.AsOf}
	recs, total, err := a.traceRecordsPage(dir, db, q, req)
	missing := os.IsNotExist(err)
	if err != nil && !missing {
		return a.errorf("reading trace: %v", err)
	}
	info := newPageInfo(total, req)
	for _, r := range recs {
		printTraceRecord(a.stdout, r, jsonOut, bodies)
	}
	if jsonOut {
		if err := indexedDocument(a.stdout, map[string]any{"page": info}, indexState); err != nil {
			return a.errorf("%v", err)
		}
		return exitOK
	}
	switch {
	case missing:
		fmt.Fprintf(a.stdout, "no trace directory at %s\n", dir)
		return exitOK
	case total == 0:
		fmt.Fprintf(a.stdout, "no trace records match %q under %s\n", target, dir)
		return exitOK
	}
	fmt.Fprintf(a.stdout, "Page %d of %d (%d records)\n", info.Number, info.Pages, info.Total)
	if info.Number < info.Pages {
		next := fmt.Sprintf("openbox trace %s --page %d --as-of %s", target, info.Number+1, info.AsOf.Format(time.RFC3339))
		if source != "" {
			next += " --source " + source
		}
		fmt.Fprintf(a.stdout, "next page: %s\n", next)
	}
	return exitOK
}

// traceRecordsPage returns page req of the records q selects and how many it
// selects in all: from the store, or, for a directory the store does not
// ingest (db is nil), from its files, sorted and sliced the same way.
func (a *app) traceRecordsPage(dir string, db *readindex.DB, q readindex.TraceQuery, req pageReq) ([]trace.Record, int, error) {
	if db != nil {
		lines, total, err := db.TracePage(dir, q, req.offset(), pageSize)
		if err != nil {
			return nil, 0, err
		}
		recs := make([]trace.Record, 0, len(lines))
		for _, line := range lines {
			var r trace.Record
			if json.Unmarshal(line, &r) == nil {
				recs = append(recs, r)
			}
		}
		return recs, total, nil
	}
	all, skipped, err := trace.Read(dir, func(r trace.Record) bool {
		switch {
		case q.LMSOnly && !lmstrace.IsRecord(r),
			r.SessionID != q.ID && r.RunID != q.ID,
			!q.Since.IsZero() && r.TS.Before(q.Since),
			r.TS.After(q.AsOf),
			q.Source != "" && readindex.TraceSource(r.Stage, r.Lane, r.Proc) != q.Source:
			return false
		}
		return true
	})
	if err != nil {
		return nil, 0, err
	}
	if skipped > 0 {
		fmt.Fprintf(a.stderr, "warning: skipped %d corrupt trace line(s)\n", skipped)
	}
	slices.Reverse(all)
	page, info := pageOf(all, req)
	return page, info.Total, nil
}

// traceList summarizes every session_id seen in the trace: first/last
// timestamp and record count, sorted by session id. The store's rows are read
// without their bodies: every field the summary needs is a short one.
func (a *app) traceList(dir string, since time.Time, jsonOut, lmsOnly bool, db *readindex.DB) int {
	match := func(r trace.Record) bool {
		if lmsOnly && !lmstrace.IsRecord(r) {
			return false
		}
		if r.SessionID == "" {
			return false
		}
		if !since.IsZero() && r.TS.Before(since) {
			return false
		}
		return true
	}
	var recs []trace.Record
	var skipped int
	var err error
	if db != nil {
		recs, skipped, err = traceRecords(db, readindex.TraceScan{Since: since, Headers: true}, nil, match)
	} else {
		recs, skipped, err = trace.Read(dir, match)
	}
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(a.stdout, "no trace directory at %s\n", dir)
			return exitOK
		}
		return a.errorf("reading trace: %v", err)
	}
	if skipped > 0 {
		fmt.Fprintf(a.stderr, "warning: skipped %d corrupt trace line(s)\n", skipped)
	}

	type summary struct {
		first, last time.Time
		count       int
	}
	byID := map[string]*summary{}
	for _, r := range recs {
		s, ok := byID[r.SessionID]
		if !ok {
			s = &summary{first: r.TS, last: r.TS}
			byID[r.SessionID] = s
		}
		if r.TS.Before(s.first) {
			s.first = r.TS
		}
		if r.TS.After(s.last) {
			s.last = r.TS
		}
		s.count++
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	for _, id := range ids {
		s := byID[id]
		if jsonOut {
			if err := machine.Document(a.stdout, struct {
				SessionID string    `json:"session_id"`
				First     time.Time `json:"first"`
				Last      time.Time `json:"last"`
				Count     int       `json:"count"`
			}{id, s.first, s.last, s.count}); err != nil {
				return a.errorf("print session list: %v", err)
			}
			continue
		}
		fmt.Fprintf(a.stdout, "%s  first=%s  last=%s  count=%d\n",
			id, s.first.Format(time.RFC3339), s.last.Format(time.RFC3339), s.count)
	}
	if len(ids) == 0 {
		// A machine reader expects only JSON lines on stdout.
		w := a.stdout
		if jsonOut {
			w = a.stderr
		}
		fmt.Fprintf(w, "no sessions found under %s\n", dir)
	}
	return exitOK
}

// printTraceRecord writes one record either as a single JSON line or as a
// compact formatted line; Detail (bodies) is elided from both forms unless
// bodies is set.
func printTraceRecord(w io.Writer, r trace.Record, jsonOut, bodies bool) {
	// A per-call evaluation's detail is ids, methods and results, never a
	// body: it is what the record is for, so it is always shown.
	if !bodies && r.Stage != trace.StagePerCall {
		r.Detail = nil
	}
	if jsonOut {
		line, err := machine.DocumentLine(r)
		if err != nil {
			line, _ = machine.DocumentLine(map[string]string{"marshal_error": err.Error()})
		}
		_, _ = w.Write(line)
		return
	}
	if strings.HasPrefix(r.Stage, "lms.") {
		// Routine transport/token bookkeeping stays available in JSON and the
		// detailed view; the human timeline focuses on useful processing steps.
		if !bodies && (r.Stage == "lms.tokens" || r.Stage == "lms.request" ||
			(r.Stage == "lms.client" && r.Outcome == "start") || (r.Stage == "lms.queue" && r.Outcome == "queued")) {
			return
		}
		request := r.RequestID
		if len(request) > 8 {
			request = request[:8]
		}
		fmt.Fprintf(w, "%s %-23s %-14s req=%-8s %s", r.TS.Format("15:04:05.000Z07:00"), r.Stage, r.Outcome, request, r.Summary)
		if r.DurMS > 0 {
			fmt.Fprintf(w, " (%.1f ms)", r.DurMS)
		}
		if bodies && len(r.Detail) > 0 {
			b, _ := json.Marshal(r.Detail)
			fmt.Fprintf(w, "\n  %s", b)
		}
		fmt.Fprintln(w)
		return
	}

	var line strings.Builder
	fmt.Fprintf(&line, "%s %-7d %-16s %-20s %-9s",
		r.TS.Format(time.RFC3339Nano), r.PID, r.Proc, r.Stage, hookflow.OrDash(r.Outcome))
	for _, id := range []struct {
		label, value string
	}{
		{"session", r.SessionID},
		{"run", r.RunID},
		{"activity", r.ActivityID},
		{"event", r.EventID},
	} {
		if id.value != "" {
			fmt.Fprintf(&line, " %s=%s", id.label, id.value)
		}
	}
	if r.ErrClass != "" || r.Err != "" {
		fmt.Fprintf(&line, " err=%s:%s", r.ErrClass, r.Err)
	}
	if r.DurMS > 0 {
		fmt.Fprintf(&line, " dur_ms=%.1f", r.DurMS)
	}
	if r.Attempt > 0 {
		fmt.Fprintf(&line, " attempt=%d", r.Attempt)
	}
	if bodies && len(r.Detail) > 0 {
		b, _ := json.Marshal(r.Detail)
		fmt.Fprintf(&line, " detail=%s", string(b))
	}
	fmt.Fprintln(w, line.String())
}
