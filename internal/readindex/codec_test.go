package readindex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCodecRoundTripsPlainLines(t *testing.T) {
	for _, line := range [][]byte{
		[]byte(`{}`),
		[]byte(`{"ts":"2026-11-11T12:00:00Z","msg":"héllo wörld 你好 🎉"}`),
		bytes.Repeat([]byte(`{"k":"v"},`), 10_000),
		{},
	} {
		blob := encodeLine(line)
		if blob[0] != codecZstd {
			t.Fatalf("codec byte = %d", blob[0])
		}
		got, err := decodeLine(blob)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, line) {
			t.Fatalf("round trip changed %q", line)
		}
	}
}

// bigString is a JSON string body longer than bodyMinBytes holding the bytes
// a scanner can trip on: escaped quotes and backslashes and multibyte text.
func bigString(seed string) string {
	var b strings.Builder
	for b.Len() <= bodyMinBytes+100 {
		b.WriteString(seed + ` "quoted" back\slash 你好 🎉 `)
	}
	raw, _ := json.Marshal(b.String())
	return string(raw)
}

func TestSplitBodiesIsByteIdentical(t *testing.T) {
	body := bigString("a")
	other := bigString("b")
	line := []byte(`{"short":"x\"y","req":` + body + `,"again":` + body + `,"other":` + other + `,"n":1,"tail":"\\"}`)
	skel, refs, bodies := splitBodies(line)
	if len(refs) != 3 || len(bodies) != 3 {
		t.Fatalf("refs = %d bodies = %d, want 3", len(refs), len(bodies))
	}
	if refs[0].sum != refs[1].sum || refs[0].sum == refs[2].sum {
		t.Fatal("identical bodies must share a hash and different ones must not")
	}
	if len(skel) >= len(line)-3*bodyMinBytes {
		t.Fatalf("skeleton kept the bodies: %d bytes", len(skel))
	}
	payload := packSkeleton(skel, refs)
	store := map[[32]byte][]byte{}
	for i, r := range refs {
		store[r.sum] = bodies[i]
	}
	got, err := unpackSkeleton(payload, func(sum [32]byte) ([]byte, error) {
		b, ok := store[sum]
		if !ok {
			return nil, fmt.Errorf("missing body")
		}
		return b, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, line) {
		t.Fatal("spliced line differs from the original")
	}
}

func TestSplitBodiesLeavesShortStrings(t *testing.T) {
	line := []byte(`{"a":"` + strings.Repeat("x", bodyMinBytes) + `","b":"\\\""}`)
	skel, refs, _ := splitBodies(line)
	if len(refs) != 0 || !bytes.Equal(skel, line) {
		t.Fatalf("a string of exactly bodyMinBytes moved: refs=%d", len(refs))
	}
	// An unterminated string is left alone.
	open := []byte(`{"a":"` + strings.Repeat("x", 2*bodyMinBytes))
	if _, refs, _ := splitBodies(open); len(refs) != 0 {
		t.Fatal("an unterminated string was cut")
	}
}

func TestDecodeCorruptBlobsNeverPanic(t *testing.T) {
	good := encodeLine([]byte(`{"a":1}`))
	cases := [][]byte{
		nil,
		{},
		{0},
		{99, 1, 2, 3},
		{codecZstd},
		{codecZstd, 0xff, 0xfe},
		good[:len(good)-2],
		append(append([]byte{}, good[:len(good)-1]...), good[len(good)-1]^0xff),
		{codecZstdBodies},
		append([]byte{codecZstdBodies}, compressRaw([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x01})...),
		append([]byte{codecZstdBodies}, compressRaw([]byte{1, 200})...),
	}
	r := rand.New(rand.NewSource(1))
	for range 200 {
		b := make([]byte, r.Intn(64))
		r.Read(b)
		cases = append(cases, b)
	}
	for _, blob := range cases {
		if _, err := decodeLine(blob); err == nil && len(blob) > 0 && blob[0] != codecZstd {
			t.Fatalf("blob %x decoded", blob)
		}
		_, _ = decodeStored(context.Background(), nil, blob)
	}
}

func TestTraceBodiesStoredOnceAndReadBackWhole(t *testing.T) {
	f := newFixture(t)
	body := bigString("model request")
	lines := []string{
		fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"openbox","session_id":"s1","stage":"relay","detail":{"request":%s}}`, testNow.Add(-2*time.Minute).Format(time.RFC3339Nano), body),
		fmt.Sprintf(`{"ts":%q,"pid":1,"proc":"openbox","session_id":"s1","stage":"relay","detail":{"request":%s,"note":"多字节"}}`, testNow.Add(-time.Minute).Format(time.RFC3339Nano), body),
		traceLine(testNow, "s1", "hook.in"),
	}
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"), strings.Join(lines, "\n")+"\n")
	f.ingest(t)
	if n := count(t, f.db, `SELECT COUNT(*) FROM bodies`); n != 1 {
		t.Fatalf("bodies = %d, want one shared body", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace_bodies`); n != 2 {
		t.Fatalf("links = %d, want 2", n)
	}
	if n := count(t, f.db, `SELECT COUNT(*) FROM trace WHERE length(line) > ?`, bodyMinBytes); n != 0 {
		t.Fatalf("%d trace rows still hold a body inline", n)
	}
	got, err := f.db.TraceLines(f.src.TraceDir, time.Time{}, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("lines = %d", len(got))
	}
	for i, l := range got {
		if string(l) != lines[i] {
			t.Fatalf("line %d differs from the file", i)
		}
	}
	rows, err := f.db.sql.Query(`SELECT line_sha256, line FROM trace ORDER BY ts_ns`)
	if err != nil {
		t.Fatal(err)
	}
	var sums []string
	for rows.Next() {
		var sum string
		var blob []byte
		if err := rows.Scan(&sum, &blob); err != nil {
			t.Fatal(err)
		}
		sums = append(sums, sum)
	}
	rows.Close()
	for i, l := range lines {
		if sums[i] != fmt.Sprintf("%x", sha256.Sum256([]byte(l))) {
			t.Fatalf("row %d digest does not match its line", i)
		}
	}
}

