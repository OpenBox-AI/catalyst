package finops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var upgradeCoreAuthorityNames = []string{"epoch.json", "head.json", "checkpoint.json.gz", "journal.jsonl"}

func legacyUpgradeFixture(t *testing.T) (*Store, state) {
	t.Helper()
	home := t.TempDir()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(s.dir, 0700); err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2026, 11, 16, 1, 0, 0, 0, time.UTC) }

	st := newState()
	st.Head.Control.Version = 1
	st.Head.Control.Epoch = 7
	st.Head.Control.Revision = 3
	st.Head.Control.Settings.Enabled = true
	st.Head.Control.Settings.EnabledAt = time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)

	first := observation(st.Head.Control.Epoch, "legacy-checkpoint")
	first.ObservedAt = first.SourceTime
	firstTx := transaction{Kind: "observations", Observations: []Observation{first}}
	firstData, err := json.Marshal(firstTx)
	if err != nil {
		t.Fatal(err)
	}
	firstRecord := record{Version: 1, Sequence: 1, Data: firstData}
	firstRecord.Hash = recordHash(firstRecord)
	apply(&st, firstTx)
	st.Head.Sequence = firstRecord.Sequence
	st.Head.Hash = firstRecord.Hash

	checkpoint, err := checkpointBytes(st)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.atomic("checkpoint.json.gz", checkpoint); err != nil {
		t.Fatal(err)
	}

	second := observation(st.Head.Control.Epoch, "legacy-journal")
	second.SourceTime = second.SourceTime.Add(time.Second)
	second.ObservedAt = second.SourceTime
	secondTx := transaction{Kind: "observations", Observations: []Observation{second}}
	secondData, err := json.Marshal(secondTx)
	if err != nil {
		t.Fatal(err)
	}
	secondRecord := record{Version: 1, Sequence: 2, Previous: firstRecord.Hash, Data: secondData}
	secondRecord.Hash = recordHash(secondRecord)
	line, err := json.Marshal(secondRecord)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	if err = s.atomic("journal.jsonl", line); err != nil {
		t.Fatal(err)
	}
	apply(&st, secondTx)
	st.Head.Sequence = secondRecord.Sequence
	st.Head.Hash = secondRecord.Hash
	st.Head.Offset = int64(len(line))
	st.Head.LastStart = 0
	st.Head.CheckpointStamp = s.checkpointStamp()
	fence, err := json.Marshal(epochFence{Epoch: st.Head.Control.Epoch, Revision: st.Head.Control.Revision})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.atomic("epoch.json", fence); err != nil {
		t.Fatal(err)
	}
	if err = s.saveHead(st.Head); err != nil {
		t.Fatal(err)
	}

	reader := *s
	reader.readVersion = 1
	reader.verifyOnly = true
	loaded, err := reader.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if !sameHead(loaded.Head, st.Head) || len(loaded.Observations) != 2 {
		t.Fatalf("invalid legacy fixture: head=%+v observations=%d", loaded.Head, len(loaded.Observations))
	}
	return s, loaded
}

func authoritySnapshot(t *testing.T, s *Store, names []string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(s.dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out[name] = data
	}
	return out
}

