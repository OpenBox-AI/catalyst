package trace

import "time"

// RetentionProjection describes the local data retention policy and the
// local store's size. Data rolls by whole UTC days: the store keeps today and
// the days before it inside the window, and size never removes a day early.
// Past the soft limit the developer is warned and nothing is deleted.
type RetentionProjection struct {
	RetainDays      int       `json:"retain_days"`
	WindowBasis     string    `json:"window_basis"`
	EstimatedCutoff time.Time `json:"estimated_cutoff"`
	BodyCapBytes    int       `json:"body_cap_bytes"`
	// SoftLimitBytes is the store size past which status and doctor warn.
	SoftLimitBytes int64 `json:"soft_limit_bytes"`
	// StoreBytes is the store's size on disk; zero when it is unknown.
	StoreBytes int64 `json:"store_bytes"`
	// SizePressure is over_budget past the soft limit, else within_budget;
	// unknown when the size could not be read.
	SizePressure string `json:"size_pressure"`
	// Availability is present when the store holds data, missing when it
	// does not exist yet, unknown when its size could not be read.
	Availability          string `json:"availability"`
	PreservationAvailable bool   `json:"preservation_available"`
}

// StoreSize is the local store's size on disk and the error reading it.
type StoreSize struct {
	Bytes int64
	Err   error
}

// RetentionStatus projects a retainDays window at now over a store of the
// given size against softLimit. It reads nothing itself.
func RetentionStatus(now time.Time, retainDays int, size StoreSize, softLimit int64) RetentionProjection {
	p := RetentionProjection{RetainDays: max(retainDays, 1), WindowBasis: "utc_calendar_days",
		EstimatedCutoff: RetentionWindowStart(now, retainDays), BodyCapBytes: MaxBodyBytes,
		SoftLimitBytes: softLimit, SizePressure: "unknown", Availability: "unknown", PreservationAvailable: true}
	if size.Err != nil {
		return p
	}
	p.StoreBytes = size.Bytes
	p.Availability = "missing"
	if size.Bytes > 0 {
		p.Availability = "present"
	}
	p.SizePressure = "within_budget"
	if size.Bytes > softLimit {
		p.SizePressure = "over_budget"
	}
	return p
}

// RetentionWindowStart is the oldest UTC calendar date a retainDays window
// keeps at now.
func RetentionWindowStart(now time.Time, retainDays int) time.Time {
	cutoff, _ := cutoffDate(now.UTC().Format(dateLayout), retainDays)
	return cutoff
}
