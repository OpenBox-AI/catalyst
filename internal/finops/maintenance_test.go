package finops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// An interrupted maintenance pass leaves either the raw detail or its
// aggregates, never both, and a retry never counts a unit twice.
func TestCheckpointCrashRecoveryAndRetention(t *testing.T) {
	for _, boundary := range []string{"verified", "committed", "renamed", "pruned", "complete"} {
		t.Run(boundary, func(t *testing.T) {
			s, status := enabledStore(t)
			o := observation(status.Epoch, "old")
			if err := s.Record(o); err != nil {
				t.Fatal(err)
			}
			now := s.now().AddDate(0, 0, 91)
			recent := observation(status.Epoch, "recent")
			recent.SourceTime = now
			if err := recordAt(s, recent); err != nil {
				t.Fatal(err)
			}
			s.maintenanceStep = func(point string) error {
				if point == boundary {
					return errors.New("interrupted")
				}
				return nil
			}
			err := s.Maintain(now)
			if boundary == "complete" && err != nil {
				t.Fatal(err)
			}
			s.maintenanceStep = nil
			reopened, err := Open(filepath.Dir(s.dir))
			if err != nil {
				t.Fatal(err)
			}
			check := func(stage string, raw int) {
				t.Helper()
				got := summary(t, reopened)
				if got.Coding.Units != 2 || got.Coding.Tokens.Total == nil || *got.Coding.Tokens.Total != 38 {
					t.Fatalf("%s: boundary=%s coding=%+v; want 2 units, 38 tokens", stage, boundary, got.Coding)
				}
				if got.Partial {
					t.Fatalf("%s: folding detail into aggregates marked the summary partial", stage)
				}
				st, err := reopened.Status()
				if err != nil || st.Observations != raw {
					t.Fatalf("%s: raw observations = %d (%v); want %d", stage, st.Observations, err, raw)
				}
			}
			raw := 1
			// Until checkpoint.ref names the committed row, the journal it
			// would have replaced is still authority.
			if boundary == "verified" || boundary == "committed" {
				raw = 2
			}
			check("after interruption", raw)
			for _, pass := range []string{"retry", "second retry"} {
				if err = reopened.Maintain(now); err != nil {
					t.Fatal(err)
				}
				check(pass, 1)
			}
		})
	}
}

// Transfer checkpoints omit the source machine's jobs. After restore, journal
// replay must still load jobs queued on the destination.
func TestMaintainReplaysJobsAfterTransferCheckpoint(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "before-transfer")); err != nil {
		t.Fatal(err)
	}
	job := Job{ID: "after-transfer", Epoch: status.Epoch, State: "pending", CreatedAt: s.now()}
	if err := s.withLock(func() error {
		st, err := s.loadState(0)
		if err != nil {
			return err
		}
		if err = s.commitTransferCheckpoint(st); err != nil {
			return err
		}
		h, err := s.loadHead()
		if err != nil {
			return err
		}
		_, err = s.append(h, transaction{Kind: "job", Job: &job})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.Maintain(s.now()); err != nil {
		t.Fatal(err)
	}
	st, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Jobs) != 1 || st.Jobs[job.ID].State != job.State {
		t.Fatalf("expected replayed pending job, got %+v", st.Jobs)
	}
	if _, ok := st.Observations["before-transfer"]; !ok {
		t.Fatal("replay lost checkpointed usage")
	}
}

