package setuptransaction

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
)

// JevPath is independent of OPENBOX_HOME. An elevated installer derives the
// same location from the plan owner's home without trusting an input path.
func JevPath(home, id string) (string, error) {
	if _, err := Path(home, id); err != nil {
		return "", err
	}
	return filepath.Join(home, ".openbox", "admin", "jev-"+id), nil
}

var snapshotName = regexp.MustCompile(`^[0-9]{6}-(before|after)$`)

// Finish first persists a compact outcome, then deletes only this journal's
// own snapshot blobs. A lost reply is reconciled from that durable outcome.
func Finish(dir, status string) error {
	if status != "committed" && status != "rolled_back" {
		return errors.New("invalid terminal setup state")
	}
	if err := Update(dir, func(s *State) error {
		s.Status = status
		s.Entries = nil
		s.Services = nil
		s.Backups = nil
		s.WorkerPID = 0
		s.WorkerIdentity = ""
		s.DeferredSpools = nil
		return nil
	}); err != nil {
		return err
	}
	return Prune(dir)
}

func Prune(dir string) error {
	s, err := Read(dir)
	if err != nil {
		return err
	}
	if s.Status != "committed" && s.Status != "rolled_back" {
		return errors.New("pending recovery snapshots must be retained")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	if s.JevModel != "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path, err := JevPath(home, s.ID)
		if err != nil {
			return err
		}
		for _, name := range []string{path, path + ".part"} {
			if err := removeStagedFile(name); err != nil {
				errs = append(errs, err)
			}
		}
	}
	for _, e := range entries {
		if !e.IsDir() && snapshotName.MatchString(e.Name()) {
			if err := removeStagedFile(filepath.Join(dir, e.Name())); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// The watchdog can finish pruning after the installer lists the same files.
func removeStagedFile(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