func TestCorruptStoredLineIsAnUnreadableRow(t *testing.T) {
	f := newFixture(t)
	appendFile(t, filepath.Join(f.src.TraceDir, "trace-2026-11-11.jsonl"),
		traceLine(testNow.Add(-time.Minute), "s1", "hook.in")+"\n"+traceLine(testNow, "s1", "hook.out")+"\n")
	appendN(t, f.storeDir, "s1", 0, 2, testNow.Add(-time.Hour))
	f.ingest(t)
	mustExec(t, f.db, `UPDATE trace SET line=x'02ffff' WHERE offset=0`)
	mustExec(t, f.db, `UPDATE findings SET line=x'01deadbeef' WHERE offset=0`)
	got, err := f.db.TraceLines(f.src.TraceDir, time.Time{}, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || len(got[0]) != 0 || len(got[1]) == 0 {
		t.Fatalf("corrupt row read as %q", got)
	}
	page, total, err := f.db.TracePage(f.src.TraceDir, TraceQuery{ID: "s1", AsOf: testNow}, 0, 10)
	if err != nil || total != 2 || len(page) != 2 {
		t.Fatalf("page = %d total = %d err = %v", len(page), total, err)
	}
	findings, err := f.db.FindingsSince(time.Time{})
	if err != nil || len(findings) != 2 || len(findings[0].Line) != 0 {
		t.Fatalf("findings = %v err = %v", findings, err)
	}
}

// A daemon keeps its encoders for life, so their memory must not grow with
// the number of CPU cores.
func TestEncoderKeepsOneSetOfBuffers(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(16))
	enc, err := newEncoder()
	if err != nil {
		t.Fatal(err)
	}
	raw := bytes.Repeat([]byte("a stored body longer than one block. "), 8<<10)
	out := make([]byte, 0, len(raw))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range 16 {
		enc.EncodeAll(raw, out)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 48<<20 {
		t.Fatalf("16 encodes allocated %d MiB, more than one encoder's buffers", n>>20)
	}
}
