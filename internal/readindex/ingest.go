package readindex

import (
	"context"
	"errors"
	"os"
	"strconv"
	"time"
)

// openSource opens a source file for ingest; tests count the calls.
var openSource = os.Open

// Ingest brings the store up to date with src, then applies retention
// (retention.go). Only one process ingests at a time; when another holds the
// lock for 2 s, ran is false and the store is left as it is. One failing
// source does not stop the others, but days are folded into rollups only when
// every findings and enforcement file was read.
//
// Rows commit with their file's cursor, so a reader that does not ingest sees
// each file as it stood at some point (a trace file, read in chunks, may be
// seen up to a chunk), never rows past what the cursor records, and a pass
// killed mid-file leaves that file to be read again from its last commit; the
// readiness flags change only at the end of a pass. A pass whose findings and
// enforcement rows all committed writes, when src.Heartbeat is set, the
// heartbeat readers use to skip ingesting.
//
// A source the pass could not read is reported as *SourceErrors, apart from
// the store itself failing (StoreFailed); PassComplete says whether the pass
// still published readiness and the heartbeat.
func (d *DB) Ingest(src Sources, now time.Time) (ran bool, err error) {
	return d.ingest(context.Background(), src, now, true)
}

// IngestTransfer brings a private transfer snapshot up to date without pruning.
func (d *DB) IngestTransfer(src Sources, now time.Time) (bool, error) {
	return d.IngestTransferContext(context.Background(), src, now)
}

// IngestTransferContext lets an export finish the complete staged trace pass
// within its own deadline rather than using the interactive ingest budget.
func (d *DB) IngestTransferContext(ctx context.Context, src Sources, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	return d.ingest(ctx, src, now, false)
}

func (d *DB) ingest(ctx context.Context, src Sources, now time.Time, retain bool) (ran bool, err error) {
	d.timelineFresh.Store(false)
	release, ok, err := acquireIngest(d.dir, 2*time.Second)
	if err != nil || !ok {
		return false, err
	}
	defer release()
	sealed, err := d.sealedDays()
	if err != nil {
		return true, err
	}
	// Folding seals days from findings and enforcement rows, so a failure
	// there must not seal a day without its rows. Trace and session rows are
	// never folded; a file the trace reader would skip (a corrupt gzip) must
	// not hold the index back forever, so their errors are only reported.
	folded := errors.Join(
		d.ingestFindings(src.FindingsDir, sealed),
		d.ingestEnforcements(src.EnforcementPath, sealed),
	)
	alignmentErr := d.ingestAlignment(src.AlignmentDir, now, src.alignmentWindow())
	d.alignmentReady.Store(src.AlignmentDir != "" && alignmentErr == nil)
	var traceErr error
	if retain {
		traceErr = d.ingestTrace(src.TraceDir, src.TraceLMS)
	} else {
		deadline, _ := ctx.Deadline()
		traceErr = d.ingestTraceFilesUntil(src.TraceDir, src.TraceLMS, deadline, func(file lineFile, cur cursor, have bool) error {
			return d.ingestTraceFileContext(ctx, file, cur, have)
		})
	}
	other := errors.Join(
		traceErr,
		alignmentErr,
		d.ingestSessions(src.SessionDirs),
	)
	// Advisories, the hook observation backfill and the dictionary codec
	// (dictcodec.go) feed no readiness flag: their errors are only reported.
	side := errors.Join(d.ingestAdvisories(src.AdvisoryPath, now), d.continueHookBackfill(), d.continueCodec())
	if retain {
		side = errors.Join(side, d.ingestAudits(src.AuditDir, now))
		if retained := d.applyRetention(src, now, folded == nil); retained != nil {
			return true, errors.Join(retained, d.publishReadiness(false, false), folded, other, side)
		}
	}
	if folded != nil {
		if err := d.publishReadiness(false, false); err != nil {
			return true, errors.Join(err, folded, other, side)
		}
		return true, &SourceErrors{Err: errors.Join(folded, other, side)}
	}
	if err := d.publishReadiness(other == nil, d.alignmentReady.Load()); err != nil {
		return true, errors.Join(err, other, side)
	}
	if _, err := d.sql.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('ingested_once', '1')`); err != nil {
		return true, errors.Join(err, other, side)
	}
	if src.Heartbeat {
		if _, err := d.sql.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('ingest_heartbeat_at', ?)`, strconv.FormatInt(now.UnixNano(), 10)); err != nil {
			return true, errors.Join(err, other, side)
		}
	}
	d.timelineFresh.Store(other == nil)
	return true, completeWith(nil, errors.Join(other, side))
}

