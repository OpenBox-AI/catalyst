package readindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/klauspost/compress/dict"
	"github.com/klauspost/compress/zstd"
)

// Trained zstd dictionaries. One trace row compressed on its own loses what
// whole-file gzip gets from the lines around it: the same keys, ids and
// shapes on every line. A dictionary trained on the store's own rows gives
// that back to each row, about halving the stored line and routing bytes.
//
// codec_dicts holds one dictionary per kind (dictTrace for trace lines,
// dictRouting for the routing column), trained once the store holds
// dictTrainRows trace rows, never deleted: a row names its dictionary in its
// zstd frame header, so every dictionary any row uses stays readable. A
// dictionary's id is derived from its content (dictID), so the process-wide
// registry can hold the dictionaries of several stores at once and a damaged
// one is refused rather than decoding garbage.
//
// Rows stored before the dictionaries existed are re-encoded by later ingest
// passes, newest first, recodeBatch rows per transaction within recodeBudget
// (meta.codec_recode_next is the highest rowid still to check), as the hook
// index backfill does. Re-encoding never changes a decoded line.
const (
	codecZstdDict       byte = 3 // zstd(line) with a store dictionary
	codecZstdDictBodies byte = 4 // as codecZstdBodies, with a store dictionary
)

const (
	dictTrace   = "trace"
	dictRouting = "routing"
)

const codecDictTable = `CREATE TABLE IF NOT EXISTS codec_dicts(id INTEGER PRIMARY KEY, kind TEXT NOT NULL UNIQUE, data BLOB NOT NULL)`

// dictTrainRows is how many trace rows the store holds before a pass trains
// its dictionaries; dictSampleRows is how many of them, spread over the
// table, they are trained on. Variables so a test can train small stores.
var (
	dictTrainRows  = 2000
	dictSampleRows = 1500
)

// dictMaxBytes bounds a dictionary.
const dictMaxBytes = 64 << 10

// recodeBatch is how many trace rows one re-encode transaction reads.
var recodeBatch = 512

// recodeBudget is how long one ingest pass spends re-encoding. Every pass
// re-encodes at least one batch.
const recodeBudget = 250 * time.Millisecond

const recodeKey = "codec_recode_next"

// dictRetryKey records, for a kind its samples could not train, the trace
// rowid past which training is tried again, so a pass does not retrain on
// every run.
func dictRetryKey(kind string) string { return "codec_dict_" + kind + "_retry" }

// zstd reserves dictionary ids below 2^15 and from 2^31.
const (
	dictIDMin   = 1 << 15
	dictIDRange = 1<<31 - dictIDMin
	dictMagic   = 0xEC30A437
)

// dictID is the id a dictionary must carry: derived from its content with
// the id field zeroed. It fails for anything that is not a zstd dictionary.
func dictID(data []byte) (uint32, error) {
	if len(data) < 8 || binary.LittleEndian.Uint32(data) != dictMagic {
		return 0, fmt.Errorf("readindex: not a zstd dictionary")
	}
	h := sha256.New()
	h.Write(data[:4])
	h.Write(make([]byte, 4))
	h.Write(data[8:])
	sum := h.Sum(nil)
	return dictIDMin + binary.LittleEndian.Uint32(sum)%dictIDRange, nil
}

// trainDict builds a dictionary from samples and stamps its content id.
func trainDict(samples [][]byte) (data []byte, err error) {
	defer func() {
		// The builder indexes its input with arithmetic that some sample
		// shapes overflow; that is an untrainable sample, not a crash.
		if r := recover(); r != nil {
			data, err = nil, fmt.Errorf("readindex: train dictionary: %v", r)
		}
	}()
	data, err = dict.BuildZstdDict(samples, dict.Options{MaxDictSize: dictMaxBytes, HashBytes: 6, ZstdDictID: dictIDMin, ZstdLevel: zstd.SpeedDefault})
	if err != nil {
		return nil, fmt.Errorf("readindex: train dictionary: %w", err)
	}
	id, err := dictID(data)
	if err != nil {
		return nil, err
	}
	binary.LittleEndian.PutUint32(data[4:], id)
	return data, nil
}

// codecDict is one registered dictionary, with its coders built on first use.
type codecDict struct {
	id   uint32
	data []byte
	enc  func() (*zstd.Encoder, error)
	dec  func() (*zstd.Decoder, error)
}

// dictRegistry holds every dictionary this process has read, by id.
var dictRegistry = struct {
	mu sync.Mutex
	m  map[uint32]*codecDict
}{m: map[uint32]*codecDict{}}