func assertCurrentUpgradeState(t *testing.T, s *Store, want state) {
	t.Helper()
	got, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Head.Control.Version != StorageVersion || !samePosition(got.Head, want.Head) {
		t.Fatalf("position changed: got=%+v want=%+v", got.Head, want.Head)
	}
	if len(got.Observations) != len(want.Observations) {
		t.Fatalf("observations=%d want=%d", len(got.Observations), len(want.Observations))
	}
	journal, err := os.ReadFile(filepath.Join(s.dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(journal) != 0 || got.Head.Offset != 0 || got.Head.LastStart != 0 {
		t.Fatalf("upgrade did not converge: journal=%d offset=%d last_start=%d", len(journal), got.Head.Offset, got.Head.LastStart)
	}
	var persisted head
	raw, err := os.ReadFile(filepath.Join(s.dir, "head.json"))
	if err != nil || unseal(raw, &persisted) != nil || persisted.Control.Version != StorageVersion {
		t.Fatalf("invalid v2 head: %v %+v", err, persisted)
	}
	if _, err = s.readUpgradeBackup(); err != nil {
		t.Fatalf("missing verified upgrade backup: %v", err)
	}
}

func appendLegacyObservation(t *testing.T, s *Store, id string) state {
	t.Helper()
	reader := *s
	reader.readVersion = 1
	reader.verifyOnly = true
	st, err := reader.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	o := observation(st.Head.Control.Epoch, id)
	o.SourceTime = o.SourceTime.Add(2 * time.Second)
	o.ObservedAt = o.SourceTime
	tx := transaction{Kind: "observations", Observations: []Observation{o}}
	data, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}
	r := record{Version: 1, Sequence: st.Head.Sequence + 1, Previous: st.Head.Hash, Data: data}
	r.Hash = recordHash(r)
	line, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	line = append(line, '\n')
	f, err := os.OpenFile(filepath.Join(s.dir, "journal.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Write(line); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	apply(&st, tx)
	st.Head.Sequence = r.Sequence
	st.Head.Hash = r.Hash
	st.Head.LastStart = st.Head.Offset
	st.Head.Offset += int64(len(line))
	if err = s.saveHead(st.Head); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStorageUpgradeCrashBoundariesRetryToCanonicalV2(t *testing.T) {
	for _, boundary := range []string{"backup", "head_removed", "committed", "pruned", "head_saved"} {
		t.Run(boundary, func(t *testing.T) {
			s, legacy := legacyUpgradeFixture(t)
			injected := errors.New("injected upgrade interruption")
			s.upgradeStep = func(point string) error {
				if point == boundary {
					return injected
				}
				return nil
			}
			if err := s.UpgradeStorage(); !errors.Is(err, injected) {
				t.Fatalf("boundary %s returned %v", boundary, err)
			}
			s.upgradeStep = nil
			if err := s.UpgradeStorage(); err != nil {
				t.Fatal(err)
			}
			assertCurrentUpgradeState(t, s, legacy)
		})
	}
}

func TestStorageUpgradeMissingHeadUsesVerifiedChain(t *testing.T) {
	s, legacy := legacyUpgradeFixture(t)
	if err := os.Remove(filepath.Join(s.dir, "head.json")); err != nil {
		t.Fatal(err)
	}
	if err := s.UpgradeStorage(); err != nil {
		t.Fatal(err)
	}
	assertCurrentUpgradeState(t, s, legacy)
	backup, err := s.readUpgradeBackup()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := backup.Files["head.json"]; ok {
		t.Fatal("backup invented a missing legacy head")
	}
}

func legacyJobIndexUpgradeFixture(t *testing.T) (*Store, state) {
	t.Helper()
	s, st := legacyUpgradeFixture(t)
	claimed := s.now()
	txs := []transaction{
		{Kind: "job", Job: &Job{ID: "legacy-job", Epoch: st.Head.Control.Epoch, Provider: "codex", Project: "legacy-project", SessionID: "legacy-session", SessionRef: "legacy-ref", State: "failed", LastError: "provider_error", ClaimedAt: &claimed, NotBefore: claimed.Add(time.Minute)}},
		{Kind: "collection_complete", CollectionDone: "legacy-collection", At: claimed},
	}
	for _, tx := range txs {
		data, err := json.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		r := record{Version: 1, Sequence: st.Head.Sequence + 1, Previous: st.Head.Hash, Data: data}
		r.Hash = recordHash(r)
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		line = append(line, '\n')
		f, err := os.OpenFile(filepath.Join(s.dir, "journal.jsonl"), os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.Write(line)
		closeErr := f.Close()
		if writeErr != nil {
			t.Fatal(writeErr)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		apply(&st, tx)
		st.Head.LastStart = st.Head.Offset
		st.Head.Offset += int64(len(line))
		st.Head.Sequence, st.Head.Hash = r.Sequence, r.Hash
	}
	// The v1 cached head omitted these fields even though its journal retained them.
	legacy := st.Head
	legacy.Control.RecordedAt = time.Time{}
	legacy.Control.JobIndex = map[string]jobIndex{}
	for id, entry := range st.Head.Control.JobIndex {
		entry.NotBefore, entry.ClaimedAt, entry.LastError, entry.SessionRef = time.Time{}, nil, "", ""
		legacy.Control.JobIndex[id] = entry
	}
	legacy.Control.Collections = map[string]CollectionRequest{}
	if err := s.saveHead(legacy); err != nil {
		t.Fatal(err)
	}
	return s, st
}

func TestStorageUpgradeLegacyIndexPreservesJournalDetailsAndRollback(t *testing.T) {
	s, legacy := legacyJobIndexUpgradeFixture(t)
	before := authoritySnapshot(t, s, authorityNames)
	if err := s.UpgradeStorage(); err != nil {
		t.Fatal(err)
	}
	assertCurrentUpgradeState(t, s, legacy)
	upgraded, err := s.loadState(0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(upgraded.Head.Control.JobIndex, legacy.Head.Control.JobIndex) || !upgraded.Head.Control.RecordedAt.Equal(legacy.Head.Control.RecordedAt) {
		t.Fatal("upgrade lost journal-derived job details or recorded time")
	}
	if err = s.RestoreStorageUpgrade(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, authoritySnapshot(t, s, authorityNames)) {
		t.Fatal("rollback changed original authority bytes")
	}
}

func TestStorageUpgradeRejectsLegacyHeadChanges(t *testing.T) {
	for _, field := range []string{"position", "offset", "stamp", "settings", "job_state", "collections"} {
		t.Run(field, func(t *testing.T) {
			s, _ := legacyJobIndexUpgradeFixture(t)
			raw, err := s.read("head.json", 8<<20)
			var saved head
			if err != nil || unseal(raw, &saved) != nil {
				t.Fatal("invalid fixture head")
			}
			switch field {
			case "position":
				saved.Sequence++
			case "offset":
				saved.Offset++
			case "stamp":
				saved.CheckpointStamp = "different"
			case "settings":
				saved.Control.Settings.Suggestions = !saved.Control.Settings.Suggestions
			case "job_state":
				entry := saved.Control.JobIndex["legacy-job"]
				entry.State = "succeeded"
				saved.Control.JobIndex["legacy-job"] = entry
			case "collections":
				saved.Control.Collections = map[string]CollectionRequest{"extra": {ID: "extra"}}
			}
			if err = s.saveHead(saved); err != nil {
				t.Fatal(err)
			}
			before := authoritySnapshot(t, s, authorityNames)
			if err = s.UpgradeStorage(); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("changed %s accepted: %v", field, err)
			}
			if !reflect.DeepEqual(before, authoritySnapshot(t, s, authorityNames)) {
				t.Fatal("rejected upgrade changed authority")
			}
		})
	}
}

func TestStorageUpgradeRejectsIncompleteTailWithoutAuthorityChange(t *testing.T) {
	s, _ := legacyUpgradeFixture(t)
	f, err := os.OpenFile(filepath.Join(s.dir, "journal.jsonl"), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(`{"incomplete":`); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		t.Fatal(err)
	}
	before := authoritySnapshot(t, s, authorityNames)
	if err = s.UpgradeStorage(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("incomplete tail returned %v", err)
	}
	after := authoritySnapshot(t, s, authorityNames)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("upgrade changed authority while rejecting an incomplete tail")
	}
	if _, err = os.Stat(filepath.Join(s.dir, upgradeBackupName)); !os.IsNotExist(err) {
		t.Fatalf("upgrade backup created for invalid authority: %v", err)
	}
}

func TestStorageUpgradeRefreshesBackupAfterPrecommitV1Write(t *testing.T) {
	s, _ := legacyUpgradeFixture(t)
	stop := errors.New("stop after backup")
	s.upgradeStep = func(point string) error {
		if point == "backup" {
			return stop
		}
		return nil
	}
	if err := s.UpgradeStorage(); !errors.Is(err, stop) {
		t.Fatalf("precommit interruption returned %v", err)
	}
	latest := appendLegacyObservation(t, s, "legacy-late-writer")
	s.upgradeStep = nil
	if err := s.UpgradeStorage(); err != nil {
		t.Fatal(err)
	}
	assertCurrentUpgradeState(t, s, latest)
	matches, err := filepath.Glob(filepath.Join(s.dir, "upgrade-v1-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("preserved precommit backups=%d want=1", len(matches))
	}
}

func TestStorageUpgradeRollbackRestoresExactV1Authority(t *testing.T) {
	s, legacy := legacyUpgradeFixture(t)
	before := authoritySnapshot(t, s, authorityNames)
	if err := s.UpgradeStorage(); err != nil {
		t.Fatal(err)
	}
	if err := s.RestoreStorageUpgrade(); err != nil {
		t.Fatal(err)
	}
	after := authoritySnapshot(t, s, authorityNames)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("rollback did not restore exact v1 authority bytes")
	}
	reader := *s
	reader.readVersion = 1
	reader.verifyOnly = true
	got, err := reader.loadState(0)
	if err != nil || !samePosition(got.Head, legacy.Head) {
		t.Fatalf("restored v1 authority invalid: %v %+v", err, got.Head)
	}
}

func TestStorageUpgradeRollbackRefusesPostwriteClearAndCorruptArchive(t *testing.T) {
	t.Run("postwrite", func(t *testing.T) {
		s, _ := legacyUpgradeFixture(t)
		if err := s.UpgradeStorage(); err != nil {
			t.Fatal(err)
		}
		status, err := s.Status()
		if err != nil {
			t.Fatal(err)
		}
		o := observation(status.Epoch, "v2-post-upgrade")
		o.ObservedAt = o.SourceTime
		if err = s.Record(o); err != nil {
			t.Fatal(err)
		}
		before := authoritySnapshot(t, s, upgradeCoreAuthorityNames)
		if err = s.RestoreStorageUpgrade(); !errors.Is(err, ErrConflict) {
			t.Fatalf("postwrite rollback returned %v", err)
		}
		if after := authoritySnapshot(t, s, upgradeCoreAuthorityNames); !reflect.DeepEqual(before, after) {
			t.Fatal("refused postwrite rollback changed authority")
		}
	})

	t.Run("clear", func(t *testing.T) {
		s, _ := legacyUpgradeFixture(t)
		stop := errors.New("stop after backup")
		s.upgradeStep = func(point string) error {
			if point == "backup" {
				return stop
			}
			return nil
		}
		if err := s.UpgradeStorage(); !errors.Is(err, stop) {
			t.Fatalf("precommit interruption returned %v", err)
		}
		_ = appendLegacyObservation(t, s, "legacy-before-clear")
		s.upgradeStep = nil
		if err := s.UpgradeStorage(); err != nil {
			t.Fatal(err)
		}
		preserved, err := filepath.Glob(filepath.Join(s.dir, "upgrade-v1-*.json"))
		if err != nil || len(preserved) != 1 {
			t.Fatalf("preserved backups before clear=%d err=%v", len(preserved), err)
		}
		status, err := s.Status()
		if err != nil {
			t.Fatal(err)
		}
		cleared, err := s.Configure(SettingsRequest{OperationID: "clear-after-upgrade", Epoch: status.Epoch, ExpectedRevision: status.Revision, Clear: true})
		if err != nil {
			t.Fatal(err)
		}
		before := authoritySnapshot(t, s, upgradeCoreAuthorityNames)
		if err = s.RestoreStorageUpgrade(); err == nil {
			t.Fatal("rollback succeeded after clear removed the retained archive")
		}
		after := authoritySnapshot(t, s, upgradeCoreAuthorityNames)
		if !reflect.DeepEqual(before, after) {
			t.Fatal("refused clear rollback changed authority")
		}
		current, err := s.Status()
		if err != nil || current.Epoch != cleared.Epoch {
			t.Fatalf("clear fence changed: %v %+v", err, current)
		}
		remaining, err := filepath.Glob(filepath.Join(s.dir, "upgrade-v1*.json"))
		if err != nil || len(remaining) != 0 {
			t.Fatalf("clear retained upgrade backups: %v err=%v", remaining, err)
		}
	})

	t.Run("corrupt archive", func(t *testing.T) {
		s, _ := legacyUpgradeFixture(t)
		if err := s.UpgradeStorage(); err != nil {
			t.Fatal(err)
		}
		if err := s.atomic(upgradeBackupName, []byte(`{"hash":"bad","data":{}}`)); err != nil {
			t.Fatal(err)
		}
		before := authoritySnapshot(t, s, upgradeCoreAuthorityNames)
		if err := s.RestoreStorageUpgrade(); err == nil {
			t.Fatal("rollback accepted a corrupt archive")
		}
		if after := authoritySnapshot(t, s, upgradeCoreAuthorityNames); !reflect.DeepEqual(before, after) {
			t.Fatal("corrupt archive rejection changed authority")
		}
	})
}

func TestStorageUpgradeRejectsOriginalV1Binary(t *testing.T) {
	helper := os.Getenv("OPENBOX_FINOPS_V1_HELPER")
	if helper == "" {
		t.Skip("set OPENBOX_FINOPS_V1_HELPER to the helper built from git revision 75f434a")
	}
	s, _ := legacyUpgradeFixture(t)
	if err := s.UpgradeStorage(); err != nil {
		t.Fatal(err)
	}
	before := authoritySnapshot(t, s, upgradeCoreAuthorityNames)
	home := filepath.Dir(s.dir)
	for _, action := range []string{"status", "record", "maintain"} {
		t.Run(action, func(t *testing.T) {
			cmd := exec.Command(helper, action, home)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("v1 %s accepted v2 authority: %s", action, strings.TrimSpace(string(output)))
			}
			if after := authoritySnapshot(t, s, upgradeCoreAuthorityNames); !reflect.DeepEqual(before, after) {
				t.Fatalf("v1 %s changed core authority", action)
			}
		})
	}
}

func TestLegacyFixtureHasCheckpointAndJournalSuffix(t *testing.T) {
	s, st := legacyUpgradeFixture(t)
	checkpoint, err := s.read("checkpoint.json.gz", BudgetBytes)
	if err != nil {
		t.Fatal(err)
	}
	var checkpointState state
	if err = checkpointDecode(checkpoint, &checkpointState); err != nil {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(filepath.Join(s.dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if checkpointState.Head.Sequence != 1 || st.Head.Sequence != 2 || len(bytes.TrimSpace(journal)) == 0 {
		t.Fatalf("fixture is not checkpoint+suffix: checkpoint=%d head=%d journal=%d", checkpointState.Head.Sequence, st.Head.Sequence, len(journal))
	}
	if checkpointState.Head.Control.Version != 1 || st.Head.Control.Version != 1 {
		t.Fatalf("fixture storage version changed: checkpoint=%d head=%d", checkpointState.Head.Control.Version, st.Head.Control.Version)
	}
	if got := fmt.Sprint(st.Head.Control.Epoch); got != "7" {
		t.Fatalf("unexpected fixture epoch %s", got)
	}
}

func TestStorageUpgradePreservesOlderResetFence(t *testing.T) {
	for _, mode := range []string{"absent", "older", "equal"} {
		t.Run(mode, func(t *testing.T) {
			s, before := legacyUpgradeFixture(t)
			switch mode {
			case "absent":
				if err := os.Remove(filepath.Join(s.dir, "epoch.json")); err != nil {
					t.Fatal(err)
				}
			case "older":
				raw, _ := json.Marshal(epochFence{Epoch: before.Head.Control.Epoch - 1})
				if err := s.atomic("epoch.json", raw); err != nil {
					t.Fatal(err)
				}
			}
			physical := authoritySnapshot(t, s, authorityNames)
			if err := s.UpgradeStorage(); err != nil {
				t.Fatal(err)
			}
			assertCurrentUpgradeState(t, s, before)
			if err := s.RestoreStorageUpgrade(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(physical, authoritySnapshot(t, s, authorityNames)) {
				t.Fatal("rollback changed the original reset fence or authority")
			}
		})
	}
}

func TestStorageUpgradeRejectsNewerResetFence(t *testing.T) {
	s, before := legacyUpgradeFixture(t)
	raw, _ := json.Marshal(epochFence{Epoch: before.Head.Control.Epoch + 1})
	if err := s.atomic("epoch.json", raw); err != nil {
		t.Fatal(err)
	}
	physical := authoritySnapshot(t, s, authorityNames)
	if err := s.UpgradeStorage(); !errors.Is(err, ErrEpoch) {
		t.Fatalf("upgrade error = %v", err)
	}
	if !reflect.DeepEqual(physical, authoritySnapshot(t, s, authorityNames)) {
		t.Fatal("failed upgrade changed authority")
	}

	s, before = legacyUpgradeFixture(t)
	if err := s.UpgradeStorage(); err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(epochFence{Epoch: before.Head.Control.Epoch + 1})
	if err := s.atomic("epoch.json", raw); err != nil {
		t.Fatal(err)
	}
	physical = authoritySnapshot(t, s, authorityNames)
	if err := s.RestoreStorageUpgrade(); !errors.Is(err, ErrEpoch) {
		t.Fatalf("restore error = %v", err)
	}
	if !reflect.DeepEqual(physical, authoritySnapshot(t, s, authorityNames)) {
		t.Fatal("refused rollback changed authority")
	}
}
