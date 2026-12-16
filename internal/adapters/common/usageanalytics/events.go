// Package usageanalytics records fixed, opt-in product counters for the desktop
// sender. Hook and CLI processes never contact an analytics endpoint.
package usageanalytics

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	ConsentFile       = "analytics-consent.json"
	ConsentLock       = ".analytics-consent.lock"
	DisclosureVersion = 2
	QueueDir          = "analytics-usage"
	maxPending        = 500
)

// ConsentRecord is also used for the CLI's other opt-in question, which omits the version.
type ConsentRecord struct {
	Consent           string    `json:"consent"`
	DecidedAt         time.Time `json:"decided_at"`
	DisclosureVersion int       `json:"disclosure_version,omitempty"`
}

func (r ConsentRecord) Granted() bool {
	return r.Consent == "granted" && r.DisclosureVersion == DisclosureVersion && !r.DecidedAt.IsZero()
}

func Read(home string) ConsentRecord {
	var grant ConsentRecord
	raw, err := devconfig.ReadRegular(filepath.Join(home, ConsentFile), 4096)
	if err != nil || json.Unmarshal(raw, &grant) != nil {
		return ConsentRecord{}
	}
	return grant
}

func GrantDir(home string, at time.Time) string {
	return filepath.Join(home, QueueDir, strconv.FormatInt(at.UnixNano(), 10))
}

func SessionStarted(provider string, at time.Time) {
	switch provider {
	case "claude-code", "codex", "muse":
		record("governed_session_started", map[string]string{"provider": provider}, at)
	}
}

func DecisionResolved() { record("decision_resolved", map[string]string{}, time.Now()) }

func RuleChanged(action string) {
	switch action {
	case "created", "edited", "enabled", "disabled":
		record("rule_changed", map[string]string{"action": action}, time.Now())
	}
}

// Consent creates the grant directory. A stale producer cannot recreate it
// after withdrawal. Fixed counters are best effort and cannot delay governance
// on a busy writer or change the outcome of the operation they counted.
func record(name string, props map[string]string, at time.Time) {
	home, err := devconfig.Home()
	if err != nil {
		return
	}
	grant := Read(home)
	if !grant.Granted() || at.Before(grant.DecidedAt) {
		return
	}
	dir := GrantDir(home, grant.DecidedAt)
	lock := flock.New(filepath.Join(home, ConsentLock))
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	held, err := lock.TryLockContext(ctx, time.Millisecond)
	if err != nil || !held {
		return
	}
	defer lock.Unlock()
	if current := Read(home); !current.Granted() || !current.DecidedAt.Equal(grant.DecidedAt) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var pending []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".event-") {
			// A writer that died before publishing its counter.
			_ = os.Remove(filepath.Join(dir, entry.Name()))
			continue
		}
		if strings.HasPrefix(entry.Name(), "event-") && strings.HasSuffix(entry.Name(), ".json") {
			pending = append(pending, entry.Name())
		}
	}
	// ReadDir sorts by name; the fixed-width millisecond prefix sorts by time.
	for len(pending) >= maxPending {
		if err := os.Remove(filepath.Join(dir, pending[0])); err != nil && !os.IsNotExist(err) {
			return
		}
		pending = pending[1:]
	}
	raw, err := json.Marshal(struct {
		Name  string            `json:"name"`
		Props map[string]string `json:"props"`
		At    int64             `json:"at"`
	}{name, props, at.UnixMilli()})
	if err != nil {
		return
	}
	temp, err := os.CreateTemp(dir, ".event-*")
	if err != nil {
		return
	}
	defer os.Remove(temp.Name())
	_, err = temp.Write(raw)
	closeErr := temp.Close()
	if err != nil || closeErr != nil {
		return
	}
	path := "event-" + strconv.FormatInt(at.UnixMilli(), 10) + "-" + uuid.NewString() + ".json"
	_ = os.Rename(temp.Name(), filepath.Join(dir, path))
}
