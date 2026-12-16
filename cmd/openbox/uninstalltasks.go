package main

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/muse"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/gateway"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// Only the Windows uninstaller has a scheduler inventory. A descriptor can
// disappear before its registered task, so the inventory comes from the OS.
var listUninstallTasks func(home string) ([]uninstallTask, error)

// Only the two SID-qualified registrations from the earlier setup can refer
// to the same descriptors as today's scheduler.
var listEarlierSetupTasks func(home string) ([]uninstallTask, error)

func checkEarlierWindowsSetup(home string) error {
	if listEarlierSetupTasks == nil {
		return nil
	}
	tasks, err := listEarlierSetupTasks(home)
	if err != nil {
		return fmt.Errorf("check earlier Windows setup tasks: %w", err)
	}
	if len(tasks) > 0 {
		return fmt.Errorf("finish Uninstall in OpenBox before starting setup again: an earlier Windows task is still registered at %s", tasks[0].path)
	}
	return nil
}

type uninstallTask struct {
	lane, path string
	// The OS adapter checks the registration still has the inspected definition
	// before stopping it, and verifies that unregister actually removed it.
	remove func() error
}

type taskRemovalError struct{ error }

func removeLaneTasks(tasks []uninstallTask, lane string) error {
	var failures []error
	for _, task := range tasks {
		if task.lane == lane {
			if err := task.remove(); err != nil {
				failures = append(failures, fmt.Errorf("scheduled task %s: %w", task.path, err))
			}
		}
	}
	if err := errors.Join(failures...); err != nil {
		return taskRemovalError{err}
	}
	return nil
}

// Use the installed engine's identity even when the bundled CLI runs cleanup.
// A same-named task with a different principal, program or invocation stays.
func verifyLaneTask(home, lane string, sameAccount bool, executable string, args []string, setupName, setupDefinition bool) error {
	if !sameAccount {
		return errors.New("the task principal does not match the current Windows account")
	}
	if !installedTaskCLI(home, executable) {
		return errors.New("the task action must run this account's installed .local\\bin\\openbox.exe")
	}
	if setupName || (len(args) > 0 && args[0] == "windows-task") {
		if setupName && setupDefinition && (lane == "scanner" || lane == "telemetry") && slices.Equal(args, []string{"windows-task", lane}) {
			return nil
		}
		return errors.New("the task does not match the earlier Windows setup registration and logon trigger")
	}
	if !ownedTaskArgs(home, lane, args) {
		return fmt.Errorf("the task arguments do not match an OpenBox %s service", lane)
	}
	return nil
}

func installedTaskCLI(home, executable string) bool {
	return strings.EqualFold(filepath.Clean(executable), filepath.Join(home, ".local", "bin", "openbox.exe"))
}

// Build the permitted options from the lane renderers. Provider options can
// survive the settings that selected them, so inspect paths independently of
// which hooks or routing records are still present today.
func ownedTaskArgs(home, lane string, args []string) bool {
	if len(args) == 0 || args[0] != lane {
		return false
	}
	settings := claudeSettingsPath(home)
	var spec laneservice.Spec
	switch lane {
	case "scanner":
		root, err := devconfig.Home()
		if err != nil {
			return false
		}
		dir := store.Dir(root)
		spec = laneservice.Scanner(store.SocketPath(dir), dir, false)
	case "telemetry":
		spec = laneservice.Telemetry("", settings, false).
			WithCodexSettings(providers.CodexConfigTOMLPath()).WithCodexSessions(providers.CodexSessionsRoot()).
			WithMuseSettings(providers.MuseSettingsPath()).WithMuseSessions(muse.SessionLogRoot()).WithPACRecord(activation.RecordPath(home))
	case "gateway":
		spec = laneservice.Gateway("", gateway.DefaultUpstream, settings, false)
	case "transport":
		spec = laneservice.Transport("", settings, false).WithProviders([]string{}).
			WithCodexSettings(providers.CodexConfigTOMLPath()).WithMuseSettings(providers.MuseSettingsPath()).WithPACRecord(activation.RecordPath(home))
	default:
		return false
	}
	options := map[string]string{}
	rendered := spec.Argv("openbox.exe")[2:]
	for i := 0; i < len(rendered); i += 2 {
		options[rendered[i]] = rendered[i+1]
	}
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		key := args[i]
		if seen[key] {
			return false
		}
		seen[key] = true
		if key == laneservice.VerboseFlag {
			continue
		}
		expected, ok := options[key]
		i++
		if !ok || i >= len(args) {
			return false
		}
		value := args[i]
		switch key {
		case "--addr":
			host, port, err := net.SplitHostPort(value)
			number, errPort := strconv.ParseUint(port, 10, 16)
			ip, _ := netip.ParseAddr(host)
			if err != nil || errPort != nil || number == 0 || (!ip.IsLoopback() && !strings.EqualFold(host, "localhost")) {
				return false
			}
		case laneservice.ProvidersFlag:
			for _, p := range strings.Split(value, ",") {
				if value != "" && !slices.Contains([]string{"claude-code", "codex", "muse"}, p) {
					return false
				}
			}
		default:
			if value != expected && !(filepath.IsAbs(expected) && strings.EqualFold(filepath.Clean(value), filepath.Clean(expected))) {
				return false
			}
		}
	}
	if lane == "scanner" {
		return seen["--socket"] && seen["--safety-dir"] && seen["--shutdown-grace"]
	}
	return seen["--addr"] && seen["--shutdown-grace"] && (lane != "gateway" || seen["--upstream"])
}
