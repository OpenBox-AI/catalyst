package readindex

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"time"
)

const (
	enforcementsPrefix = "enforcements/"
	advisoriesPrefix   = "advisories/"
	// maxEnforcementLine matches the rule-block reader: a longer line is skipped.
	maxEnforcementLine = 1 << 20
)

// ingestEnforcements stores the enforcement log's segments. Lines are stored
// trimmed, because rule-block ids hash the trimmed line.
func (d *DB) ingestEnforcements(path string, sealed map[string]bool) error {
	return d.ingestSegments(path, enforcementsPrefix, "enforcements", func(tx *sql.Tx, seg segment, off int64, line []byte) error {
		if len(line) > maxEnforcementLine {
			return nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			return nil
		}
		// The fields status counts by, decoded as the rule-block reader
		// decodes them.
		var rec struct {
			TS       string `json:"ts"`
			Verdict  string `json:"verdict"`
			Findings []struct {
				FindingID string `json:"finding_id"`
				Label     string `json:"label"`
				Result    string `json:"result"`
				Path      string `json:"path"`
			} `json:"findings"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, rec.TS)
		if err != nil || sealed[dayKey(at)] {
			return nil
		}
		_, err = tx.Exec(`INSERT OR IGNORE INTO enforcements(segment, offset, seq, ts_ns, verdict, findings, line) VALUES(?, ?, ?, ?, ?, ?, ?)`,
			seg.name, off, seg.seq, at.UnixNano(), rec.Verdict, len(rec.Findings), encodeLine(line))
		return err
	})
}

// ingestAdvisories stores the advisory sink's segments. A record without a
// readable time is dated by its segment's day, else by now, so retention can
// still age it out.
func (d *DB) ingestAdvisories(path string, now time.Time) error {
	return d.ingestSegments(path, advisoriesPrefix, "advisories", func(tx *sql.Tx, seg segment, off int64, line []byte) error {
		if len(line) > maxEnforcementLine {
			return nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			return nil
		}
		var rec struct {
			TS string `json:"ts"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return nil
		}
		at, err := time.Parse(time.RFC3339Nano, rec.TS)
		if err != nil {
			at = now
			if day, e := time.Parse(time.DateOnly, seg.day); e == nil {
				at = day
			}
		}
		_, err = tx.Exec(`INSERT OR IGNORE INTO advisories(segment, offset, seq, ts_ns, line) VALUES(?, ?, ?, ?, ?)`,
			seg.name, off, seg.seq, tsKey(at), encodeLine(line))
		return err
	})
}
