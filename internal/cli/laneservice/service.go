package laneservice

import (
	"fmt"
	"strings"

	"github.com/kardianos/service"
)

//   - **the unit content.** Both bodies are still rendered by unit.go and
//     handed to the library as its own template overrides.
//   - **the install ordering, the readiness proof, the rollback, or the env
//     activation record.** Those live in the caller and are the safety
//     property: unit → start → prove listening → env, and any failure after
//     the install removes the unit again.

func (s Spec) serviceName(goos, homeDir string) (string, error) {
	switch goos {
	case "darwin":
		return s.LaunchdLabel(homeDir), nil
	case "linux":
		return s.SystemdName, nil
	default:
		return "", s.UnsupportedPlatform(goos)
	}
}

type controlOnly struct{}

func (controlOnly) Start(service.Service) error { return nil }
func (controlOnly) Stop(service.Service) error  { return nil }

// New returns the supervisor handle for this lane on this platform.
func (s Spec) New(goos, homeDir, binPath string) (service.Service, error) {
	if goos == "windows" {
		return newWindowsTaskService(s, homeDir, binPath)
	}
	name, err := s.serviceName(goos, homeDir)
	if err != nil {
		return nil, err
	}
	argv := s.Argv(binPath)
	cfg := &service.Config{
		Name:        name,
		DisplayName: s.DisplayName,
		Description: s.ServiceDescription,
		Executable:  binPath,
		Arguments:   argv[1:],
		Option: service.KeyValue{
			"UserService":   true,
			"LaunchdConfig": s.LaunchdPlist(homeDir, binPath),
			"SystemdScript": s.SystemdUnit(binPath),
			"KeepAlive":     true,
			"RunAtLoad":     true,
			"Restart":       "always",
		},
	}
	return service.New(controlOnly{}, cfg)
}

// Install writes the unit. On macOS it is written directly to
// LaunchdPath(homeDir): the library resolves LaunchAgents from the account's
// home in the user database, not from homeDir, so a second home on the same
// account would have its plist written into, and later removed from, the
// account's real LaunchAgents while launchctl was handed a path that does not
// exist. Elsewhere it goes through the library.
func (s Spec) Install(goos, homeDir, binPath string) error {
	if goos == "darwin" {
		if _, err := s.WriteUnit(goos, homeDir, binPath); err != nil {
			return fmt.Errorf("laneservice: installing the %s unit for %s: %w", goos, s.LaunchdLabel(homeDir), err)
		}
		return nil
	}
	svc, err := s.New(goos, homeDir, binPath)
	if err != nil {
		return err
	}
	if err := svc.Install(); err != nil {
		return fmt.Errorf("laneservice: installing the %s unit for %s: %w", goos, s.Label, err)
	}
	return nil
}

// Reinstall writes the unit, replacing one that is already there. The file
// write this replaced used os.WriteFile, which overwrites, and that difference
// is load-bearing rather than cosmetic: re-running the install is how a unit
// written by an older binary gets refreshed.
func (s Spec) Reinstall(goos, homeDir, binPath string) error {
	if goos == "windows" {
		return s.Install(goos, homeDir, binPath)
	}
	if err := s.Uninstall(goos, homeDir); err != nil {
		return err
	}
	return s.Install(goos, homeDir, binPath)
}

// Uninstall removes the unit. Absent is success: removal must be safe to run
// on a machine that never had one. On macOS it removes LaunchdPath(homeDir)
// and nothing else; stopping the job is the caller's, by its own label (the
// library's uninstall would unload the account home's plist instead).
func (s Spec) Uninstall(goos, homeDir string) error {
	if goos == "darwin" {
		if _, err := s.RemoveUnit(goos, homeDir); err != nil {
			return fmt.Errorf("laneservice: removing the %s unit for %s: %w", goos, s.LaunchdLabel(homeDir), err)
		}
		return nil
	}
	svc, err := s.New(goos, homeDir, "")
	if err != nil {
		return err
	}
	if err := svc.Uninstall(); err != nil {
		if IsNotInstalled(err) {
			return nil
		}
		return fmt.Errorf("laneservice: removing the %s unit for %s: %w", goos, s.Label, err)
	}
	return nil
}

// IsNotInstalled reports whether an Uninstall error means there was nothing to
// remove. Matched on the message because the library returns a bare formatted
// error for a missing unit rather than something wrapping fs.ErrNotExist, so
// errors.Is cannot see it.
func IsNotInstalled(err error) bool {
	if err == nil {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, sub := range []string{"no such file", "not installed", "does not exist"} {
		if strings.Contains(msg, sub) {
			return true
		}
	}
	return false
}
