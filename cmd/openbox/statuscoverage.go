package main

import (
	"bytes"
	"encoding/json"
	"os"
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"github.com/pelletier/go-toml/v2"
)

type statusCapability struct {
	Key       string `json:"key"`
	Supported bool   `json:"supported"`
}

type statusObservation struct {
	State      string     `json:"state"`
	Source     string     `json:"source"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
}

type statusGoalObservation struct {
	State      string     `json:"state"`
	Mode       string     `json:"mode,omitempty"`
	Source     string     `json:"source,omitempty"`
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	SessionID  string     `json:"session_id,omitempty"`
}

type statusCoverage struct {
	SchemaVersion   int                   `json:"schema_version"`
	ProviderVersion *string               `json:"provider_version"`
	Capabilities    []statusCapability    `json:"capabilities"`
	Hooks           statusObservation     `json:"hooks"`
	Goal            statusGoalObservation `json:"goal"`
	Outcomes        statusObservation     `json:"outcomes"`
	Sandbox         statusObservation     `json:"sandbox"`
}

type statusCapture struct {
	State string `json:"state"`
}

// Only structural metadata is decoded. Raw hook bodies never enter this
// projection, and an old record cannot invent a provider version or outcome.
type statusHookRecord struct {
	TS         time.Time `json:"ts"`
	Provider   string    `json:"provider"`
	SessionID  string    `json:"session_id"`
	SessionRef string    `json:"session_ref"`
	Stage      string    `json:"stage"`
	Outcome    string    `json:"outcome"`
	Err        string    `json:"err"`
}

type statusHookHistory struct {
	Records map[string]statusHookRecord
	// Unknown lists the providers whose newest observation the read could not
	// establish. A provider in Records is exact even when others are unknown:
	// the trace is read newest first, so the first observation found is the
	// newest one.
	Unknown map[string]bool
}

const (
	// Records reach the trace in write order, give or take concurrent
	// writers, so a read only trusts it is past a time by this margin.
	statusHistorySkew = time.Minute
)

// statusHistoryBytes and statusHistoryTime bound the trace walk status falls
// back to while the store's hook index is being backfilled: the observation
// headers it decodes and how long it reads. Variables so a test can exhaust
// them.
var (
	statusHistoryBytes = 32 << 20
	statusHistoryTime  = time.Second
)

// hookIndexReady reports whether the store's hook index holds every trace
// row; a seam so a test can read through the trace walk.
var hookIndexReady = (*readindex.DB).HookRecordsReady

// hookRanSince reports whether a hook input of provider (a hook.in record,
// whatever its outcome) was recorded at or after since: from the store's
// hook index, or, while that is backfilled, by walking provider's trace rows
// from since until the first one.
func hookRanSince(db *readindex.DB, provider string, since time.Time) (bool, error) {
	ready, err := hookIndexReady(db)
	if err != nil {
		return false, err
	}
	if ready {
		return db.HookRanSince(provider, trace.StageHookIn, since)
	}
	ran := false
	err = db.EachTrace(readindex.TraceScan{Since: since, Providers: []string{provider}, Headers: true,
		Prefilter: func(line []byte) bool { return bytes.Contains(line, []byte(`"`+trace.StageHookIn+`"`)) }},
		func(line []byte) bool {
			var r trace.Record
			ran = json.Unmarshal(line, &r) == nil && r.Provider == provider && r.Stage == trace.StageHookIn && !r.TS.Before(since)
			return !ran
		})
	return ran, err
}

// statusHookStages are the header bytes of the two stages an observation can
// carry, so the store decodes no other row.
var statusHookStages = [][]byte{[]byte(`"stage":"` + trace.StageHookIn + `"`), []byte(`"stage":"activity.observed"`)}

// readStatusHookHistory finds each provider's newest hook observation in the
// store. since maps every provider to look for to the time its current hook
// registration was written, or zero when that is unknown. An observation
// older than that registration (less statusHistorySkew) could not show the
// current registration running, so the provider is settled without one. A
// record after now was written while status ran; the snapshot is as of now,
// so it is not counted.
//
// The store's hook observation index answers each provider with one indexed
// lookup, whatever the trace holds. A store that cannot be read leaves every
// provider unknown, and so does an ingest that could not read every trace
// file for a provider with no observation: partial reads never claim
// coverage. A trace line that does not decode never reaches the store, so it
// can be no observation.
func readStatusHookHistory(db *readindex.DB, now time.Time, since map[string]time.Time) statusHookHistory {
	h := statusHookHistory{Records: map[string]statusHookRecord{}, Unknown: map[string]bool{}}
	if len(since) == 0 {
		return h
	}
	ready, err := hookIndexReady(db)
	if err != nil {
		for provider := range since {
			h.Unknown[provider] = true
		}
		return h
	}
	if !ready {
		return walkStatusHookHistory(db, now, since)
	}
	complete := db.TraceComplete()
	for provider, registered := range since {
		var from time.Time
		if !registered.IsZero() {
			from = registered.Add(-statusHistorySkew)
		}
		obs, found, err := db.NewestHookObservation(provider, from, now)
		switch {
		case err != nil || !found && !complete:
			h.Unknown[provider] = true
		case found:
			h.Records[provider] = statusHookRecord{TS: obs.TS, Provider: provider, SessionID: obs.SessionID,
				SessionRef: obs.SessionRef, Stage: obs.Stage, Outcome: obs.Outcome}
		}
	}
	return h
}

// walkStatusHookHistory is readStatusHookHistory answered by walking hook
// rows newest first, for a store whose observation index is still being
// backfilled. Once the walk is past a provider's registration, the provider
// is settled without an observation rather than read back through days of
// history.
//
// Only the rows' headers are read, never a body, within a fixed budget of
// bytes and time. An exhausted budget leaves every provider not yet settled
// unknown.
func walkStatusHookHistory(db *readindex.DB, now time.Time, since map[string]time.Time) statusHookHistory {
	h := statusHookHistory{Records: map[string]statusHookRecord{}, Unknown: map[string]bool{}}
	open := map[string]bool{}
	var providers []string
	floor := time.Time{}
	bounded := true
	for provider, registered := range since {
		open[provider] = true
		providers = append(providers, provider)
		if registered.IsZero() {
			bounded = false
		} else if at := registered.Add(-statusHistorySkew); floor.IsZero() || at.Before(floor) {
			floor = at
		}
	}
	if len(open) == 0 {
		return h
	}
	sort.Strings(providers)
	q := readindex.TraceScan{Until: now, Providers: providers, Newest: true, Headers: true, Deadline: time.Now().Add(statusHistoryTime),
		Prefilter: func(header []byte) bool {
			return bytes.Contains(header, statusHookStages[0]) || bytes.Contains(header, statusHookStages[1])
		}}
	if bounded {
		// Every provider settles at its registration: nothing older is read.
		q.Since = floor
	}
	remaining, healthy := statusHistoryBytes, true
	err := db.EachTrace(q, func(line []byte) bool {
		if remaining -= len(line); remaining < 0 {
			healthy = false
			return false
		}
		if at, ok := statusLineTime(line); ok {
			settlePast(at, since, open)
		}
		record, observed, ok := statusHookObservation(line, now, open)
		if !ok {
			healthy = false
			return false
		}
		if observed {
			h.Records[record.Provider] = record
			delete(open, record.Provider)
		}
		return len(open) > 0
	})
	// A provider still open has no observation in the store; that is only
	// an answer when the last ingest read every trace file.
	if err != nil || !healthy || !db.TraceComplete() {
		for provider := range open {
			h.Unknown[provider] = true
		}
	}
	return h
}

// settlePast settles each open provider whose registration was written after
// at: nothing older than at can show that registration running.
func settlePast(at time.Time, since map[string]time.Time, open map[string]bool) {
	for provider := range open {
		if registered := since[provider]; !registered.IsZero() && at.Before(registered.Add(-statusHistorySkew)) {
			delete(open, provider)
		}
	}
}

// statusHookObservation decodes line when it is a hook observation for a
// provider still open. ok is false for a line that claims to be an
// observation but cannot be decoded.
func statusHookObservation(line []byte, now time.Time, open map[string]bool) (record statusHookRecord, observed, ok bool) {
	if !bytes.Contains(line, []byte(`"stage":"`+trace.StageHookIn+`"`)) && !bytes.Contains(line, []byte(`"stage":"activity.observed"`)) {
		return record, false, true
	}
	if json.Unmarshal(line, &record) != nil {
		return record, false, false
	}
	// hook.in is emitted before scope resolution; activity.observed is
	// the successfully parsed hook with its exact session reference.
	observed = readindex.HookObserved(record.Stage, record.Outcome, record.Err, record.TS)
	return record, observed && !record.TS.After(now) && open[record.Provider], true
}

// statusLineTime reads the "ts" every trace line starts with.
func statusLineTime(line []byte) (time.Time, bool) {
	rest, ok := bytes.CutPrefix(line, []byte(`{"ts":"`))
	if !ok {
		return time.Time{}, false
	}
	end := bytes.IndexByte(rest, '"')
	if end < 0 {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, string(rest[:end]))
	return at, err == nil
}

func projectStatusCoverage(tool statusTool, now time.Time, retainDays int, history statusHookHistory, sessions []sessionRef) statusCoverage {
	c := statusCoverage{SchemaVersion: 1, Capabilities: []statusCapability{},
		Hooks:    statusObservation{State: "unknown", Source: "local_trace"},
		Goal:     statusGoalObservation{State: "unknown"},
		Outcomes: statusObservation{State: "unknown", Source: "provider_capability_profile"},
		Sandbox:  statusObservation{State: "unknown", Source: "not_recorded"}}
	if engine, err := providers.Engine(tool.Provider); err == nil {
		for _, cap := range engine.Capabilities() {
			c.Capabilities = append(c.Capabilities, statusCapability{Key: cap.Key, Supported: cap.Supported})
			if cap.Key == "tool.status" {
				c.Outcomes.State = "unreported"
				if cap.Supported {
					c.Outcomes.State = "structural"
				}
			}
		}
	}
	if history.Unknown[tool.Provider] {
		return c
	}
	record, observed := history.Records[tool.Provider]
	if observed && record.TS.After(now) {
		return c
	}
	cutoff := trace.RetentionWindowStart(now, retainDays)
	if observed {
		at := record.TS.UTC()
		c.Hooks.ObservedAt = &at
		if !record.TS.Before(cutoff) {
			for _, session := range sessions {
				if record.SessionRef == "" || session.token() != record.SessionRef || session.tool != tool.Provider || session.state.SessionID != record.SessionID {
					continue
				}
				p := session.state.AlignmentPolicy
				if p == nil || p.ObservedAt.Before(cutoff) || p.ObservedAt.After(now) || p.Source == "" || (p.Mode != "notify" && p.Mode != "block" && p.Mode != "off" && p.Mode != "inactive") {
					continue
				}
				at := p.ObservedAt.UTC()
				c.Goal = statusGoalObservation{State: "observed", Mode: p.Mode, Source: p.Source, ObservedAt: &at, SessionID: record.SessionID}
			}
		}
	}
	path := hookFile(tool.Provider)
	raw, readErr := devconfig.ReadRegular(path, maxHookFileBytes)
	if readErr != nil && !os.IsNotExist(readErr) || readErr == nil && !validHookRegistration(tool.Provider, path, raw) {
		return c
	}
	if !tool.Governed {
		if observed {
			c.Hooks.State = "interrupted"
		}
		return c
	}
	// A retained observation before the current registration does not prove
	// this registration ran. Missing/unreadable metadata cannot establish it.
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.ModTime().After(now) {
		return c
	}
	if !observed {
		c.Hooks.State = "pending"
		return c
	}
	if record.TS.Before(cutoff) {
		c.Hooks.State = "stale"
		return c
	}
	if !record.TS.After(info.ModTime()) {
		c.Hooks.State = "pending"
		return c
	}
	c.Hooks.State = "observed"
	return c
}

func validHookRegistration(provider, path string, raw []byte) bool {
	managed := devconfig.ManagedHooksFileHere(provider)
	if managed.Path == path && managed.Format == devconfig.ManagedTOML {
		var doc map[string]any
		return toml.Unmarshal(raw, &doc) == nil
	}
	return json.Valid(raw)
}

func projectStatusCapture(tool statusTool) statusCapture {
	c := statusCapture{State: "unknown"}
	if !tool.Selected {
		return c
	}
	if _, broken := devconfig.ManagedConfigBroken(); broken {
		return c
	}
	path, err := devconfig.DevConfigPathFor(tool.Provider)
	if err != nil {
		return c
	}
	if _, err := devconfig.Load(path); err != nil {
		return c
	}
	enabled, err := devconfig.ResolveContentCaptureFor(tool.Provider)
	if err != nil {
		return c
	}
	c.State = "disabled"
	if enabled {
		c.State = "enabled"
	}
	return c
}
