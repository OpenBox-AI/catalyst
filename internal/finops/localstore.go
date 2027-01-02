package finops

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// The ledger's compacted state, its settings, rates and project labels, and
// its read projection live in the local store (openbox.db), which the read
// index shares. Every FinOps table carries the finops_ prefix; FinOps never
// touches another table, never vacuums the file and never sets user_version.
//
// The finops_authority row, written in the same transaction as the checkpoint
// it names, is what makes the store's checkpoint authority, and it survives
// with the store when `uninstall --keep-data` deletes the ledger folder.
// checkpoint.ref is the folder's copy of it: hooks compare head.json against
// that file alone, so the append path never opens the store. A ledger folder
// with no authority of its own adopts the store's (adoptStore); rows without
// an authority row (written by an earlier build, or left by an interrupted
// clear) are never read unless checkpoint.ref names them.
const checkpointRefName = "checkpoint.ref"

// storeSchema creates every FinOps table. Settings, rates and project labels
// sit outside the checkpoint so pruning never rewrites them.
const storeSchema = `CREATE TABLE IF NOT EXISTS finops_checkpoint (id INTEGER PRIMARY KEY CHECK(id=1), stamp TEXT NOT NULL, sequence INTEGER NOT NULL, epoch INTEGER NOT NULL, observations INTEGER NOT NULL, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS finops_settings (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS finops_rates (scope TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS finops_project_labels (project TEXT PRIMARY KEY, label TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS finops_meta (id INTEGER PRIMARY KEY CHECK(id=1), data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS finops_authority (id INTEGER PRIMARY KEY CHECK(id=1), stamp TEXT NOT NULL, bytes INTEGER NOT NULL, sequence INTEGER NOT NULL, epoch INTEGER NOT NULL, revision INTEGER NOT NULL);
` + unitsSchema

// finopsTables is every table storeSchema creates, for Clear.
var finopsTables = []string{"finops_checkpoint", "finops_settings", "finops_rates", "finops_project_labels", "finops_meta", "finops_units", "finops_authority"}

// placeholderLabel is the project label used when no checkout names it.
const placeholderLabel = "Project"

type checkpointRef struct {
	Stamp    string `json:"stamp"`
	Bytes    int64  `json:"bytes"`
	Sequence uint64 `json:"sequence"`
}

// storeBusyTimeout is how long one attempt waits for another writer (the
// read index's ingest) to release the store. Only the worker, maintenance
// and CLI verbs open the store, so a wait never holds up a coding hook.
var storeBusyTimeout = 5 * time.Second

// openStoreSQL opens every connection to the store; a variable so a test can
// count them.
var openStoreSQL = sql.Open

// storeDSN opens the store in WAL mode with a busy timeout. A new file is
// created with incremental auto-vacuum, as the read index creates it; on an
// existing file that pragma would take the write lock on every open, so it is
// set only when this connection creates the file.
func storeDSN(path string, creating bool) (string, error) {
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		return "", err
	}
	dsn := uri + "_pragma=busy_timeout(" + strconv.FormatInt(storeBusyTimeout.Milliseconds(), 10) + ")"
	if creating {
		dsn += "&_pragma=auto_vacuum(INCREMENTAL)"
	}
	return dsn + "&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate", nil
}

// isBusy reports SQLITE_BUSY, or one of its extended codes.
func isBusy(err error) bool {
	var coded interface{ Code() int }
	return errors.As(err, &coded) && coded.Code()&0xff == 5
}

// retryBusy runs fn once more when its first attempt waited out the busy
// timeout and still found the store busy. The read index commits its ingest
// in chunks, so a second wait outlasts one; the total wait stays bounded at
// twice storeBusyTimeout.
func retryBusy(fn func() error) error {
	err := fn()
	if isBusy(err) {
		err = fn()
	}
	return err
}

// beginWrite starts a write transaction (BEGIN IMMEDIATE), the point where
// a FinOps write waits for the store's write lock.
func beginWrite(db *sql.DB) (*sql.Tx, error) {
	var tx *sql.Tx
	err := retryBusy(func() error {
		var e error
		tx, e = db.Begin()
		return e
	})
	return tx, err
}