// SourceErrors are the sources one ingest pass could not read; the store
// itself was written. Complete is set when the pass still published readiness
// and, when asked to, wrote the heartbeat: only an unreadable findings or
// enforcement file (which holds back folding) leaves it unset.
type SourceErrors struct {
	Err      error
	Complete bool
}

func (e *SourceErrors) Error() string { return e.Err.Error() }
func (e *SourceErrors) Unwrap() error { return e.Err }

// StoreFailed reports whether an ingest error is the store itself failing
// (it could not be read or written), not a source it could not read.
func StoreFailed(err error) bool {
	var s *SourceErrors
	return err != nil && !errors.As(err, &s)
}

// PassComplete reports whether the ingest pass that returned err completed:
// it published readiness and, when asked to, wrote the heartbeat, whatever
// sources it could not read.
func PassComplete(err error) bool {
	var s *SourceErrors
	return err == nil || (errors.As(err, &s) && s.Complete)
}

// completeWith adds more per-source errors to the result of a completed pass.
func completeWith(err, more error) error {
	if more == nil {
		return err
	}
	var s *SourceErrors
	switch {
	case err == nil:
		return &SourceErrors{Err: more, Complete: true}
	case errors.As(err, &s):
		return &SourceErrors{Err: errors.Join(s.Err, more), Complete: s.Complete}
	}
	return errors.Join(err, more)
}

