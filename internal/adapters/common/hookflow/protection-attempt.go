package hookflow

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const protectionAttemptLifetime = 5 * time.Minute
const protectionWorkspacePrefix = "openbox-protection-"

type ProtectionAttempt struct {
	ID        string    `json:"attempt"`
	Workspace string    `json:"workspace"`
	Provider  string    `json:"provider"`
	Surface   string    `json:"surface"`
	Config    [32]byte  `json:"config"`
	ExpiresAt time.Time `json:"expires_at"`
}

func protectionConfig(provider string) ([32]byte, error) {
	path, err := devconfig.DevConfigPathFor(provider)
	if err != nil {
		return [32]byte{}, err
	}
	data, err := readProtectionFile(path)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(data), nil
}

func protectionDir(id string) (string, error) {
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return "", errors.New("invalid protection attempt")
	}
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "protection-attempts", id), nil
}

func StartProtectionAttempt(provider, surface string, now time.Time) (ProtectionAttempt, error) {
	if surface != "bundled" && surface != "external" {
		return ProtectionAttempt{}, errors.New("unknown protection surface")
	}
	config, err := protectionConfig(provider)
	if err != nil {
		return ProtectionAttempt{}, err
	}
	id := uuid.NewString()
	dir, err := protectionDir(id)
	if err != nil {
		return ProtectionAttempt{}, err
	}
	root := filepath.Dir(dir)
	if err := os.MkdirAll(root, 0700); err != nil {
		return ProtectionAttempt{}, err
	}
	cleanProtectionAttempts(root, now)
	if err := os.Mkdir(dir, 0700); err != nil {
		return ProtectionAttempt{}, err
	}
	workspace, err := protectionWorkspace(id)
	if err != nil {
		_ = os.Remove(dir)
		return ProtectionAttempt{}, err
	}
	if err := os.Mkdir(workspace, 0700); err != nil {
		_ = os.Remove(dir)
		return ProtectionAttempt{}, err
	}
	attempt := ProtectionAttempt{ID: id, Workspace: workspace, Provider: provider, Surface: surface, Config: config, ExpiresAt: now.Add(protectionAttemptLifetime)}
	if err := writeProtectionFile(filepath.Join(dir, "attempt.json"), attempt); err != nil {
		_ = os.Remove(workspace)
		_ = os.Remove(dir)
		return ProtectionAttempt{}, err
	}
	return attempt, nil
}

func protectionWorkspace(id string) (string, error) {
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return "", err
	}
	return filepath.Join(temp, protectionWorkspacePrefix+id), nil
}

func ProtectionAttemptResult(id string, now time.Time) (ProtectionAttempt, string, error) {
	dir, err := protectionDir(id)
	if err != nil {
		return ProtectionAttempt{}, "", err
	}
	attempt, err := readProtectionAttempt(dir, now)
	if err != nil {
		return attempt, "", err
	}
	config, err := protectionConfig(attempt.Provider)
	if err != nil || config != attempt.Config {
		return attempt, "", errors.New("protection setup changed; start a new test session")
	}
	data, err := readProtectionFile(filepath.Join(dir, "observed.json"))
	if os.IsNotExist(err) {
		return attempt, "", nil
	}
	if err != nil {
		return attempt, "", err
	}
	var session string
	if err := json.Unmarshal(data, &session); err != nil {
		return attempt, "", err
	}
	return attempt, session, nil
}

func CancelProtectionAttempt(id string) error {
	dir, err := protectionDir(id)
	if err != nil {
		return err
	}
	err = os.Remove(filepath.Join(dir, "attempt.json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(filepath.Join(dir, "observed.json"))
	if workspace, err := protectionWorkspace(id); err == nil {
		_ = os.Remove(workspace)
	}
	_ = os.Remove(dir)
	return nil
}

// ObserveProtectionStart consumes only a validated SessionStart from an
// installed adapter in the short-lived workspace created for the test.
func ObserveProtectionStart(provider, cwd, session string, now time.Time) {
	id, matched := strings.CutPrefix(filepath.Base(cwd), protectionWorkspacePrefix)
	if len(session) == 0 || len(session) > 1024 || !matched {
		return
	}
	dir, err := protectionDir(id)
	if err != nil {
		return
	}
	attempt, err := readProtectionAttempt(dir, now)
	if err != nil || attempt.Provider != provider {
		return
	}
	switch attempt.Surface {
	case "bundled":
		if os.Getenv("OPENBOX_PROTECTION_ATTEMPT") != id {
			return
		}
	case "external":
		if os.Getenv("OPENBOX_PROTECTION_ATTEMPT") != "" {
			return
		}
	default:
		return
	}
	canonical, err := filepath.EvalSymlinks(cwd)
	if err != nil || canonical != attempt.Workspace {
		return
	}
	config, err := protectionConfig(provider)
	if err != nil || config != attempt.Config {
		return
	}
	_ = writeProtectionFile(filepath.Join(dir, "observed.json"), session)
}

func readProtectionAttempt(dir string, now time.Time) (ProtectionAttempt, error) {
	var attempt ProtectionAttempt
	data, err := readProtectionFile(filepath.Join(dir, "attempt.json"))
	if err != nil {
		return attempt, err
	}
	if err := json.Unmarshal(data, &attempt); err != nil {
		return attempt, err
	}
	if !now.Before(attempt.ExpiresAt) {
		return attempt, errors.New("protection test expired; start a new test session")
	}
	return attempt, nil
}

func cleanProtectionAttempts(root string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err == nil && entry.IsDir() && now.Sub(info.ModTime()) > protectionAttemptLifetime {
			_ = CancelProtectionAttempt(entry.Name())
		}
	}
}

func readProtectionFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if len(data) > limit {
		return nil, errors.New("protection attempt file exceeds its limit")
	}
	return data, err
}

func writeProtectionFile(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return atomicWriteFile(path, data, 0600)
}