// openDB opens the local store. Without create, a missing file reports
// os.ErrNotExist and nothing is created. The hook path never opens it.
func (s *Store) openDB(create bool) (*sql.DB, error) {
	if s.withoutStore {
		return nil, ErrDeferred
	}
	dir := filepath.Dir(s.storePath)
	if err := safePath(dir, true); err != nil {
		return nil, err
	}
	for _, p := range []string{s.storePath, s.storePath + "-wal", s.storePath + "-shm"} {
		if err := safePath(p, false); err != nil {
			return nil, err
		}
	}
	if create {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		if err := os.Chmod(dir, 0700); err != nil {
			return nil, err
		}
	} else if _, err := os.Lstat(s.storePath); err != nil {
		return nil, err
	}
	_, statErr := os.Lstat(s.storePath)
	dsn, err := storeDSN(s.storePath, os.IsNotExist(statErr))
	if err != nil {
		return nil, err
	}
	db, err := openStoreSQL("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err = retryBusy(db.Ping); err != nil {
		db.Close()
		return nil, err
	}
	if create {
		if err = os.Chmod(s.storePath, 0600); err != nil {
			db.Close()
			return nil, err
		}
	}
	return db, nil
}

func (s *Store) readRef() (checkpointRef, bool, error) {
	var ref checkpointRef
	b, err := s.read(checkpointRefName, 4096)
	if os.IsNotExist(err) {
		return ref, false, nil
	}
	if err != nil {
		return ref, false, err
	}
	if err = json.Unmarshal(b, &ref); err != nil || ref.Stamp == "" {
		return ref, false, fmt.Errorf("%w: malformed checkpoint reference", ErrUnavailable)
	}
	return ref, true, nil
}

func (s *Store) writeRef(ref checkpointRef) error {
	b, err := json.Marshal(ref)
	if err != nil {
		return err
	}
	return s.atomic(checkpointRefName, b)
}

