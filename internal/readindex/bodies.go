package readindex

import (
	"context"
	"database/sql"
	"errors"
)

// encodeTraceBlob is a trace row's stored line: the whole line when nothing
// was cut out of it, else its packed skeleton.
func encodeTraceBlob(skel []byte, refs []bodyRef) []byte {
	if len(refs) == 0 {
		return encodeLine(skel)
	}
	enc, _ := zstdCodec()
	return enc.EncodeAll(packSkeleton(skel, refs), []byte{codecZstdBodies})
}

// traceWriter holds one file transaction's prepared trace statements.
type traceWriter struct {
	insert, hasBody, putBody, putLink, hook *sql.Stmt
	search                                  *searchWriter
}

func newTraceWriter(tx *sql.Tx) (*traceWriter, error) {
	search, err := newSearchWriter(tx)
	if err != nil {
		return nil, err
	}
	w := &traceWriter{search: search}
	for _, s := range []struct {
		dst **sql.Stmt
		q   string
	}{
		{&w.insert, `INSERT OR IGNORE INTO trace(file_key, offset, ts_ns, session_id, run_id, source, lms, line, line_sha256, provider, session_ref, routing, session_context, link_invocation, link_launch, activity_version) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`},
		{&w.hasBody, `SELECT 1 FROM bodies WHERE hash=?`},
		{&w.putBody, `INSERT OR IGNORE INTO bodies(hash, data) VALUES(?, ?)`},
		{&w.putLink, `INSERT OR IGNORE INTO trace_bodies(trace_rowid, hash) VALUES(?, ?)`},
		{&w.hook, insertHookRecord},
	} {
		st, err := tx.Prepare(s.q)
		if err != nil {
			w.close()
			return nil, err
		}
		*s.dst = st
	}
	return w, nil
}

func (w *traceWriter) close() {
	for _, st := range []*sql.Stmt{w.insert, w.hasBody, w.putBody, w.putLink, w.hook} {
		if st != nil {
			st.Close()
		}
	}
	w.search.close()
}

// link stores the bodies of the trace row rowid, each compressed once, and
// links them to it.
func (w *traceWriter) link(rowid int64, refs []bodyRef, bodies [][]byte) error {
	for i, r := range refs {
		var one int
		err := w.hasBody.QueryRow(r.sum[:]).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = w.putBody.Exec(r.sum[:], encodeLine(bodies[i]))
		}
		if err != nil {
			return err
		}
		if _, err := w.putLink.Exec(rowid, r.sum[:]); err != nil {
			return err
		}
	}
	return nil
}

// decodeTraceBlobs decodes stored trace lines after their result set closed
// (the writer connection serves one statement at a time). A row that cannot
// be decoded reads as an empty line, which every trace reader already skips
// as unreadable.
func (d *DB) decodeTraceBlobs(blobs [][]byte) [][]byte {
	out := make([][]byte, len(blobs))
	for i, b := range blobs {
		line, err := decodeStored(context.Background(), d.sql, b)
		if err != nil {
			line = []byte{}
		}
		out[i] = line
	}
	return out
}

// collectBodies deletes every body no trace row links to.
func collectBodies(tx *sql.Tx) (int64, error) {
	res, err := tx.Exec(`DELETE FROM bodies WHERE NOT EXISTS (SELECT 1 FROM trace_bodies l WHERE l.hash = bodies.hash)`)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
