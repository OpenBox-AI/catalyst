package readindex

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

const schemaVersion = 21

// The older versions this openbox upgrades, keeping every row.
// searchUpgradeFrom already holds every trace row, so the search index is
// added and filled from them (backfillSearch); docCacheUpgradeFrom only lacks
// the document cache and the read contract; hookRecordsUpgradeFrom only lacks
// the hook index, which every upgrade leaves to the ingest's backfill
// (hookrecords.go); codecDictUpgradeFrom only lacks the dictionary table
// (dictcodec.go) and has the id indexes over every row, which are rebuilt
// over the rows that carry an id. archivedSessionsUpgradeFrom gains durable
// archive provenance. Any other older version is refused untouched: its
// journals are deleted once ingested, so its rows exist nowhere else and a
// rebuild would lose them.
const (
	searchUpgradeFrom           = 11
	docCacheUpgradeFrom         = 12
	hookRecordsUpgradeFrom      = 13
	codecDictUpgradeFrom        = 14
	archivedSessionsUpgradeFrom = 15
	noticeKindsUpgradeFrom      = 16
	quietSecurityUpgradeFrom    = 17
	claudeFailureUpgradeFrom    = 18
	subagentUpgradeFrom         = 19
	auditUpgradeFrom            = 20
)

// readContract is the version of the views another program may read
// (contractViews). A change that breaks a view bumps it and keeps the old
// view for one release.
const readContract = "1"

// StoreCompatibility describes the schema this build opens and the oldest
// schema for which it retains an in-place migration.
func StoreCompatibility() (schema, oldest int, contract string) {
	return schemaVersion, searchUpgradeFrom, readContract
}

