package devconfig

import (
	"net/url"
	"path/filepath"
	"time"
)

// StoreDirName is the folder under the OpenBox home that holds the local
// store, owner-only so SQLite's -wal and -shm files stay inside it.
const StoreDirName = "store"

// StoreDir is the local store's folder under an OpenBox home.
func StoreDir(home string) string { return filepath.Join(home, StoreDirName) }

// StorePath is the local store of record, openbox.db, under an OpenBox home.
func StorePath(home string) string { return filepath.Join(StoreDir(home), "openbox.db") }

// SQLiteFileURI escapes the whole native filename before adding SQLite options.
// SQLite decodes it once, preserving drive letters, UNC paths and literal # or %.
func SQLiteFileURI(path string) string { return "file:" + url.PathEscape(path) }

// StoreSoftLimitBytes is the store size past which status and doctor warn
// and suggest a shorter retention window. Nothing is deleted early for it.
const StoreSoftLimitBytes int64 = 1 << 30

// RetentionStartDay is the first UTC day a days-long window keeps at now:
// today and the days-1 UTC days before it. Data rolls by whole days, so each
// day the oldest day leaves and the rest stay. Every content store prunes by
// this one rule.
func RetentionStartDay(now time.Time, days int) time.Time {
	if !ValidRetentionDays(days) {
		days = DefaultRetentionDays
	}
	y, m, d := now.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(days - 1))
}
