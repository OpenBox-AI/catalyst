package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// A consent record is the developer's answer to one opt-in question, a small
// JSON file in the OpenBox home: relay-consent.json for the relay lane,
// analytics-consent.json for sharing usage data with OpenBox.
type consentRecord = usageanalytics.ConsentRecord

func consentPath(file string) (string, error) {
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, file), nil
}

// readConsent is the recorded answer when it is one of accepted, else "".
// err is the read error, fs.ErrNotExist when the question was never answered.
func readConsent(file string, accepted ...string) (string, error) {
	path, err := consentPath(file)
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var rec consentRecord
	if json.Unmarshal(raw, &rec) == nil && slices.Contains(accepted, rec.Consent) {
		if file == analyticsConsentFile && rec.Consent == analyticsGranted && !rec.Granted() {
			return "", nil
		}
		return rec.Consent, nil
	}
	return "", nil
}

func writeConsent(file, consent string) error {
	path, err := consentPath(file)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	rec := consentRecord{Consent: consent, DecidedAt: time.Now().UTC()}
	if file != analyticsConsentFile {
		return saveConsent(path, rec)
	}
	home := filepath.Dir(path)
	lock := flock.New(filepath.Join(home, usageanalytics.ConsentLock))
	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Unlock()
	old := usageanalytics.Read(home)
	if consent == analyticsGranted && old.Granted() {
		return syncAnalyticsQueue(home, old)
	}
	rec.DisclosureVersion = usageanalytics.DisclosureVersion
	if rec.Granted() {
		if err := os.MkdirAll(usageanalytics.GrantDir(home, rec.DecidedAt), 0700); err != nil {
			return err
		}
	}
	if err := saveConsent(path, rec); err != nil {
		if rec.Granted() {
			_ = os.Remove(usageanalytics.GrantDir(home, rec.DecidedAt))
		}
		return err
	}
	return syncAnalyticsQueue(home, rec)
}

// With the consent lock held, discard all retired grants and ensure that
// a grant restored by setup rollback can accept new counters.
func syncAnalyticsQueue(home string, rec consentRecord) error {
	root := filepath.Join(home, usageanalytics.QueueDir)
	if !rec.Granted() {
		return os.RemoveAll(root)
	}
	active := usageanalytics.GrantDir(home, rec.DecidedAt)
	if err := os.MkdirAll(active, 0700); err != nil {
		return err
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if dir.Name() != filepath.Base(active) {
			if err := os.RemoveAll(filepath.Join(root, dir.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func saveConsent(path string, rec consentRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return atomicfile.Write(path, append(raw, '\n'), 0600)
}