// rawTables hold the records ingested from the history files, each line
// stored as a codec blob (codec.go). They are the record: the journals they
// were read from are deleted (retire.go), so no upgrade drops them, and
// neither are the rollup tables.
var rawTables = append([]string{
	auditTable, auditTimeIndex,
	`CREATE TABLE IF NOT EXISTS cursors(source TEXT PRIMARY KEY, inode INTEGER NOT NULL, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, offset INTEGER NOT NULL, head_hash TEXT NOT NULL)`,
	// A journal deleted after its ingest (retire.go): base is where the keys
	// of the name's next generation start (cursor.go).
	`CREATE TABLE IF NOT EXISTS retired_sources(source TEXT PRIMARY KEY, base INTEGER NOT NULL)`,
	// category is the openbox_safety category, so a count by category reads
	// no line (findingCategoryColumn).
	`CREATE TABLE IF NOT EXISTS findings(file TEXT NOT NULL, offset INTEGER NOT NULL, ts_ns INTEGER NOT NULL, session_ref TEXT NOT NULL, finding_id TEXT NOT NULL, origin TEXT NOT NULL, outcome TEXT NOT NULL, line BLOB NOT NULL, ` + findingCategoryColumn + `, PRIMARY KEY(file, offset))`,
	// Ordered as the readers order rows, and covering status's counts.
	`CREATE INDEX IF NOT EXISTS findings_ts ON findings(ts_ns, file, offset, outcome)`,
	`CREATE INDEX IF NOT EXISTS findings_id ON findings(finding_id)`,
	// seq orders segments as the file reader reads them (segments.go).
	`CREATE TABLE IF NOT EXISTS enforcements(segment TEXT NOT NULL, offset INTEGER NOT NULL, seq TEXT NOT NULL, ts_ns INTEGER NOT NULL, verdict TEXT NOT NULL, findings INTEGER NOT NULL, line BLOB NOT NULL, PRIMARY KEY(segment, offset))`,
	`CREATE INDEX IF NOT EXISTS enforcements_ts ON enforcements(ts_ns, seq, offset, verdict, findings)`,
	`CREATE TABLE IF NOT EXISTS advisories(segment TEXT NOT NULL, offset INTEGER NOT NULL, seq TEXT NOT NULL, ts_ns INTEGER NOT NULL, line BLOB NOT NULL, PRIMARY KEY(segment, offset))`,
	`CREATE INDEX IF NOT EXISTS advisories_ts ON advisories(ts_ns)`,
	`CREATE TABLE IF NOT EXISTS trace(file_key TEXT NOT NULL, offset INTEGER NOT NULL, ts_ns INTEGER NOT NULL, session_id TEXT NOT NULL, run_id TEXT NOT NULL, source TEXT NOT NULL, lms INTEGER NOT NULL, line BLOB NOT NULL, line_sha256 TEXT NOT NULL DEFAULT '', provider TEXT NOT NULL DEFAULT '', session_ref TEXT NOT NULL DEFAULT '', routing BLOB NOT NULL DEFAULT '{}', session_context TEXT NOT NULL DEFAULT '', link_invocation TEXT NOT NULL DEFAULT '', link_launch TEXT NOT NULL DEFAULT '', activity_version INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(file_key, offset))`,
	`CREATE INDEX IF NOT EXISTS trace_scope ON trace(session_ref)`,
	// The routing links a timeline read follows, so one session's evidence is
	// selected without reading every session's routing.
	`CREATE INDEX IF NOT EXISTS trace_context ON trace(session_context) WHERE session_context<>''`,
	`CREATE INDEX IF NOT EXISTS trace_invocation ON trace(link_invocation) WHERE link_invocation<>''`,
	`CREATE INDEX IF NOT EXISTS trace_launch ON trace(link_launch) WHERE link_launch<>''`,
	`CREATE INDEX IF NOT EXISTS trace_unlinked ON trace(activity_version) WHERE session_ref='' AND link_invocation='' AND link_launch=''`,
	// One tool session's unattributed rows, for a timeline's coverage count.
	`CREATE INDEX IF NOT EXISTS trace_unlinked_session ON trace(session_id, provider) WHERE session_ref='' AND link_invocation='' AND link_launch='' AND activity_version=1`,
	// Most rows carry no run id and many no session id; a page selects by a
	// non-empty one (traceIDWhere), so only rows with one are indexed.
	`CREATE INDEX IF NOT EXISTS trace_session ON trace(session_id, ts_ns) WHERE session_id<>''`,
	`CREATE INDEX IF NOT EXISTS trace_run ON trace(run_id, ts_ns) WHERE run_id<>''`,
	`CREATE INDEX IF NOT EXISTS trace_ts ON trace(ts_ns)`,
	`CREATE TABLE IF NOT EXISTS sessions(tool TEXT NOT NULL, file TEXT NOT NULL, updated_at_ns INTEGER NOT NULL, size INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, envelope BLOB NOT NULL, backup_id TEXT NOT NULL DEFAULT '', PRIMARY KEY(tool, file))`,
	alignmentTable,
	alignmentIndex,
	// A trace line's long strings, stored once by SHA-256 of their raw bytes,
	// and which trace rows use them. Deleting a trace row deletes its links;
	// a body no link names is deleted after (retention.go).
	`CREATE TABLE IF NOT EXISTS bodies(hash BLOB PRIMARY KEY, data BLOB NOT NULL) WITHOUT ROWID`,
	`CREATE TABLE IF NOT EXISTS trace_bodies(trace_rowid INTEGER NOT NULL, hash BLOB NOT NULL, PRIMARY KEY(trace_rowid, hash)) WITHOUT ROWID`,
	`CREATE INDEX IF NOT EXISTS trace_bodies_hash ON trace_bodies(hash)`,
	`CREATE TRIGGER IF NOT EXISTS trace_bodies_unlink AFTER DELETE ON trace BEGIN DELETE FROM trace_bodies WHERE trace_rowid=old.rowid; END`,
	// The zstd dictionaries trace rows are compressed with (dictcodec.go).
	codecDictTable,
	// The search index (searchindex.go): one narrow row per searchable trace
	// row, keyed by its rowid, and a trigram index over its text. Only an
	// action's anchor row carries its session_ref. Deleting a trace row
	// deletes its search row, which removes its text from the index and, for
	// an anchor, hands the session_ref to the action's next row.
	`CREATE TABLE IF NOT EXISTS trace_search(trace_rowid INTEGER PRIMARY KEY, action INTEGER NOT NULL, session_ref TEXT NOT NULL, ts_ns INTEGER NOT NULL, kind TEXT NOT NULL, tool TEXT NOT NULL, verdict TEXT NOT NULL, result TEXT NOT NULL, search_text TEXT NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS trace_search_failure ON trace_search(result,ts_ns) WHERE result GLOB 'failure:*'`,
	`CREATE INDEX IF NOT EXISTS trace_search_action ON trace_search(action)`,
	`CREATE INDEX IF NOT EXISTS trace_search_recent ON trace_search(ts_ns, trace_rowid) WHERE session_ref<>''`,
	`CREATE INDEX IF NOT EXISTS trace_search_session ON trace_search(session_ref, ts_ns, trace_rowid) WHERE session_ref<>''`,
	// detail=none keeps the index small; a trigram LIKE needs no positions.
	`CREATE VIRTUAL TABLE IF NOT EXISTS trace_search_fts USING fts5(search_text, content='trace_search', content_rowid='trace_rowid', tokenize='trigram', detail=none, columnsize=0)`,
	`CREATE TRIGGER IF NOT EXISTS trace_search_index AFTER INSERT ON trace_search WHEN new.search_text<>'' BEGIN INSERT INTO trace_search_fts(rowid, search_text) VALUES(new.trace_rowid, new.search_text); END`,
	`CREATE TRIGGER IF NOT EXISTS trace_search_unindex AFTER DELETE ON trace_search WHEN old.search_text<>'' BEGIN INSERT INTO trace_search_fts(trace_search_fts, rowid, search_text) VALUES('delete', old.trace_rowid, old.search_text); END`,
	`CREATE TRIGGER IF NOT EXISTS trace_search_reanchor AFTER DELETE ON trace_search WHEN old.session_ref<>'' BEGIN UPDATE trace_search SET session_ref=old.session_ref WHERE trace_rowid=(SELECT MIN(trace_rowid) FROM trace_search WHERE action=old.action); END`,
	`CREATE TRIGGER IF NOT EXISTS trace_search_unlink AFTER DELETE ON trace BEGIN DELETE FROM trace_search WHERE trace_rowid=old.rowid; END`,
	// Documents the CLI prints, kept for the desktop to read directly
	// (doccache.go). json is a codec blob; checked_at is the heartbeat the
	// row was last found current at.
	`CREATE TABLE IF NOT EXISTS doc_cache(kind TEXT NOT NULL, key TEXT NOT NULL, version INTEGER NOT NULL, built_at INTEGER NOT NULL, checked_at INTEGER NOT NULL, inputs TEXT NOT NULL, json BLOB NOT NULL, PRIMARY KEY(kind, key))`,
	// The documents whose last build ran out of a read budget, and the
	// inputs it was planned with, so a pass does not retry a build that
	// cannot succeed (DocPlan.Unbuildable).
	`CREATE TABLE IF NOT EXISTS doc_failures(kind TEXT NOT NULL, key TEXT NOT NULL, inputs TEXT NOT NULL, PRIMARY KEY(kind, key))`,
}, append(hookRecordTables, historyTriggers("sessions", "findings", "enforcements", "alignment")...)...)

