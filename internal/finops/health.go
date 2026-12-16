package finops

import (
	"encoding/json"
	"errors"
	"os"
)

type healthMarker struct {
	Code string `json:"code"`
}

func (s *Store) noteFailure(err error) {
	if err == nil || errors.Is(err, ErrDisabled) || errors.Is(err, ErrEpoch) || errors.Is(err, ErrConflict) || errors.Is(err, ErrInvalid) {
		return
	}
	code := "write_failure_continuity_unknown"
	if errors.Is(err, ErrCapacity) {
		code = "capacity_paused_continuity_unknown"
	}
	b, _ := json.Marshal(healthMarker{Code: code})
	n, e := s.size()
	if e != nil || n+int64(len(b)*2) > BudgetBytes {
		return
	}
	_ = s.atomic("health.json", b)
}
func (s *Store) health() string {
	b, err := s.read("health.json", 1024)
	if err != nil {
		return ""
	}
	var m healthMarker
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	if m.Code != "write_failure_continuity_unknown" && m.Code != "capacity_paused_continuity_unknown" {
		return ""
	}
	return m.Code
}
func (s *Store) clearHealth() { _ = os.Remove(s.dir + string(os.PathSeparator) + "health.json") }
