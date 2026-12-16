package laneservice

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// RestartIntent records only hashes of an active lane's previously observed
// and prospective definitions. It lets the next process distinguish a lane
// interrupted during restart from a lane it originally found stopped.
func RestartIntent(home, label string) string {
	// Resources participates in launchd restarts but has no Windows task.
	if !filepath.IsAbs(home) || (label != ResourcesLabel && windowsLanes[label] == "") {
		return ""
	}
	return filepath.Join(home, ".openbox", "desktop-lane-restart", label)
}

func WriteRestartIntent(path, before, after string) error {
	if path == "" {
		return errors.New("invalid OpenBox lane restart scope")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	payload := fmt.Sprintf("%x\n%x\n", sha256.Sum256([]byte(before)), sha256.Sum256([]byte(after)))
	return atomicfile.Write(path, []byte(payload), 0600)
}

func ReadRestartIntent(path, current string) (bool, error) {
	if path == "" {
		return false, nil
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() || fi.Size() != 130 {
		return false, errors.New("invalid OpenBox lane restart record")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(current)))
	for line := range strings.Lines(string(raw)) {
		if strings.TrimSpace(line) == digest {
			return true, nil
		}
	}
	return false, errors.New("OpenBox lane definition changed during a pending restart")
}

func ClearRestartIntent(path string) error {
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