// historyTriggers count every row written to or deleted from tables in
// meta.history_changes, a number that only grows, for HistoryMark. A row
// count or rowid bound can repeat (a file replaced by one of the same
// length); this cannot. The upsert creates the counter on first use, so
// opening a store writes nothing. The trace table is not counted row by row:
// its deletions advance the timeline epoch and its inserts its rowids.
func historyTriggers(tables ...string) []string {
	const bump = `INSERT INTO meta(key, value) VALUES('history_changes', '1') ON CONFLICT(key) DO UPDATE SET value=CAST(value AS INTEGER)+1;`
	var out []string
	for _, table := range tables {
		for _, event := range []string{"INSERT", "UPDATE", "DELETE"} {
			out = append(out, `CREATE TRIGGER IF NOT EXISTS history_`+table+`_`+strings.ToLower(event)+` AFTER `+event+` ON `+table+` BEGIN `+bump+` END`)
		}
	}
	return out
}

// contractViews are the only objects the desktop reads, besides
// meta.read_contract (docs/architecture.md).
// Their columns are a contract: never change one in place.
var contractViews = []string{
	// Only current documents: found current at the last heartbeat. A
	// document an ingest has since overtaken is not returned at all.
	`CREATE VIEW IF NOT EXISTS v1_doc AS SELECT kind, key, version, built_at, inputs, json FROM doc_cache
		WHERE checked_at >= (SELECT CAST(value AS INTEGER) FROM meta WHERE key='ingest_heartbeat_at')`,
	`CREATE VIEW IF NOT EXISTS v1_state AS SELECT
		(SELECT value FROM meta WHERE key='read_contract') AS read_contract,
		CAST((SELECT value FROM meta WHERE key='ingest_heartbeat_at') AS INTEGER) AS heartbeat_at,
		(SELECT value FROM meta WHERE key='timeline_cache_id') AS cache_id,
		CAST((SELECT value FROM meta WHERE key='timeline_trace_epoch') AS INTEGER) AS epoch,
		(SELECT COALESCE(MAX(rowid), 0) FROM trace) AS watermark`,
	// Every search row has its trace row (a trigger deletes them together),
	// so the LEFT JOIN changes no result; it lets SQLite skip the trace
	// lookup in a query that reads no trace column.
	`CREATE VIEW IF NOT EXISTS v1_search AS SELECT s.trace_rowid AS row, s.action AS action, s.session_ref AS session_ref, s.ts_ns AS ts_ns,
		s.kind AS kind, s.tool AS tool, s.verdict AS verdict, s.result AS result, s.search_text AS search_text,
		t.file_key AS file_key, t.offset AS offset, t.line_sha256 AS line_sha256, t.provider AS provider
		FROM trace_search s LEFT JOIN trace t ON t.rowid = s.trace_rowid`,
	// The trigram index over search_text: a LIKE on text narrows through it.
	`CREATE VIEW IF NOT EXISTS v1_search_text AS SELECT rowid AS row, search_text AS text FROM trace_search_fts`,
}

