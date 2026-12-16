package devconfig

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// Local data retention is one machine-wide setting: how many days of detailed
// local records every store keeps (trace, model-call trace, intervention
// history, local findings, the read index's raw rows, FinOps raw usage).
// Aggregated analytics outlive it for AggregateRetentionDaysFor(days).
const (
	DefaultRetentionDays   = 7
	MinRetentionDays       = 1
	MaxRetentionDays       = 3650
	AggregateRetentionDays = 400

	retentionFileName = "retention.json"
)

type retentionFile struct {
	Days int `json:"days"`
}

// RetentionPath is the machine-wide retention file under Home.
func RetentionPath() (string, error) {
	home, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, retentionFileName), nil
}

// RetentionDays is the configured window in days. A missing, unreadable or
// out-of-range file reads as DefaultRetentionDays, so a store never keeps
// less, or far more, than the product default because of a damaged file.
func RetentionDays() int {
	days, _, err := LoadRetentionDays()
	if err != nil {
		return DefaultRetentionDays
	}
	return days
}

// LoadRetentionDays reports the configured window and whether it was set by
// the developer (false means the default applies). The error is the file's.
func LoadRetentionDays() (days int, set bool, err error) {
	path, err := RetentionPath()
	if err != nil {
		return DefaultRetentionDays, false, err
	}
	raw, err := ReadRegular(path, 4<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return DefaultRetentionDays, false, nil
	}
	if err != nil {
		return DefaultRetentionDays, false, err
	}
	var f retentionFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return DefaultRetentionDays, false, fmt.Errorf("%s: %w", path, err)
	}
	if !ValidRetentionDays(f.Days) {
		return DefaultRetentionDays, false, fmt.Errorf("%s: retention must be %d–%d days", path, MinRetentionDays, MaxRetentionDays)
	}
	return f.Days, true, nil
}

// AggregateRetentionDaysFor is how long aggregates are kept when detail is
// kept for days: AggregateRetentionDays, or longer when the detail window is
// longer, so an aggregate never expires before the detail it summarises.
func AggregateRetentionDaysFor(days int) int {
	return max(AggregateRetentionDays, days)
}

// RetentionWindow is RetentionDays as a duration.
func RetentionWindow() time.Duration {
	return time.Duration(RetentionDays()) * 24 * time.Hour
}

// ValidRetentionDays reports whether days is an accepted window.
func ValidRetentionDays(days int) bool {
	return days >= MinRetentionDays && days <= MaxRetentionDays
}

// SetRetentionDays writes the machine-wide window.
func SetRetentionDays(days int) error {
	if !ValidRetentionDays(days) {
		return fmt.Errorf("retention must be %d–%d days", MinRetentionDays, MaxRetentionDays)
	}
	home, err := ensureHome()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(retentionFile{Days: days})
	if err != nil {
		return err
	}
	path := filepath.Join(home, retentionFileName)
	if err := atomicfile.Write(path, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}
