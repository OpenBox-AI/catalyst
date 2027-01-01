package readindex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"

	"github.com/klauspost/compress/zstd"
)

// A stored record line is one codec byte followed by its payload, so a row
// written by one version stays readable by the next:
//
//   - codecZstd: zstd(line).
//   - codecZstdBodies: zstd(header || skeleton), a trace line whose long JSON
//     strings were cut out into the bodies table. The header is
//     uvarint(n) then n times uvarint(gap) and a 32-byte SHA-256: each gap is
//     how far past the previous cut the next body is spliced back into the
//     skeleton. Splicing restores the line byte for byte, so its digest holds.
//   - codecZstdDict and codecZstdDictBodies (trace rows only): as the two
//     above, compressed with a dictionary trained on the store's own rows
//     (dictcodec.go).
const (
	codecZstd       byte = 1
	codecZstdBodies byte = 2
)

// bodyMinBytes is the length past which a JSON string inside a trace line is
// stored once in the bodies table instead of inside its row.
const bodyMinBytes = 4 << 10

// maxDecodedBytes bounds one decoded payload. An ingested trace line is at
// most maxTimelineLineBytes, so a frame claiming more is corrupt.
const maxDecodedBytes = 64 << 20

var errCorruptLine = errors.New("readindex: stored line is corrupt")

// newEncoder is a store encoder. It keeps one set of buffers: by default the
// library keeps a set for every CPU core and takes them in turn, so a daemon
// that ingests one line at a time holds tens of megabytes per core.
func newEncoder(opts ...zstd.EOption) (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, append([]zstd.EOption{zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1)}, opts...)...)
}

// The encoder and decoder are built on first use: hooks run this binary too,
// and never store a line.
var zstdCodec = sync.OnceValues(func() (*zstd.Encoder, *zstd.Decoder) {
	enc, err := newEncoder()
	if err != nil {
		panic(fmt.Sprintf("readindex: zstd encoder: %v", err)) // only on invalid options
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(maxDecodedBytes))
	if err != nil {
		panic(fmt.Sprintf("readindex: zstd decoder: %v", err))
	}
	return enc, dec
})

func compressRaw(raw []byte) []byte {
	enc, _ := zstdCodec()
	return enc.EncodeAll(raw, nil)
}

func decompressRaw(payload []byte) ([]byte, error) {
	_, dec := zstdCodec()
	out, err := dec.DecodeAll(payload, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCorruptLine, err)
	}
	return out, nil
}

// encodeLine stores a whole line under codecZstd.
func encodeLine(line []byte) []byte {
	enc, _ := zstdCodec()
	return enc.EncodeAll(line, []byte{codecZstd})
}

// decodeLine reads a codecZstd blob. A skeleton blob needs the bodies table:
// see decodeStored.
func decodeLine(blob []byte) ([]byte, error) {
	if len(blob) == 0 || blob[0] != codecZstd {
		return nil, errCorruptLine
	}
	return decompressRaw(blob[1:])
}

// bodyRef is one string cut out of a line: where in the skeleton it goes back
// and the SHA-256 of its raw bytes (between the quotes, still JSON-escaped).
type bodyRef struct {
	pos int
	sum [32]byte
}

// splitBodies cuts every JSON string longer than bodyMinBytes out of line,
// keeping its quotes in the skeleton. It scans raw bytes: a quote opens a
// string, a backslash escapes the next byte, a quote closes it. An
// unterminated string is left in place. bodies[i] aliases line.
func splitBodies(line []byte) (skel []byte, refs []bodyRef, bodies [][]byte) {
	inStr := false
	start, copied := 0, 0
	for i := 0; i < len(line); i++ {
		c := line[i]
		if !inStr {
			if c == '"' {
				inStr, start = true, i+1
			}
			continue
		}
		switch c {
		case '\\':
			i++
		case '"':
			inStr = false
			if i-start > bodyMinBytes {
				skel = append(skel, line[copied:start]...)
				refs = append(refs, bodyRef{pos: len(skel), sum: sha256.Sum256(line[start:i])})
				bodies = append(bodies, line[start:i])
				copied = i
			}
		}
	}
	if len(refs) == 0 {
		return line, nil, nil
	}
	return append(skel, line[copied:]...), refs, bodies
}

// packSkeleton is the uncompressed codecZstdBodies payload.
func packSkeleton(skel []byte, refs []bodyRef) []byte {
	out := binary.AppendUvarint(make([]byte, 0, len(skel)+len(refs)*40+10), uint64(len(refs)))
	prev := 0
	for _, r := range refs {
		out = binary.AppendUvarint(out, uint64(r.pos-prev))
		out = append(out, r.sum[:]...)
		prev = r.pos
	}
	return append(out, skel...)
}

// unpackSkeleton splices the bodies load returns back into a packed skeleton.
func unpackSkeleton(payload []byte, load func([32]byte) ([]byte, error)) ([]byte, error) {
	n, k := binary.Uvarint(payload)
	if k <= 0 || n > uint64(len(payload)/33) {
		return nil, errCorruptLine
	}
	payload = payload[k:]
	refs := make([]bodyRef, n)
	pos := uint64(0)
	for i := range refs {
		gap, k := binary.Uvarint(payload)
		if k <= 0 || len(payload) < k+32 {
			return nil, errCorruptLine
		}
		pos += gap
		if pos > uint64(len(payload)) {
			return nil, errCorruptLine
		}
		refs[i].pos = int(pos)
		copy(refs[i].sum[:], payload[k:k+32])
		payload = payload[k+32:]
	}
	skel := payload
	if len(refs) > 0 && refs[len(refs)-1].pos > len(skel) {
		return nil, errCorruptLine
	}
	out := make([]byte, 0, len(skel))
	prev := 0
	for _, r := range refs {
		body, err := load(r.sum)
		if err != nil {
			return nil, err
		}
		if sha256.Sum256(body) != r.sum {
			return nil, errCorruptLine
		}
		out = append(append(out, skel[prev:r.pos]...), body...)
		prev = r.pos
	}
	return append(out, skel[prev:]...), nil
}

// rowQuerier is what a body lookup needs: a *sql.DB, *sql.Tx or *sql.Conn.
type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// decodeStored decodes any stored line, loading the bodies a skeleton and the
// dictionary a frame names through q. A nil q reads only whole lines whose
// dictionary this process has already read. q must not have a result set
// open.
func decodeStored(ctx context.Context, q rowQuerier, blob []byte) ([]byte, error) {
	payload, err := storedPayload(ctx, q, blob)
	if err != nil || !hasBodies(blob) {
		return payload, err
	}
	if q == nil {
		return nil, errCorruptLine
	}
	return unpackSkeleton(payload, func(sum [32]byte) ([]byte, error) {
		var data []byte
		if err := q.QueryRowContext(ctx, `SELECT data FROM bodies WHERE hash=?`, sum[:]).Scan(&data); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errCorruptLine
			}
			return nil, err
		}
		return decodeLine(data)
	})
}

// storedLine decodes a whole-line blob for a reader whose contract skips an
// unreadable line: a corrupt blob reads as an empty line.
func storedLine(blob []byte) []byte {
	line, err := decodeLine(blob)
	if err != nil {
		return []byte{}
	}
	return line
}
