package readindex

import (
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// lineFile is one append-only source file. Rows are keyed by the byte offset
// of their line in the uncompressed stream, plus the file's generation base,
// so a file gzipped in place keeps every key.
//
// A journal retired after its ingest (retire.go) leaves its rows and a
// retirement marker holding the end of the key space its generations used.
// When the same name is written again, the new file is a new generation: its
// rows are keyed from that base up, and a reset of the new file clears only
// keys at or past it, so the retired generations' rows are never touched.
type lineFile struct {
	source string // cursors.source
	path   string
	// base is added to every offset this file's rows are keyed by.
	base int64
	// clear deletes the rows this source stored at keys from on.
	clear func(tx *sql.Tx, from int64) error
	// row stores one complete line (without its newline) found at off.
	row func(tx *sql.Tx, off int64, line []byte) error
	// flush, when set, runs before each commit: it releases what row
	// prepared on the transaction ending.
	flush func()
	// deadline, for a trace file, is when the pass stops reading it and
	// leaves the rest for the next pass; zero gives the file a pass's
	// budget of its own (timeline_io.go).
	deadline time.Time
}

// clearRows deletes the rows of the file's current generation.
func (lf lineFile) clearRows(tx *sql.Tx) error { return lf.clear(tx, lf.base) }

// afterRow, when set by a test, runs after each row is stored and before its
// file's transaction commits: a panic there stands for a killed ingester.
var afterRow func(source string)

func (lf lineFile) store(tx *sql.Tx, off int64, line []byte) error {
	if err := lf.row(tx, lf.base+off, line); err != nil {
		return err
	}
	if afterRow != nil {
		afterRow(lf.source)
	}
	return nil
}

type cursor struct {
	inode, size, mtime, offset int64
	head                       string
}

// cursorsWithPrefix loads every stored cursor whose source starts with
// prefix, in one query.
func (d *DB) cursorsWithPrefix(prefix string) (map[string]cursor, error) {
	out := map[string]cursor{}
	err := scanRows(d.sql, `SELECT source, inode, size, mtime_ns, offset, head_hash FROM cursors WHERE substr(source, 1, ?) = ?`, func(r *sql.Rows) error {
		var src string
		var c cursor
		if err := r.Scan(&src, &c.inode, &c.size, &c.mtime, &c.offset, &c.head); err != nil {
			return err
		}
		out[src] = c
		return nil
	}, len(prefix), prefix)
	return out, err
}

// unchanged reports whether a regular file's stat matches its cursor, so it
// can be skipped without being opened. A symlink or anything else is not
// judged by its own stat: it goes through the open path.
func unchanged(fi os.FileInfo, cur cursor, have bool) bool {
	return have && fi != nil && fi.Mode().IsRegular() &&
		cur.inode == inodeOf(fi) && cur.size == fi.Size() && cur.mtime == fi.ModTime().UnixNano()
}

// retiredBases loads the generation base of every retired source whose name
// starts with prefix, in one query.
func (d *DB) retiredBases(prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	err := scanRows(d.sql, `SELECT source, base FROM retired_sources WHERE substr(source, 1, ?) = ?`, func(r *sql.Rows) error {
		var src string
		var base int64
		if err := r.Scan(&src, &base); err != nil {
			return err
		}
		out[src] = base
		return nil
	}, len(prefix), prefix)
	return out, err
}

// retireSource replaces a fully ingested source's cursor with its retirement
// marker: the next generation of the name keys its rows from the end of this
// one's.
func (d *DB) retireSource(source string, base int64, cur cursor) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT OR REPLACE INTO retired_sources(source, base) VALUES(?, ?)`, source, base+cur.offset); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM cursors WHERE source=?`, source); err != nil {
		return err
	}
	return tx.Commit()
}

// dropSource deletes a source's cursor and, when clear is set, its rows.
func (d *DB) dropSource(source string, clear func(tx *sql.Tx) error) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if clear != nil {
		if err := clear(tx); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`DELETE FROM cursors WHERE source=?`, source); err != nil {
		return err
	}
	return tx.Commit()
}

// ingestFile applies the cursor rules to one file, given its stored cursor
// (have is false when there is none):
//
//  1. An unchanged inode, size and mtime skips the file without reading it.
//  2. The first complete line's hash identifies the content. A different hash,
//     or content shorter than the stored offset, means the file was replaced:
//     its rows are rebuilt from offset 0. A new inode alone is not a reset.
//  3. Only complete lines are stored; a partial trailing line is read again
//     next time. Rows and the new cursor commit in one transaction.
//
// A read error (a truncated gzip stream, say) returns with the cursor untouched.
func (d *DB) ingestFile(lf lineFile, cur cursor, have bool) error {
	f, err := openSource(lf.path)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("readindex: %s is not a regular file", lf.path)
	}
	ino, size, mtime := inodeOf(fi), fi.Size(), fi.ModTime().UnixNano()
	if have && cur.inode == ino && cur.size == size && cur.mtime == mtime {
		return nil
	}
	gz := strings.HasSuffix(lf.path, ".gz")

	br, closeR, err := streamFrom(f, gz)
	if err != nil {
		return err
	}
	defer func() { closeR() }()
	first, err := br.ReadBytes('\n')
	if err == io.EOF {
		// No complete line yet. If rows exist, the file was cut short.
		if cur.offset > 0 {
			return d.dropSource(lf.source, lf.clearRows)
		}
		return nil
	}
	if err != nil {
		return err
	}
	sum := sha256.Sum256(first)
	head := hex.EncodeToString(sum[:])

	reset := !have || cur.head != head || cur.offset < int64(len(first))
	start := int64(0)
	pending := first // the first line still to store on a reset
	if !reset {
		pending = nil
		switch {
		case !gz && size < cur.offset:
			reset = true
		case !gz:
			if _, err := f.Seek(cur.offset, io.SeekStart); err != nil {
				return err
			}
			br = bufio.NewReaderSize(f, 64<<10)
			start = cur.offset
		default:
			n, err := io.CopyN(io.Discard, br, cur.offset-int64(len(first)))
			if err != nil && err != io.EOF {
				return err
			}
			if n < cur.offset-int64(len(first)) {
				reset = true
			} else {
				start = cur.offset
			}
		}
		if reset {
			// Shrunk: start over from the top.
			closeR()
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				return err
			}
			if br, closeR, err = streamFrom(f, gz); err != nil {
				return err
			}
		}
	}

	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if reset {
		if err := lf.clearRows(tx); err != nil {
			return err
		}
	}
	off := start
	if pending != nil {
		if err := lf.store(tx, 0, pending[:len(pending)-1]); err != nil {
			return err
		}
		off = int64(len(pending))
	}
	for {
		line, err := br.ReadBytes('\n')
		if err == io.EOF {
			break // a partial line waits for its newline
		}
		if err != nil {
			return err
		}
		if err := lf.store(tx, off, line[:len(line)-1]); err != nil {
			return err
		}
		off += int64(len(line))
	}
	if _, err := tx.Exec(`INSERT OR REPLACE INTO cursors(source, inode, size, mtime_ns, offset, head_hash) VALUES(?, ?, ?, ?, ?, ?)`,
		lf.source, ino, size, mtime, off, head); err != nil {
		return err
	}
	return tx.Commit()
}

// streamFrom reads f from its current position, decompressing when gz.
func streamFrom(f *os.File, gz bool) (*bufio.Reader, func(), error) {
	if !gz {
		return bufio.NewReaderSize(f, 64<<10), func() {}, nil
	}
	gr, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, err
	}
	return bufio.NewReaderSize(gr, 64<<10), func() { _ = gr.Close() }, nil
}
