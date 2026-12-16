package finops

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestCollectionAndSuggestionsCannotBeSwitchedOff(t *testing.T) {
	s, status := enabledStore(t)
	if !status.Settings.Enabled || !status.Settings.Suggestions {
		t.Fatalf("a new store must report collection and suggestions on: %+v", status.Settings)
	}
	yes, no, days := true, false, 30
	for name, req := range map[string]SettingsRequest{
		"enabled off":     {OperationID: "pause", Enabled: &no},
		"suggestions off": {OperationID: "suggestions-off", Suggestions: &no},
	} {
		req.Epoch, req.ExpectedRevision = status.Epoch, status.Revision
		if _, err := s.Configure(req); !errors.Is(err, ErrAlwaysOn) || !errors.Is(err, ErrInvalid) {
			t.Fatalf("%s: Configure = %v; want ErrAlwaysOn wrapping ErrInvalid", name, err)
		}
	}
	retention := SettingsRequest{OperationID: "retention", Epoch: status.Epoch, ExpectedRevision: status.Revision, RetentionDays: &days}
	if _, err := s.Configure(retention); !errors.Is(err, ErrRetentionManaged) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("retention_days: Configure = %v; want ErrRetentionManaged wrapping ErrInvalid", err)
	}
	// Asking for what is already true is a no-op: no new epoch, sources kept.
	after, err := s.Configure(SettingsRequest{OperationID: "on", Epoch: status.Epoch, ExpectedRevision: status.Revision, Enabled: &yes, Suggestions: &yes})
	if err != nil {
		t.Fatal(err)
	}
	if after.Epoch != status.Epoch || !after.Settings.Enabled || !after.Settings.Suggestions {
		t.Fatalf("enabled/suggestions true changed state: before %+v after %+v", status, after)
	}
	if err = s.Record(observation(after.Epoch, "recorded")); err != nil {
		t.Fatal(err)
	}
	if err = s.Enqueue(Job{ID: "job", Epoch: after.Epoch, Provider: "claude-code", Project: "project", SessionID: "session", CorrectionRevision: after.Revision}); err != nil {
		t.Fatalf("suggestion job refused: %v", err)
	}
}

// A store written while collection or suggestions were off records new usage
// and queues suggestion jobs with no user action, whatever it persisted.
func TestUpgradedStoreThatWasOffRecordsAndQueuesSuggestions(t *testing.T) {
	now := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	for name, settings := range map[string]Settings{
		"never enabled":           {Enabled: false, Suggestions: false, RetentionDays: 90, BudgetBytes: BudgetBytes, Timezone: "UTC"},
		"paused, suggestions off": {Enabled: false, Suggestions: false, RetentionDays: 90, BudgetBytes: BudgetBytes, Timezone: "UTC", EnabledAt: now.AddDate(0, 0, -20)},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			s, err := Open(home, WithRetention(7, 400))
			if err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return now }
			persisted := newState()
			persisted.Head.Control.Epoch = 42
			persisted.Head.Control.Settings = settings
			writeAuthority(t, s, persisted)
			status, err := s.Status()
			if err != nil {
				t.Fatal(err)
			}
			if !status.Settings.Enabled || !status.Settings.Suggestions || status.Settings.RetentionDays != 7 {
				t.Fatalf("status settings = %+v; want enabled, suggestions, retention 7", status.Settings)
			}
			o := observation(status.Epoch, "current")
			o.SourceTime = now.Add(-time.Minute)
			if err = s.Record(o); err != nil {
				t.Fatalf("current usage dropped: %v", err)
			}
			if err = s.EnqueueCollection(CollectionRequest{ID: "prompt", Kind: "prompt", Epoch: status.Epoch, Provider: "claude-code", SessionID: "session", Checkout: filepath.Dir(s.dir), Context: "build the export", EvidencePolicy: "capture_permitted_nonprivate", ObservedAt: now}); err != nil {
				t.Fatalf("collection refused: %v", err)
			}
			if err = s.Enqueue(Job{ID: "job", Epoch: status.Epoch, Provider: "claude-code", Project: "project", SessionID: "session"}); err != nil {
				t.Fatalf("suggestion job refused: %v", err)
			}
			s.now = func() time.Time { return now.Add(3 * time.Second) }
			job, err := s.ClaimJob(DispatchKey("", "claude-code", "project", "session"), status.Epoch)
			if err != nil || job == nil {
				t.Fatalf("suggestion job not claimable: %+v %v", job, err)
			}
			if got := summary(t, s); got.Coding.Units != 1 {
				t.Fatalf("coding units = %d; want 1", got.Coding.Units)
			}
		})
	}
}

// writeAuthority replaces the store's authority with st, as an older binary
// would have left it.
func writeAuthority(t *testing.T, s *Store, st state) {
	t.Helper()
	if err := s.withLock(func() error { return writeLegacyCheckpoint(s, st) }); err != nil {
		t.Fatal(err)
	}
}
