package scanner

import (
	"encoding/binary"
	"testing"
)

func TestWindowsPeerPID(t *testing.T) {
	const pid = 0x1234abcd
	for _, tc := range []struct {
		name     string
		written  uint32
		reported uint32
		want     uint32
	}{
		{"complete", pid, 4, pid},
		{"kernel filled PID but reported zero bytes", pid, 0, pid},
		{"no bytes and no PID", 0, 0, 0},
		{"complete but zero PID", 0, 4, 0},
		{"partial PID", pid, 2, 0},
		{"oversized count", pid, 5, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output [4]byte
			binary.LittleEndian.PutUint32(output[:], tc.written)
			got, err := decodeWindowsPeerPID(output, tc.reported, 0)
			if got != tc.want || (err != nil) != (tc.want == 0) {
				t.Fatalf("got PID %d, error %v, want PID %d", got, err, tc.want)
			}
		})
	}
}

func TestWindowsScannerPeerMatchesTask(t *testing.T) {
	var output [4]byte
	binary.LittleEndian.PutUint32(output[:], 42)
	if _, err := decodeWindowsPeerPID(output, 4, 43); err == nil {
		t.Fatal("accepted a socket from a different process")
	}
	if pid, err := decodeWindowsPeerPID(output, 0, 42); err != nil || pid != 42 {
		t.Fatalf("matching peer: pid=%d err=%v", pid, err)
	}
}