// registerDict checks data's id against its content and returns the
// registered dictionary for it.
func registerDict(data []byte) (*codecDict, error) {
	want, err := dictID(data)
	if err != nil {
		return nil, err
	}
	if got := binary.LittleEndian.Uint32(data[4:]); got != want {
		return nil, fmt.Errorf("readindex: dictionary %d does not match its content (%d)", got, want)
	}
	dictRegistry.mu.Lock()
	defer dictRegistry.mu.Unlock()
	if d, ok := dictRegistry.m[want]; ok {
		return d, nil
	}
	if _, err := zstd.InspectDictionary(data); err != nil {
		return nil, fmt.Errorf("readindex: dictionary %d: %w", want, err)
	}
	data = bytes.Clone(data)
	d := &codecDict{
		id:   want,
		data: data,
		enc: sync.OnceValues(func() (*zstd.Encoder, error) {
			return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderDict(data))
		}),
		dec: sync.OnceValues(func() (*zstd.Decoder, error) {
			return zstd.NewReader(nil, zstd.WithDecoderDicts(data), zstd.WithDecoderMaxMemory(maxDecodedBytes))
		}),
	}
	dictRegistry.m[want] = d
	return d, nil
}

// encode is codec followed by payload compressed with the dictionary.
func (d *codecDict) encode(codec byte, payload []byte) []byte {
	enc, err := d.enc()
	if err != nil {
		// The dictionary loaded once already (registerDict), so this cannot
		// fail; a plain frame still decodes under the same codec.
		e, _ := zstdCodec()
		return e.EncodeAll(payload, []byte{codec})
	}
	return enc.EncodeAll(payload, []byte{codec})
}

// lookupDict returns the registered dictionary id, reading it from q's store
// when this process has not seen it. q must not have a result set open.
func lookupDict(ctx context.Context, q rowQuerier, id uint32) (*codecDict, error) {
	dictRegistry.mu.Lock()
	d, ok := dictRegistry.m[id]
	dictRegistry.mu.Unlock()
	if ok {
		return d, nil
	}
	if q == nil {
		return nil, errCorruptLine
	}
	var data []byte
	if err := q.QueryRowContext(ctx, `SELECT data FROM codec_dicts WHERE id=?`, int64(id)).Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errCorruptLine
		}
		return nil, err
	}
	d, err := registerDict(data)
	if err != nil || d.id != id {
		return nil, errCorruptLine
	}
	return d, nil
}

// decodeDictFrame decodes a zstd frame that may name a store dictionary.
func decodeDictFrame(ctx context.Context, q rowQuerier, frame []byte) ([]byte, error) {
	var h zstd.Header
	if err := h.Decode(frame); err != nil {
		return nil, fmt.Errorf("%w: %v", errCorruptLine, err)
	}
	if h.DictionaryID == 0 {
		return decompressRaw(frame)
	}
	d, err := lookupDict(ctx, q, h.DictionaryID)
	if err != nil {
		return nil, err
	}
	dec, err := d.dec()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCorruptLine, err)
	}
	out, err := dec.DecodeAll(frame, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCorruptLine, err)
	}
	return out, nil
}

// hasBodies reports whether a stored trace line had long strings cut out
// into the bodies table.
func hasBodies(blob []byte) bool {
	return len(blob) > 0 && (blob[0] == codecZstdBodies || blob[0] == codecZstdDictBodies)
}

// storedPayload decompresses any stored trace line to its payload: the line,
// or for a line with bodies its packed skeleton.
func storedPayload(ctx context.Context, q rowQuerier, blob []byte) ([]byte, error) {
	if len(blob) == 0 {
		return nil, errCorruptLine
	}
	switch blob[0] {
	case codecZstd, codecZstdBodies:
		return decompressRaw(blob[1:])
	case codecZstdDict, codecZstdDictBodies:
		return decodeDictFrame(ctx, q, blob[1:])
	}
	return nil, errCorruptLine
}

// traceCodec is what one ingest pass encodes trace rows with: the store's
// dictionaries, or none before they are trained.
type traceCodec struct {
	line, routing *codecDict
}