func newStamp() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// keptState strips what lives in its own tables from a checkpoint.
func keptState(st state) state {
	st.Head.Control.Settings = Settings{}
	st.Head.Control.Rates = nil
	st.Rates = nil
	st.Head.CheckpointStamp = ""
	return st
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

// readStoreCheckpoint reads the referenced checkpoint and composes it with
// its settings and rates. It returns the row's stamp.
func readStoreCheckpoint(db queryer, st *state) (string, int, error) {
	var stamp string
	var blob, settings, controlRates, ledgerRates []byte
	err := db.QueryRow("SELECT c.stamp, c.data, s.data, cr.data, lr.data FROM finops_checkpoint c, finops_settings s, finops_rates cr, finops_rates lr WHERE c.id=1 AND s.id=1 AND cr.scope='control' AND lr.scope='ledger'").Scan(&stamp, &blob, &settings, &controlRates, &ledgerRates)
	if err != nil {
		return "", 0, fmt.Errorf("%w: store checkpoint missing: %v", ErrUnavailable, err)
	}
	if err = checkpointDecode(blob, st); err != nil {
		return "", 0, err
	}
	if err = decode(settings, &st.Head.Control.Settings); err != nil {
		return "", 0, err
	}
	if err = decode(controlRates, &st.Head.Control.Rates); err != nil {
		return "", 0, err
	}
	if err = decode(ledgerRates, &st.Rates); err != nil {
		return "", 0, err
	}
	return stamp, len(blob), nil
}

// loadCheckpoint fills st from the authoritative checkpoint: the store's when
// checkpoint.ref exists, else a legacy checkpoint.json.gz. It reports whether
// one was found.
func (s *Store) loadCheckpoint(st *state) (bool, error) {
	ref, ok, err := s.readRef()
	if err != nil {
		return false, err
	}
	if !ok {
		b, err := s.read("checkpoint.json.gz", BudgetBytes)
		if os.IsNotExist(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if err = checkpointDecode(b, st); err != nil {
			return false, err
		}
		st.Head.CheckpointStamp = s.checkpointStamp()
		return true, nil
	}
	if s.withoutStore {
		return false, ErrDeferred
	}
	db, err := s.openDB(false)
	if err != nil {
		return false, fmt.Errorf("%w: store checkpoint missing: %v", ErrUnavailable, err)
	}
	defer db.Close()
	stamp, n, err := readStoreCheckpoint(db, st)
	if err != nil {
		return false, err
	}
	st.Head.CheckpointStamp = stamp
	// A crash between the store commit and the reference leaves the reference
	// behind the row, which was committed after head.json was removed.
	if stamp != ref.Stamp && !s.verifyOnly {
		if err = s.writeRef(checkpointRef{Stamp: stamp, Bytes: int64(n), Sequence: st.Head.Sequence}); err != nil {
			return false, err
		}
	}
	return true, nil
}

// legacyNames are the files a store checkpoint replaces.
var legacyNames = []string{"checkpoint.json.gz", "backup.json.gz", "checkpoint-stage.json.gz", "projection.db", "projection.db-wal", "projection.db-shm"}

func (s *Store) removeLegacy() error {
	for _, name := range legacyNames {
		p := filepath.Join(s.dir, name)
		if err := safePath(p, false); err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return s.syncDirectory()
}

// commitCheckpoint makes st the ledger's compacted state in the store and
// empties the journal it covers. Callers hold the writer lock. extra runs in
// the same transaction; step names the crash boundaries for tests.
func (s *Store) commitCheckpoint(st state, labels map[string]string, extra func(*sql.Tx) error, step func(string) error) error {
	boundary := func(name string) error {
		if step != nil {
			return step(name)
		}
		return nil
	}
	st.Head.Offset, st.Head.LastStart = 0, 0
	blob, err := checkpointBytes(keptState(st))
	if err != nil {
		return err
	}
	settings, err := json.Marshal(st.Head.Control.Settings)
	if err != nil {
		return err
	}
	controlRates, err := json.Marshal(st.Head.Control.Rates)
	if err != nil {
		return err
	}
	ledgerRates, err := json.Marshal(st.Rates)
	if err != nil {
		return err
	}
	ref, referenced, err := s.readRef()
	if err != nil {
		return err
	}
	fence, err := s.readFence()
	if err != nil {
		return err
	}
	n, err := s.size()
	if err != nil {
		return err
	}
	if n-ref.Bytes+int64(len(blob)) > BudgetBytes {
		return fmt.Errorf("%w: checkpoint exceeds the ledger budget", ErrCapacity)
	}
	stamp, err := newStamp()
	if err != nil {
		return err
	}
	// A crash below must not leave a cached head describing the old checkpoint.
	if err = s.removeHead(); err != nil {
		return err
	}
	db, err := s.openDB(true)
	if err != nil {
		return err
	}
	defer db.Close()
	available, err := freeBytes(filepath.Dir(s.storePath))
	if err != nil {
		return err
	}
	if available < uint64(2*len(blob)+1<<20) {
		return fmt.Errorf("%w: insufficient free disk for the checkpoint", ErrCapacity)
	}
	tx, err := beginWrite(db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statements := []struct {
		query string
		args  []any
	}{
		{storeSchema, nil},
		{"INSERT INTO finops_checkpoint(id,stamp,sequence,epoch,observations,data) VALUES(1,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET stamp=excluded.stamp,sequence=excluded.sequence,epoch=excluded.epoch,observations=excluded.observations,data=excluded.data", []any{stamp, int64(st.Head.Sequence), int64(st.Head.Control.Epoch), len(st.Observations), blob}},
		{"INSERT INTO finops_authority(id,stamp,bytes,sequence,epoch,revision) VALUES(1,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET stamp=excluded.stamp,bytes=excluded.bytes,sequence=excluded.sequence,epoch=excluded.epoch,revision=excluded.revision", []any{stamp, len(blob), int64(st.Head.Sequence), int64(fence.Epoch), int64(fence.Revision)}},
		// Settings and rates are rewritten only when their bytes change.
		{"INSERT INTO finops_settings(id,data) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data WHERE data IS NOT excluded.data", []any{settings}},
		{"INSERT INTO finops_rates(scope,data) VALUES('control',?) ON CONFLICT(scope) DO UPDATE SET data=excluded.data WHERE data IS NOT excluded.data", []any{controlRates}},
		{"INSERT INTO finops_rates(scope,data) VALUES('ledger',?) ON CONFLICT(scope) DO UPDATE SET data=excluded.data WHERE data IS NOT excluded.data", []any{ledgerRates}},
	}
	if !referenced {
		// Rows no reference names belong to a removed or cleared ledger.
		statements = append(statements, struct {
			query string
			args  []any
		}{"DELETE FROM finops_project_labels", nil})
	}
	for _, stmt := range statements {
		if _, err = tx.Exec(stmt.query, stmt.args...); err != nil {
			return err
		}
	}
	if err = upsertLabels(tx, labels); err != nil {
		return err
	}
	if extra != nil {
		if err = extra(tx); err != nil {
			return err
		}
	}
	var verified state
	if _, _, err = readStoreCheckpoint(tx, &verified); err != nil {
		return err
	}
	want := st
	want.Head.CheckpointStamp = ""
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(verified)
	if !bytes.Equal(a, b) {
		return fmt.Errorf("%w: checkpoint verification failed", ErrUnavailable)
	}
	if err = boundary("verified"); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if err = boundary("committed"); err != nil {
		return err
	}
	if err = s.writeRef(checkpointRef{Stamp: stamp, Bytes: int64(len(blob)), Sequence: st.Head.Sequence}); err != nil {
		return err
	}
	if err = boundary("renamed"); err != nil {
		return err
	}
	if err = s.atomic("journal.jsonl", nil); err != nil {
		return err
	}
	if err = boundary("pruned"); err != nil {
		return err
	}
	if err = s.removeLegacy(); err != nil {
		return err
	}
	st.Head.CheckpointStamp = stamp
	return s.saveHead(st.Head)
}

// upsertLabels records each project's checkout label. A recorded label is
// never removed by pruning and never replaced by the placeholder.
func upsertLabels(tx *sql.Tx, labels map[string]string) error {
	for project, label := range labels {
		if label == "" || project == "" {
			continue
		}
		if _, err := tx.Exec("INSERT INTO finops_project_labels(project,label) VALUES(?,?) ON CONFLICT(project) DO UPDATE SET label=excluded.label WHERE label=? AND excluded.label<>?", project, label, placeholderLabel, placeholderLabel); err != nil {
			return err
		}
	}
	return nil
}

// keptLabels fills placeholder labels from the recorded ones, so a project
// keeps its name after the usage that carried it has aged out.
func keptLabels(tx *sql.Tx, labels map[string]string) error {
	rows, err := tx.Query("SELECT project,label FROM finops_project_labels")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var project, label string
		if err = rows.Scan(&project, &label); err != nil {
			return err
		}
		if old, ok := labels[project]; ok && old == placeholderLabel {
			labels[project] = label
		}
	}
	return rows.Err()
}

// purgeStore deletes the ledger's rows from the store; Clear's half that the
// folder reset cannot reach. A store that does not exist holds none.
func (s *Store) purgeStore() error {
	db, err := s.openDB(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := beginWrite(db)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(storeSchema); err != nil {
		return err
	}
	for _, table := range finopsTables {
		if _, err = tx.Exec("DELETE FROM " + table); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// dropProjection removes the store's read projection and any legacy
// projection file, so the next read rebuilds it.
func (s *Store) dropProjection() error {
	for _, name := range []string{"projection.db", "projection.db-wal", "projection.db-shm"} {
		p := filepath.Join(s.dir, name)
		if err := safePath(p, false); err != nil {
			return err
		}
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	db, err := s.openDB(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer db.Close()
	return retryBusy(func() error {
		_, e := db.Exec("DROP TABLE IF EXISTS finops_units; DROP TABLE IF EXISTS finops_meta;")
		return e
	})
}

// adoptStore makes the store's FinOps history this ledger's when the ledger
// folder holds no authority of its own: `uninstall --keep-data` keeps the
// store and deletes the folder, and a reinstall must neither start over nor
// delete the kept labels at its first commit. It adopts only a checkpoint an
// authority row names, writing the folder's reference first, then the epoch
// fence the row recorded, then an empty journal and a head. Callers hold the
// writer lock; the hook path never adopts. It reports whether it adopted.
func (s *Store) adoptStore() (bool, error) {
	if hasAuthority(s.dir) {
		return false, nil
	}
	if s.withoutStore {
		return false, ErrDeferred
	}
	db, err := s.openDB(false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer db.Close()
	var tables int
	if err = db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('finops_authority','finops_checkpoint','finops_settings','finops_rates')").Scan(&tables); err != nil {
		return false, err
	}
	if tables != 4 {
		return false, nil
	}
	var ref checkpointRef
	var sequence, epoch, revision int64
	err = db.QueryRow("SELECT a.stamp, a.bytes, a.sequence, a.epoch, a.revision FROM finops_authority a JOIN finops_checkpoint c ON c.id=1 AND c.stamp=a.stamp WHERE a.id=1").Scan(&ref.Stamp, &ref.Bytes, &sequence, &epoch, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	st := newState()
	if _, _, err = readStoreCheckpoint(db, &st); err != nil || epoch < 1 || revision < 0 || sequence < 0 || uint64(epoch) > st.Head.Control.Epoch {
		// An authority row that names nothing readable is not history to keep.
		return false, nil
	}
	ref.Sequence = uint64(sequence)
	if err = s.writeRef(ref); err != nil {
		return false, err
	}
	b, err := json.Marshal(epochFence{Epoch: uint64(epoch), Revision: uint64(revision)})
	if err != nil {
		return false, err
	}
	if err = s.atomic("epoch.json", b); err != nil {
		return false, err
	}
	if err = s.atomic("journal.jsonl", nil); err != nil {
		return false, err
	}
	st.Head.CheckpointStamp = ref.Stamp
	st.Head.Offset, st.Head.LastStart = 0, 0
	return true, s.saveHead(st.Head)
}

func isMigrationBackup(name string) bool { return strings.HasPrefix(name, migrationBackupPrefix) }
