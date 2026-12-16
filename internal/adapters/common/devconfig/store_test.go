package devconfig

import (
	"testing"
	"time"
)

func TestRetentionStartDayRollsByWholeDays(t *testing.T) {
	now := time.Date(2026, 11, 8, 15, 30, 0, 0, time.FixedZone("ICT", 7*3600))
	// 2026-11-08 15:30 +07 is 08:30 UTC on the 8th: with 7 days, the 2nd
	// through the 8th are kept and the 1st is the day that left.
	if got, want := RetentionStartDay(now, 7), time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("start = %v, want %v", got, want)
	}
	if got, want := RetentionStartDay(now, 1), time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("one-day window starts %v, want %v", got, want)
	}
	if got, want := RetentionStartDay(now, 0), RetentionStartDay(now, DefaultRetentionDays); !got.Equal(want) {
		t.Fatalf("invalid window starts %v, want the default's %v", got, want)
	}
}
