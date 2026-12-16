package hookflow

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// atrAdvisoriesDir holds, per session, the keyed fingerprints of the ATR
// advisories already shown to the agent: never a rule's target itself.
const atrAdvisoriesDir = "atr-advisories"

// atrAdvisoriesKept bounds one session's record. Past it, advisories are
// shown again rather than remembered.
const atrAdvisoriesKept = 2048

// atrAdvisoryKind is the fingerprint kind of a rule and target pair.
const atrAdvisoryKind = "atr_advisory"

// dedupeATRAdvisories shows an ATR advisory to the agent once per rule, per
// file or command target, per session. A repeat stays in the checks, and so
// in the trace and timeline, without repeating the warning in the agent's
// reason. Any failure to read or keep the record shows the advisory again.
func (r *safetyRun) dedupeATRAdvisories(checks []CatalystActionCheck, target string) {
	for i := range checks {
		check := &checks[i]
		if check.Method != "atr" || !check.Advisory || check.RuleUID == "" {
			continue
		}
		if !r.firstATRAdvisory(check.RuleUID, target) {
			check.Advisory = false
			check.Reason += " This advisory was already shown for this target in this session."
		}
	}
}

// firstATRAdvisory reports whether rule has not yet been shown for target in
// this session, and records it.
func (r *safetyRun) firstATRAdvisory(rule, target string) bool {
	if !store.ValidSessionRef(r.in.SessionRef) || r.dir == "" {
		return true
	}
	fp, _, err := r.fingerprinter()(atrAdvisoryKind, rule+"\x00"+target)
	if err != nil {
		r.logger.Printf("safety: ATR advisory record: %v", err)
		return true
	}
	dir := filepath.Join(r.dir, atrAdvisoriesDir)
	path := filepath.Join(dir, r.in.SessionRef)
	data, err := devconfig.ReadRegularNoFollow(path, atrAdvisoriesKept*int64(len(fp)+1))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		gcATRAdvisories(dir, time.Now())
	case err != nil:
		r.logger.Printf("safety: ATR advisory record: %v", err)
		return true
	}
	lines := 0
	for scanner := bufio.NewScanner(bytes.NewReader(data)); scanner.Scan(); lines++ {
		if scanner.Text() == fp {
			return false
		}
	}
	if lines >= atrAdvisoriesKept {
		return true
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		r.logger.Printf("safety: ATR advisory record: %v", err)
		return true
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		r.logger.Printf("safety: ATR advisory record: %v", err)
		return true
	}
	if _, err := f.WriteString(fp + "\n"); err != nil {
		r.logger.Printf("safety: ATR advisory record: %v", err)
	}
	if err := f.Close(); err != nil {
		r.logger.Printf("safety: ATR advisory record: %v", err)
	}
	return true
}

// gcATRAdvisories removes the records of sessions idle past the age the
// other per-session safety state is kept.
func gcATRAdvisories(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() || now.Sub(info.ModTime()) <= sessionStateMaxAge {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}