// loadTraceCodec reads the store's dictionaries.
func loadTraceCodec(q querier) (traceCodec, error) {
	var c traceCodec
	err := scanRows(q, `SELECT kind, data FROM codec_dicts WHERE kind IN (?, ?)`, func(r *sql.Rows) error {
		var kind string
		var data []byte
		if err := r.Scan(&kind, &data); err != nil {
			return err
		}
		d, err := registerDict(data)
		if err != nil {
			return err
		}
		if kind == dictTrace {
			c.line = d
		} else {
			c.routing = d
		}
		return nil
	}, dictTrace, dictRouting)
	return c, wrap(err)
}

// blob is a trace row's stored line.
func (c traceCodec) blob(skel []byte, refs []bodyRef) []byte {
	if c.line == nil {
		return encodeTraceBlob(skel, refs)
	}
	if len(refs) == 0 {
		return c.line.encode(codecZstdDict, skel)
	}
	return c.line.encode(codecZstdDictBodies, packSkeleton(skel, refs))
}

// routingBlob is a row's stored routing: its JSON, or that compressed with
// the routing dictionary when that is shorter. JSON starts with '{', never a
// codec byte.
func (c traceCodec) routingBlob(envelope []byte) []byte {
	if c.routing == nil {
		return envelope
	}
	if b := c.routing.encode(codecZstdDict, envelope); len(b) < len(envelope) {
		return b
	}
	return envelope
}

// decodeRouting reads a stored routing column.
func decodeRouting(ctx context.Context, q rowQuerier, b []byte) ([]byte, error) {
	if len(b) > 0 && b[0] == codecZstdDict {
		return decodeDictFrame(ctx, q, b[1:])
	}
	return b, nil
}

