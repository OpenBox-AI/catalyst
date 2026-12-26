package readindex

import (
	"context"
	"encoding/json"
	"time"
)

// LatestRelayActivity selects the latest model event since activation. Read
// only its structural labels, never prompt or response content for status.
func (d *DB) LatestRelayActivity(since time.Time) (time.Time, string, error) {
	// Routing can be dictionary-compressed. Register the store's dictionaries
	// before opening rows so decoding never needs a nested query.
	if _, err := loadTraceCodec(d.sql); err != nil {
		return time.Time{}, "", err
	}
	rows, err := d.sql.Query(`SELECT rowid,ts_ns,routing FROM trace WHERE ts_ns>=? AND source='model' AND activity_version=1
 ORDER BY ts_ns DESC,rowid DESC`, sinceKey(since))
	if err != nil {
		return time.Time{}, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, ns int64
		var stored []byte
		if err := rows.Scan(&id, &ns, &stored); err != nil {
			return time.Time{}, "", err
		}
		raw, err := decodeRouting(context.Background(), nil, stored)
		if err != nil {
			return time.Time{}, "", err
		}
		var route timelineRouting
		if err := json.Unmarshal(raw, &route); err != nil {
			return time.Time{}, "", err
		}
		if a := route.Action; a == nil || a.Lane != "proxy" || a.Kind != "model" {
			continue
		}
		rows.Close()
		var blob []byte
		if err := d.sql.QueryRow("SELECT line FROM trace WHERE rowid=? AND ts_ns=?", id, ns).Scan(&blob); err != nil {
			return time.Time{}, "", err
		}
		return d.relayActivityHeader(ns, blob)
	}
	return time.Time{}, "", rows.Err()
}

func (d *DB) relayActivityHeader(ns int64, blob []byte) (time.Time, string, error) {
	var header struct {
		Provider string
		Activity struct{ Tool string }
	}
	if err := json.Unmarshal(d.traceLine(blob, true), &header); err != nil {
		return time.Time{}, "", err
	}
	surface := ""
	switch header.Activity.Tool {
	case "claude-ai-browser", "claude-ai-desktop", "chatgpt-browser", "chatgpt-desktop":
		surface = header.Activity.Tool
	default:
		switch header.Provider {
		case "codex", "claude-code", "muse":
			surface = header.Provider
		}
	}
	return time.Unix(0, ns).UTC(), surface, nil
}