// Maintenance commits in one store transaction and leaves no backup file; a
// backup.json.gz an older binary's interrupted pass left still restores.
func TestVerifiedBackupRestoreAndClearRemoval(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "old")); err != nil {
		t.Fatal(err)
	}
	s.maintenanceStep = func(string) error { return errors.New("stop") }
	if err := s.Maintain(s.now().AddDate(0, 0, 91)); err == nil {
		t.Fatal("expected interruption")
	}
	s.maintenanceStep = nil
	if _, err := os.Stat(filepath.Join(s.dir, "backup.json.gz")); !os.IsNotExist(err) {
		t.Fatal("maintenance wrote a backup file")
	}
	err := s.withLock(func() error {
		st, e := s.loadState(0)
		if e != nil {
			return e
		}
		b, e := checkpointBytes(st)
		if e != nil {
			return e
		}
		return s.atomic("backup.json.gz", b)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RestoreBackup(); err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.Units != 1 {
		t.Fatal("restore lost usage")
	}
	_, err = s.Configure(SettingsRequest{OperationID: "clear", Epoch: status.Epoch, ExpectedRevision: status.Revision, Clear: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(s.dir, "backup.json.gz")); !os.IsNotExist(err) {
		t.Fatal("clear retained backup")
	}
}
func TestStoreRejectsSymlinksAndUnsupportedCheckpoint(t *testing.T) {
	home := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(home, "finops")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(home); !errors.Is(err, ErrUnavailable) {
		t.Fatal("symlink accepted")
	}
	s, status := enabledStore(t)
	_ = status
	st := newState()
	st.Head.Control.Version = StorageVersion + 1
	b, _ := checkpointBytes(st)
	if err := s.atomic("checkpoint.json.gz", b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Status(); !errors.Is(err, ErrSchema) {
		t.Fatalf("downgrade did not refuse: %v", err)
	}
}
func TestCalendarDSTAndHalfOpenBoundaries(t *testing.T) {
	s, status := enabledStore(t)
	o := observation(status.Epoch, "one")
	o.SourceTime = time.Date(2026, 11, 16, 7, 59, 59, 0, time.UTC)
	if err := recordAt(s, o); err != nil {
		t.Fatal(err)
	}
	o.ID = "two"
	o.CanonicalID = "two"
	o.SourceTime = time.Date(2026, 11, 16, 8, 0, 0, 0, time.UTC)
	if err := recordAt(s, o); err != nil {
		t.Fatal(err)
	}
	result, err := s.Summary(Query{Timezone: "America/Los_Angeles", GroupBy: "day"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Groups) != 2 || result.Groups[0].Key != "2026-11-15" || result.Groups[1].Key != "2026-11-16" {
		t.Fatalf("buckets %+v", result.Groups)
	}
	end := o.SourceTime
	result, err = s.Summary(Query{End: &end})
	if err != nil || result.Coding.Units != 1 {
		t.Fatal("half-open range wrong")
	}
}
func TestStorageThresholdsAndCapacityPause(t *testing.T) {
	s, status := enabledStore(t)
	padding := filepath.Join(s.dir, "capacity-fixture")
	for _, percent := range []int64{50, 80, 100} {
		f, err := os.OpenFile(padding, os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.Truncate(BudgetBytes * percent / 100); err != nil {
			t.Fatal(err)
		}
		f.Close()
		got, err := s.Status()
		if err != nil {
			t.Fatal(err)
		}
		if !got.MaintenanceDue {
			t.Fatal("50% planning threshold absent")
		}
		if percent >= 80 && !got.CapacityWarning {
			t.Fatal("80% warning absent")
		}
		if percent == 100 {
			if err = s.Record(observation(status.Epoch, "full")); !errors.Is(err, ErrCapacity) {
				t.Fatalf("capacity allowed write: %v", err)
			}
		}
	}
	if err := os.Remove(padding); err != nil {
		t.Fatal(err)
	}
}
func TestClearWaitsForProjectionReader(t *testing.T) {
	s, status := enabledStore(t)
	if err := s.Record(observation(status.Epoch, "one")); err != nil {
		t.Fatal(err)
	}
	v, err := s.projection(Query{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, e := s.Configure(SettingsRequest{OperationID: "clear-reader", Epoch: status.Epoch, ExpectedRevision: status.Revision, Clear: true})
		done <- e
	}()
	select {
	case err := <-done:
		t.Fatalf("clear raced reader: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	v.close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := summary(t, s); got.Coding.Units != 0 {
		t.Fatal("cleared projection returned old history")
	}
}