// publishReadiness records, for readers in other processes, whether the
// timeline and the alignment history may be read from this pass.
func (d *DB) publishReadiness(timeline, alignment bool) error {
	_, err := d.sql.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES('timeline_ingest_ready',?), ('alignment_ready',?)`, metaFlag(timeline), metaFlag(alignment))
	return err
}

// loadReadiness takes the readiness the last ingest published, for a handle
// that reads without ingesting.
func (d *DB) loadReadiness() {
	var timeline, alignment string
	_ = d.sql.QueryRow(`SELECT value FROM meta WHERE key='timeline_ingest_ready'`).Scan(&timeline)
	_ = d.sql.QueryRow(`SELECT value FROM meta WHERE key='alignment_ready'`).Scan(&alignment)
	d.timelineFresh.Store(timeline == "1")
	d.alignmentReady.Store(alignment == "1")
}

func metaFlag(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// HeartbeatFresh is how recent the last ingest must be for a read to skip
// its own: the daemon ingests every few seconds, so an older heartbeat means
// no daemon is ingesting.
const HeartbeatFresh = 10 * time.Second

// Heartbeat is when the last continuous ingester's pass that committed every
// findings and enforcement file finished, as its clock gave it.
func (d *DB) Heartbeat() (time.Time, bool) {
	var v string
	if d.sql.QueryRow(`SELECT value FROM meta WHERE key='ingest_heartbeat_at'`).Scan(&v) != nil {
		return time.Time{}, false
	}
	ns, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns).UTC(), true
}

// ReadMode is how a read verb treats the ingest before it queries.
type ReadMode int

const (
	// IngestIfStale skips the ingest while the heartbeat is fresh and
	// ingests first otherwise.
	IngestIfStale ReadMode = iota
	// NoIngest never ingests; a stale index is read as it is and reported.
	NoIngest
	// ForceIngest always ingests first, for a verb that reads what it has
	// just written.
	ForceIngest
)

// ReadState says how a read was served.
type ReadState struct {
	// Ingested is set when this read ran an ingest itself.
	Ingested bool
	// Stale is set when the index was read without a fresh heartbeat and
	// without ingesting.
	Stale bool
	// AsOf is the heartbeat the read saw; zero when the index never
	// completed an ingest.
	AsOf time.Time
	// Retired is how many fully ingested journals this read's ingest
	// deleted (RetireJournalsIfDue).
	Retired int
}

// IngestedOnce reports whether a full ingest has completed since the store
// was created. Before that, the store cannot answer a read: the caller
// reports it stale, or fails when its own first ingest failed.
func (d *DB) IngestedOnce() bool {
	var v string
	return d.sql.QueryRow(`SELECT value FROM meta WHERE key='ingested_once'`).Scan(&v) == nil && v == "1"
}

// Refresh opens the index under home and ingests src. ready is true when the
// index has completed a full ingest at least once and can answer reads. The
// DB is returned even when the ingest failed.
func Refresh(home string, src Sources, now time.Time) (db *DB, ready bool, err error) {
	db, err = Open(home)
	if err != nil {
		return nil, false, err
	}
	_, err = db.Ingest(src, now)
	return db, db.IngestedOnce(), err
}

// OpenForRead opens the index under home for a read verb at now, ingesting
// src first as mode says. ready is as for Refresh. The DB is returned even
// when the ingest failed. A read's ingest that completes also deletes the
// journals it has fully ingested, at most once a minute, so a machine with
// no daemon does not keep them; it writes no heartbeat unless src asks.
func OpenForRead(home string, src Sources, now time.Time, mode ReadMode) (db *DB, ready bool, st ReadState, err error) {
	db, err = Open(home)
	if err != nil {
		return nil, false, st, err
	}
	beat, ok := db.Heartbeat()
	// A heartbeat from the future (a clock set back) is not trusted.
	fresh := ok && now.Sub(beat) < HeartbeatFresh && !beat.After(now.Add(time.Second))
	if mode == ForceIngest || (mode == IngestIfStale && !fresh) {
		var ran bool
		ran, err = db.Ingest(src, now)
		st.Ingested = ran
		if !ran {
			// Another process held the ingest lock: read what it published.
			db.loadReadiness()
		} else if PassComplete(err) {
			removed, retireErr := db.RetireJournalsIfDue(src, now)
			st.Retired = len(removed)
			err = completeWith(err, retireErr)
		}
	} else {
		db.loadReadiness()
		st.Stale = !fresh
	}
	st.AsOf, _ = db.Heartbeat()
	return db, db.IngestedOnce(), st, err
}

// wholeReadBudget is how long a read that needs the whole history waits for it.
var wholeReadBudget = 20 * time.Second

// OpenForWholeRead is OpenForRead for a read that cannot answer from part of
// the history, as a timeline cannot. One pass reads trace files for a few
// seconds only, so a large history that was never indexed takes several: they
// run here, or in the process that holds the ingest lock, one after another.
// Any other error, and a history still unfinished after the budget, is
// returned as OpenForRead returns it.
func OpenForWholeRead(home string, src Sources, now time.Time, mode ReadMode) (*DB, bool, ReadState, error) {
	deadline := time.Now().Add(wholeReadBudget)
	for {
		db, ready, st, err := OpenForRead(home, src, now, mode)
		if db == nil || db.TraceComplete() || mode == NoIngest || !time.Now().Before(deadline) {
			return db, ready, st, err
		}
		var sources *SourceErrors
		if err != nil && (!errors.As(err, &sources) || !OnlyTraceIncomplete(sources.Err)) {
			return db, ready, st, err
		}
		db.Close()
		if !st.Ingested {
			time.Sleep(50 * time.Millisecond)
		}
		// A fresh heartbeat over a partial history must not skip the rest.
		mode = ForceIngest
	}
}

// sealedDays is the set of UTC days already folded into rollups.
func (d *DB) sealedDays() (map[string]bool, error) {
	rows, err := d.sql.Query(`SELECT utc_day FROM rollup_days`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out[s] = true
	}
	return out, rows.Err()
}

func dayKey(t time.Time) string { return t.UTC().Format(time.DateOnly) }
