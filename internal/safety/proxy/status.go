package proxy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// StatusFile is the relay's status in the safety directory, read by the
// hook's posture and by doctor.
const StatusFile = "proxy-status.json"

// statusEvery is the most often the status file is rewritten.
const statusEvery = 60 * time.Second

// coveredWithin is how recent a parsed request must be for covered.
const coveredWithin = 24 * time.Hour

// Enforce switch values in the status file.
const (
	EnforceSwitchOff = "off"
	EnforceSwitchOn  = "on (hold seam not built; see go-no-go.md)"
)

// goNoGo is the coverage the live probes support per provider (covered when
// the relay sees that agent's model requests and can read them, partial when
// it cannot or does not know).
var goNoGo = map[string]string{
	"claude-code": "partial",
	"codex":       "partial",
}

type providerStatus struct {
	LastRequestAt string `json:"last_request_at,omitempty"`
	Parsed        int64  `json:"parsed"`
	Unparsed      int64  `json:"unparsed"`
	Undecodable   int64  `json:"undecodable"`
	ColdSkipped   int64  `json:"cold_skipped"`
	ToolsSeen     int64  `json:"tools_seen"`
	HeaderMissing int64  `json:"header_missing"`
	lastParsed    time.Time
}

type statusDoc struct {
	V                   int                        `json:"v"`
	UpdatedAt           string                     `json:"updated_at"`
	EnforceSwitch       string                     `json:"enforce_switch"`
	AIRequests          map[string]string          `json:"ai_requests"`
	DroppedTotal        int64                      `json:"dropped_total"`
	InspectDroppedTotal int64                      `json:"inspect_dropped_total"`
	StashEvicted        int64                      `json:"stash_evicted"`
	HoldsDecided        int64                      `json:"holds_decided"`
	Providers           map[string]*providerStatus `json:"providers"`
}

// status is the relay's counters; the inspector's worker owns it.
type status struct {
	dir       string
	enforce   bool
	holds     int64
	providers map[string]*providerStatus
	lastWrite time.Time
	dirty     bool
}

func newStatus(dir string) *status {
	return &status{dir: dir, providers: map[string]*providerStatus{}}
}

func statusProvider(p string) string {
	switch p {
	case "claude-code", "codex":
		return p
	}
	return "other"
}

func (s *status) provider(p string) *providerStatus {
	p = statusProvider(p)
	ps, ok := s.providers[p]
	if !ok {
		ps = &providerStatus{}
		s.providers[p] = ps
	}
	s.dirty = true
	return ps
}

// aiRequests is covered for a provider the probes support that sent a
// parsed request in the last day, else partial.
func (s *status) aiRequests(now time.Time) map[string]string {
	out := map[string]string{}
	for p, verdict := range goNoGo {
		out[p] = "partial"
		if ps, ok := s.providers[p]; ok && verdict == "covered" && !ps.lastParsed.IsZero() && now.Sub(ps.lastParsed) <= coveredWithin {
			out[p] = "covered"
		}
	}
	return out
}

// write replaces the status file atomically (0600).
func (s *status) write(now time.Time, dropped, inspectDropped, evicted int64) error {
	sw := EnforceSwitchOff
	if s.enforce {
		sw = EnforceSwitchOn
	}
	doc := statusDoc{V: 1, UpdatedAt: now.UTC().Format(time.RFC3339), EnforceSwitch: sw, AIRequests: s.aiRequests(now),
		DroppedTotal: dropped, InspectDroppedTotal: inspectDropped, StashEvicted: evicted, HoldsDecided: s.holds, Providers: s.providers}
	b, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return fmt.Errorf("proxy: encode status: %w", err)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("proxy: create %s: %w", s.dir, err)
	}
	tmp, err := os.CreateTemp(s.dir, ".proxy-status-*")
	if err != nil {
		return fmt.Errorf("proxy: status temp: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("proxy: chmod status: %w", err)
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return fmt.Errorf("proxy: write status: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("proxy: sync status: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("proxy: close status: %w", err)
	}
	if err := os.Rename(name, filepath.Join(s.dir, StatusFile)); err != nil {
		return fmt.Errorf("proxy: install status: %w", err)
	}
	s.lastWrite, s.dirty = now, false
	return nil
}
