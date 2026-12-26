package store

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestProofReferencesStayLocal(t *testing.T) {
	dir := t.TempDir()
	r := record("sess-proof", "proof.credential/read-private-key", fp1, "0123456789abcdef")
	if err := Append(dir, r.SessionRef, r); err != nil {
		t.Fatal(err)
	}
	r = record("sess-proof", "proof.credential/read-other-key", fp1, "1123456789abcdef")
	r.Command = strings.Repeat("x", MaxCommandBytes)
	for range MaxProofs {
		r.Proofs = append(r.Proofs, strings.Repeat("d", 64))
	}
	line, err := json.Marshal(r)
	if err != nil || len(line)+1 >= maxLine {
		t.Fatalf("record size %d: %v", len(line), err)
	}
	if err := Append(dir, r.SessionRef, r); err != nil {
		t.Fatal(err)
	}
	var sizes []int
	n, skipped, err := Drain(dir, r.SessionRef, func(got Record) error {
		sizes = append(sizes, len(got.Proofs))
		wire, err := json.Marshal(got.Safety)
		if bytes.Contains(wire, []byte(r.Proofs[0])) || bytes.Contains(wire, []byte("proofs")) || got.V != 1 {
			t.Error("local proof references escaped into the safety payload")
		}
		return err
	})
	if err != nil || skipped || n != 2 || sizes[0] != 0 || sizes[1] != MaxProofs {
		t.Fatalf("v1 drain: %v, %d: %v", sizes, n, err)
	}
	r.Proofs = append(r.Proofs, r.Proofs[0])
	if r.Validate() == nil {
		t.Fatal("accepted unbounded evidence")
	}
	r.Proofs = []string{"fixture text"}
	if r.Validate() == nil {
		t.Fatal("accepted non-digest evidence")
	}
}
