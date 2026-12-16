package trace

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

const testSoftLimit = 1 << 30

func TestRetentionProjectionUsesUTCWindowAndStoreSize(t *testing.T) {
	now := time.Date(2026, 11, 16, 2, 0, 0, 0, time.FixedZone("ICT", 7*60*60))
	got := RetentionStatus(now, testRetainDays, StoreSize{}, testSoftLimit)
	if got.RetainDays != testRetainDays || got.BodyCapBytes != MaxBodyBytes || got.SoftLimitBytes != testSoftLimit {
		t.Fatalf("policy = %+v", got)
	}
	if got.EstimatedCutoff.Format(time.RFC3339) != "2026-11-09T00:00:00Z" || got.Availability != "missing" || got.SizePressure != "within_budget" {
		t.Fatalf("empty store = %+v", got)
	}
	got = RetentionStatus(now, testRetainDays, StoreSize{Bytes: 4096}, testSoftLimit)
	if got.Availability != "present" || got.SizePressure != "within_budget" || got.StoreBytes != 4096 || !got.PreservationAvailable {
		t.Fatalf("store under the soft limit = %+v", got)
	}
	got = RetentionStatus(now, testRetainDays, StoreSize{Bytes: testSoftLimit + 1}, testSoftLimit)
	if got.SizePressure != "over_budget" || got.Availability != "present" {
		t.Fatalf("store over the soft limit = %+v", got)
	}
	got = RetentionStatus(now, testRetainDays, StoreSize{Err: errors.New("denied")}, testSoftLimit)
	if got.Availability != "unknown" || got.SizePressure != "unknown" {
		t.Fatalf("unreadable store = %+v", got)
	}
}

// Size never removes a day inside the window, so the projection must not
// claim records can leave early or name a pruning budget.
func TestRetentionProjectionPromisesTheWholeWindow(t *testing.T) {
	now := time.Date(2026, 11, 16, 2, 0, 0, 0, time.UTC)
	raw, err := json.Marshal(RetentionStatus(now, 7, StoreSize{Bytes: testSoftLimit * 2}, testSoftLimit))
	if err != nil {
		t.Fatal(err)
	}
	for _, stale := range []string{"may_prune_earlier", "past_days_budget_bytes"} {
		if strings.Contains(string(raw), stale) {
			t.Fatalf("projection still carries %s: %s", stale, raw)
		}
	}
	for _, key := range []string{`"soft_limit_bytes":1073741824`, `"store_bytes":2147483648`} {
		if !strings.Contains(string(raw), key) {
			t.Fatalf("projection lacks %s: %s", key, raw)
		}
	}
}

func TestRetentionProjectionReportsConfiguredWindow(t *testing.T) {
	now := time.Date(2026, 11, 16, 2, 0, 0, 0, time.UTC)
	got := RetentionStatus(now, 30, StoreSize{}, testSoftLimit)
	if got.RetainDays != 30 || got.EstimatedCutoff.Format(time.DateOnly) != "2026-10-18" {
		t.Fatalf("30-day projection = %+v", got)
	}
	if start := RetentionWindowStart(now, 30); !start.Equal(got.EstimatedCutoff) {
		t.Fatalf("window start %v, projection cutoff %v", start, got.EstimatedCutoff)
	}
}