var contractViewNames = []string{"v1_doc", "v1_state", "v1_search", "v1_search_text"}

// installContract replaces the contract views and records their version,
// on a fresh store and on every upgrade.
func installContract(tx *sql.Tx) error {
	for _, name := range contractViewNames {
		if _, err := tx.Exec(`DROP VIEW IF EXISTS ` + name); err != nil {
			return wrap(err)
		}
	}
	if err := createTables(tx, contractViews); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES('read_contract', ?)`, readContract)
	return wrap(err)
}

const (
	alignmentTable = `CREATE TABLE IF NOT EXISTS alignment(file TEXT NOT NULL, offset INTEGER NOT NULL, ts_ns INTEGER NOT NULL, line BLOB NOT NULL, PRIMARY KEY(file, offset))`
	alignmentIndex = `CREATE INDEX IF NOT EXISTS alignment_ts ON alignment(ts_ns)`
)

var keptTables = []string{
	`CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS rollup_rules(utc_day TEXT NOT NULL, kind TEXT NOT NULL, rule TEXT NOT NULL, blocked INTEGER NOT NULL, allowed_once INTEGER NOT NULL, allowed_always INTEGER NOT NULL, false_alarm INTEGER NOT NULL, real_attack INTEGER NOT NULL, category TEXT NOT NULL, last_ts_ns INTEGER NOT NULL, useful_block INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(utc_day, kind, rule))`,
	`CREATE TABLE IF NOT EXISTS rollup_days(utc_day TEXT PRIMARY KEY)`,
}

// migrate creates a fresh store's schema, or backs up and upgrades a store
// from a known older version keeping every row. Any other version is refused
// before anything is written.
func migrate(db *sql.DB, path string) error {
	var hasMeta int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='meta'`).Scan(&hasMeta); err != nil {
		return wrap(err)
	}
	var v string
	err := sql.ErrNoRows
	if hasMeta > 0 {
		err = db.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		tx, err := db.Begin()
		if err != nil {
			return wrap(err)
		}
		defer tx.Rollback()
		if err := createTables(tx, keptTables); err != nil {
			return err
		}
		if err := createTables(tx, rawTables); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO meta(key, value) VALUES('schema_version', ?)`, strconv.Itoa(schemaVersion)); err != nil {
			return wrap(err)
		}
		if err := resetTimelineIdentity(tx); err != nil {
			return err
		}
		if err := installContract(tx); err != nil {
			return err
		}
		return wrap(tx.Commit())
	case err != nil:
		return wrap(err)
	case v == strconv.Itoa(schemaVersion):
		if err := createTables(db, keptTables); err != nil {
			return err
		}
		if err := createTables(db, rawTables); err != nil {
			return err
		}
		return createTables(db, contractViews)
	}
	// A newer openbox owns this store (an older daemon can outlive an
	// upgrade), and an older one this openbox has no upgrade for holds rows
	// that exist nowhere else: either way, leave it alone and fail the open.
	if err := upgradable(v); err != nil {
		return err
	}
	if err := backupForMigration(db, path); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return wrap(err)
	}
	defer tx.Rollback()
	// Another process may have finished the same upgrade while this
	// process waited for the SQLite write lock.
	if err := tx.QueryRow(`SELECT value FROM meta WHERE key='schema_version'`).Scan(&v); err != nil {
		return wrap(err)
	}
	if v == strconv.Itoa(schemaVersion) {
		return nil
	}
	if err := upgradable(v); err != nil {
		return err
	}
	if err := createTables(tx, []string{auditTable, auditTimeIndex}); err != nil {
		return err
	}
	if v == strconv.Itoa(auditUpgradeFrom) {
		// No changes to the read contract or existing history indexes.
		if _, err := tx.Exec(`UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(schemaVersion)); err != nil {
			return wrap(err)
		}
		return wrap(tx.Commit())
	}
	// Existing hook rows remain usable while ingest backfills the new flag.
	var have, flag int
	if err := tx.QueryRow(`SELECT count(*),count(*) FILTER(WHERE name='subagent') FROM pragma_table_info('hook_records')`).Scan(&have, &flag); err != nil {
		return wrap(err)
	}
	if have > 0 && flag == 0 {
		if _, err := tx.Exec(`ALTER TABLE hook_records ADD COLUMN subagent INTEGER NOT NULL DEFAULT 0`); err != nil {
			return wrap(err)
		}
	}
	if v == strconv.Itoa(subagentUpgradeFrom) || v == strconv.Itoa(claudeFailureUpgradeFrom) {
		if err := createTables(tx, hookRecordTables); err != nil {
			return err
		}
	}
	if v == strconv.Itoa(claudeFailureUpgradeFrom) {
		// v18 already owns the complete text, routing and session indexes.
		if err := createTables(tx, keptTables); err != nil {
			return err
		}
		if err := upgradeClaudeFailureResults(tx); err != nil {
			return fmt.Errorf("readindex: update Claude failure results: %w", err)
		}
	} else if v != strconv.Itoa(subagentUpgradeFrom) {
		// Every row is kept; the trace rows that predate the search index are
		// indexed now, and those that predate the hook index by the
		// ingests that follow. The id indexes are rebuilt narrowed.
		for _, index := range []string{"trace_session", "trace_run"} {
			if _, err := tx.Exec(`DROP INDEX IF EXISTS ` + index); err != nil {
				return wrap(err)
			}
		}
		if err := createTables(tx, keptTables); err != nil {
			return err
		}
		if err := createTables(tx, rawTables); err != nil {
			return err
		}
		if err := upgradeArchivedSessions(tx); err != nil {
			return err
		}
		if err := addFindingCategory(tx); err != nil {
			return fmt.Errorf("readindex: add the finding category: %w", err)
		}
		// Reproject historical search results from the retained trace. Cached
		// Timeline documents and search cursors must observe the same projection.
		if _, err := tx.Exec(`DELETE FROM trace_search`); err != nil {
			return wrap(err)
		}
		if err := backfillSearch(tx); err != nil {
			return fmt.Errorf("readindex: index trace for search: %w", err)
		}
	}
	for _, q := range []string{`DELETE FROM doc_cache WHERE kind IN ('timeline_list','session_list')`, `DELETE FROM doc_failures WHERE kind IN ('timeline_list','session_list')`} {
		if _, err := tx.Exec(q); err != nil {
			return wrap(err)
		}
	}
	if err := resetTimelineIdentity(tx); err != nil {
		return err
	}
	if err := markHookBackfill(tx); err != nil {
		return err
	}
	if err := installContract(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE meta SET value=? WHERE key='schema_version'`, strconv.Itoa(schemaVersion)); err != nil {
		return wrap(err)
	}
	return wrap(tx.Commit())
}

func backupForMigration(db *sql.DB, path string) error {
	bak := path + ".bak-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err := db.Exec(`VACUUM INTO '` + strings.ReplaceAll(bak, "'", "''") + `'`); err != nil {
		return fmt.Errorf("readindex: backup before migration: %w", err)
	}
	if err := os.Chmod(bak, 0o600); err != nil {
		return fmt.Errorf("readindex: protect migration backup: %w", err)
	}
	return nil
}