// trainDicts trains every dictionary kind the store lacks from a sample of
// its trace rows, once it holds dictTrainRows of them, and marks the rows
// stored before for re-encoding. A kind whose samples train nothing is tried
// again once the trace has doubled.
func (d *DB) trainDicts() error {
	var maxRowid, rows int64
	if err := d.sql.QueryRow(`SELECT COALESCE(MAX(rowid), 0), (SELECT COUNT(*) FROM (SELECT 1 FROM trace LIMIT ?)) FROM trace`, dictTrainRows).Scan(&maxRowid, &rows); err != nil {
		return wrap(err)
	}
	if rows < int64(dictTrainRows) {
		return nil
	}
	have := map[string]bool{}
	if err := scanRows(d.sql, `SELECT kind FROM codec_dicts`, func(r *sql.Rows) error {
		var kind string
		if err := r.Scan(&kind); err != nil {
			return err
		}
		have[kind] = true
		return nil
	}); err != nil {
		return wrap(err)
	}
	var kinds []string
	for _, kind := range []string{dictTrace, dictRouting} {
		if have[kind] {
			continue
		}
		var retry string
		err := d.sql.QueryRow(`SELECT value FROM meta WHERE key=?`, dictRetryKey(kind)).Scan(&retry)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return wrap(err)
		}
		if n, perr := strconv.ParseInt(retry, 10, 64); err == nil && perr == nil && maxRowid < n {
			continue
		}
		kinds = append(kinds, kind)
	}
	if len(kinds) == 0 {
		return nil
	}
	lines, routings, err := d.dictSamples(maxRowid)
	if err != nil {
		return err
	}
	trained := map[string][]byte{}
	for _, kind := range kinds {
		samples := lines
		if kind == dictRouting {
			samples = routings
		}
		if data, err := trainDict(samples); err == nil {
			trained[kind] = data
		}
	}
	tx, err := d.sql.Begin()
	if err != nil {
		return wrap(err)
	}
	defer tx.Rollback()
	for _, kind := range kinds {
		data, ok := trained[kind]
		if !ok {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, dictRetryKey(kind), strconv.FormatInt(2*maxRowid, 10)); err != nil {
				return wrap(err)
			}
			continue
		}
		id, err := dictID(data)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO codec_dicts(id, kind, data) VALUES(?, ?, ?)`, int64(id), kind, data); err != nil {
			return wrap(err)
		}
		if _, err := tx.Exec(`DELETE FROM meta WHERE key=?`, dictRetryKey(kind)); err != nil {
			return wrap(err)
		}
	}
	if len(trained) > 0 {
		// Every row stored so far may need the new dictionary; a recode
		// already under way restarts from the top.
		if _, err := tx.Exec(`INSERT OR REPLACE INTO meta(key, value) VALUES(?, ?)`, recodeKey, strconv.FormatInt(maxRowid, 10)); err != nil {
			return wrap(err)
		}
	}
	return wrap(tx.Commit())
}

// dictSamples reads up to dictSampleRows trace rows spread evenly over
// rowids up to maxRowid: their line payloads and their routing JSON.
func (d *DB) dictSamples(maxRowid int64) (lines, routings [][]byte, err error) {
	step := max(1, maxRowid/int64(dictSampleRows))
	type sample struct{ line, routing []byte }
	var rows []sample
	if err := scanRows(d.sql, `SELECT line, routing FROM trace WHERE rowid % ? = 0 LIMIT ?`, func(r *sql.Rows) error {
		var s sample
		if err := r.Scan(&s.line, &s.routing); err != nil {
			return err
		}
		rows = append(rows, s)
		return nil
	}, step, dictSampleRows); err != nil {
		return nil, nil, wrap(err)
	}
	ctx := context.Background()
	for _, s := range rows {
		if p, err := storedPayload(ctx, d.sql, s.line); err == nil {
			lines = append(lines, p)
		}
		// The builder learns nothing from an input under 8 bytes ("{}").
		if r, err := decodeRouting(ctx, d.sql, s.routing); err == nil && len(r) >= 8 {
			routings = append(routings, r)
		}
	}
	return lines, routings, nil
}

// recodeNext is the highest trace rowid the re-encode has still to check,
// and whether one is pending.
func recodeNext(q interface {
	QueryRow(query string, args ...any) *sql.Row
}) (int64, bool, error) {
	var v string
	err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, recodeKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, wrap(err)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, false, wrap(err)
	}
	return n, true, nil
}

// recode re-encodes trace rows down from the marker with the store's
// dictionaries, one batch per transaction, until none is left (done) or
// deadline passes; it always re-encodes one batch. Only the ingester runs it,
// under the ingest lock.
func (d *DB) recode(deadline time.Time) (done bool, err error) {
	for {
		finished, err := d.recodeBatch()
		if err != nil || finished {
			return finished, err
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
	}
}

func (d *DB) recodeBatch() (done bool, err error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return false, wrap(err)
	}
	defer tx.Rollback()
	next, pending, err := recodeNext(tx)
	if err != nil || !pending {
		return !pending, err
	}
	codec, err := loadTraceCodec(tx)
	if err != nil {
		return false, err
	}
	type stored struct {
		rowid         int64
		line, routing []byte
	}
	var batch []stored
	err = scanRows(tx, `SELECT rowid, line, routing FROM trace WHERE rowid<=? ORDER BY rowid DESC LIMIT ?`, func(r *sql.Rows) error {
		var s stored
		if err := r.Scan(&s.rowid, &s.line, &s.routing); err != nil {
			return err
		}
		batch = append(batch, s)
		return nil
	}, next, recodeBatch)
	if err != nil {
		return false, wrap(err)
	}
	update, err := tx.Prepare(`UPDATE trace SET line=?, routing=? WHERE rowid=?`)
	if err != nil {
		return false, wrap(err)
	}
	defer update.Close()
	for _, s := range batch {
		line, routing := s.line, s.routing
		if codec.line != nil && len(line) > 0 && (line[0] == codecZstd || line[0] == codecZstdBodies) {
			// A row that does not decode is left as it is: re-encoding must
			// never turn an unreadable row into a different one.
			if p, err := decompressRaw(line[1:]); err == nil {
				line = codec.line.encode(line[0]+codecZstdDict-codecZstd, p)
			}
		}
		if len(routing) > 0 && routing[0] == '{' {
			routing = codec.routingBlob(routing)
		}
		if bytes.Equal(line, s.line) && bytes.Equal(routing, s.routing) {
			continue
		}
		if _, err := update.Exec(line, routing, s.rowid); err != nil {
			return false, wrap(err)
		}
	}
	done = len(batch) < recodeBatch
	if done {
		_, err = tx.Exec(`DELETE FROM meta WHERE key=?`, recodeKey)
	} else {
		_, err = tx.Exec(`UPDATE meta SET value=? WHERE key=?`, strconv.FormatInt(batch[len(batch)-1].rowid-1, 10), recodeKey)
	}
	if err != nil {
		return false, wrap(err)
	}
	return done, wrap(tx.Commit())
}

// continueCodec trains the store's dictionaries when due and re-encodes
// within one pass's budget.
func (d *DB) continueCodec() error {
	if err := d.trainDicts(); err != nil {
		return err
	}
	if _, pending, err := recodeNext(d.sql); err != nil || !pending {
		return err
	}
	_, err := d.recode(time.Now().Add(recodeBudget))
	return err
}
