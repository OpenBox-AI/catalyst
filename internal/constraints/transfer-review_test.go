package constraints

import (
	"bytes"
	"os"
	"testing"
	"time"
)

func TestTransferExpiryPreservesSpentAndTerminalStates(t *testing.T) {
	isolate(t)
	now := time.Now().UTC()
	previous := nowFn
	nowFn = func() time.Time { return now }
	t.Cleanup(func() { nowFn = previous })
	for _, status := range []string{"pending", "approved", "refused", "consumed", "uncertain", "completed"} {
		t.Run(status, func(t *testing.T) {
			scope := sc("expiry-" + status)
			deadline := now.Add(time.Minute)
			_, err := Update(scope, func(s *State) error {
				s.TransferReview = &TransferReview{Status: status, Binding: TransferBinding{Digest: "operation", Expires: deadline.UnixNano()}}
				if status == "approved" {
					s.TransferReview.Signature = "synthetic-signature"
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			check := func(want string) {
				t.Helper()
				s, err := Load(scope)
				if err != nil || s.TransferReview == nil || s.TransferReview.Status != want || want == "expired" && s.TransferReview.Signature != "" {
					t.Fatalf("expected %s after %s, err=%v", want, status, err)
				}
			}
			check(status)
			now = deadline
			want := status
			if status == "pending" || status == "approved" {
				want = "expired"
			}
			check(want)
			_, err = Update(scope, func(s *State) error {
				if s.TransferReview.Status != want {
					t.Errorf("writer saw %s, want %s", s.TransferReview.Status, want)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(statePath(t, scope))
			if err != nil || bytes.Contains(raw, []byte("synthetic-signature")) {
				t.Fatal("expired signature retained")
			}
			now = now.Add(-time.Second)
			check(want)
		})
	}
}

func TestTransferExpiryDuringUpdate(t *testing.T) {
	isolate(t)
	now := time.Now().UTC()
	previous := nowFn
	nowFn = func() time.Time { return now }
	t.Cleanup(func() { nowFn = previous })
	scope := sc("expiry-during-update")
	deadline := now.Add(time.Minute)
	result, err := Update(scope, func(s *State) error {
		s.TransferReview = &TransferReview{
			Status: "approved", Signature: "synthetic-signature",
			Binding: TransferBinding{Digest: "operation", Expires: deadline.UnixNano()},
		}
		now = deadline
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.TransferReview == nil || result.TransferReview.Status != "expired" || result.TransferReview.Signature != "" {
		t.Error("update returned a live review at its deadline")
	}
	raw, err := os.ReadFile(statePath(t, scope))
	if err != nil || bytes.Contains(raw, []byte("synthetic-signature")) {
		t.Fatalf("expired signature was not cleared on disk, err=%v", err)
	}
}

func TestClearKeepsOnlyUnresolvedTransferEvidence(t *testing.T) {
	for _, status := range []string{"pending", "approved", "refused", "expired", "consumed", "uncertain", "completed"} {
		t.Run(status, func(t *testing.T) {
			now := time.Now()
			binding := TransferBinding{Digest: "operation", Expires: now.Add(time.Minute).UnixNano()}
			s := State{TransferReview: &TransferReview{Binding: binding, Status: status, Signature: "synthetic-signature"}}
			resetOnClear(&s, now, true)
			if status == "consumed" || status == "uncertain" {
				want := TransferReview{Binding: binding, Status: status}
				if s.TransferReview == nil || *s.TransferReview != want {
					t.Fatal("clear must preserve only the unresolved binding and status")
				}
			} else if s.TransferReview != nil {
				t.Fatal("clear retained a review without an unresolved spend")
			}
		})
	}
}