// upgradable says whether a store at schema version v can be upgraded in
// place, and why not.
func upgradable(v string) error {
	n, err := strconv.Atoi(v)
	switch {
	case err != nil:
		return fmt.Errorf("readindex: store has an unreadable schema version %q", v)
	case n > schemaVersion:
		return fmt.Errorf("readindex: store has schema version %d, newer than this openbox (%d)", n, schemaVersion)
	case n != searchUpgradeFrom && n != docCacheUpgradeFrom && n != hookRecordsUpgradeFrom && n != codecDictUpgradeFrom && n != archivedSessionsUpgradeFrom && n != noticeKindsUpgradeFrom && n != quietSecurityUpgradeFrom && n != claudeFailureUpgradeFrom && n != subagentUpgradeFrom && n != auditUpgradeFrom:
		return fmt.Errorf("readindex: store has schema version %d, which this openbox (%d) cannot upgrade; the store is left as it is", n, schemaVersion)
	}
	return nil
}

func resetTimelineIdentity(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT OR REPLACE INTO meta(key,value) VALUES('timeline_cache_id',?),('timeline_trace_epoch','0')`, uuid.NewString())
	return wrap(err)
}

func createTables(db interface {
	Exec(string, ...any) (sql.Result, error)
}, queries []string) error {
	for _, q := range queries {
		if _, err := db.Exec(q); err != nil {
			return fmt.Errorf("readindex: schema: %w", err)
		}
	}
	return nil
}

func wrap(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("readindex: %w", err)
}
