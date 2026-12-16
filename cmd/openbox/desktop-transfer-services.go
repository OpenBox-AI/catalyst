package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/durablefs"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const transferServicesFile = "transfer-services.json"

type transferService struct {
	Label      string
	PID        int `json:",omitempty"`
	Definition string
	Task       *laneservice.WindowsTaskState `json:",omitempty"`
}

func lockTransferOperation(ctx context.Context, home string) (func(), error) {
	return acquireDesktopTransferLock(filepath.Join(home, ".transfer-operation.lock"), func(lock *flock.Flock) (bool, error) {
		return lock.TryLockContext(ctx, 25*time.Millisecond)
	})
}

func transferServiceIdentities(account string) []laneIdentity {
	return []laneIdentity{
		gatewayIdentity(account),
		identityOf(laneservice.Telemetry("", "", false), account),
		identityOf(laneservice.Transport("", "", false), account),
	}
}

func transferServiceDefinition(id laneIdentity) (string, []string, map[string]string, error) {
	raw, err := devconfig.ReadRegularNoFollow(id.unitPath, 256<<10)
	if err != nil {
		return "", nil, nil, err
	}
	args := parseUnitArgs(runtime.GOOS, string(raw))
	verb := strings.TrimPrefix(id.serviceLabel, "ai.openbox.")
	if len(args) < 2 || args[1] != verb || !filepath.IsAbs(args[0]) {
		return "", nil, nil, errors.New("unrecognized OpenBox service definition")
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), args, transferUnitEnvironment(string(raw)), nil
}

func transferUnitEnvironment(definition string) map[string]string {
	env := make(map[string]string)
	switch runtime.GOOS {
	case "darwin":
		for _, key := range []string{devconfig.EnvHome, trace.EnvDir, devconfig.EnvEnforcementFile, advisoryFileEnvKey} {
			if _, after, ok := strings.Cut(definition, "<key>"+key+"</key>"); ok {
				value, _, _ := strings.Cut(strings.TrimSpace(after), "</string>")
				env[key] = html.UnescapeString(strings.TrimPrefix(value, "<string>"))
			}
		}
	case "linux":
		for line := range strings.Lines(definition) {
			if after, ok := strings.CutPrefix(line, "Environment="); ok {
				addSystemdEnvironment(env, strings.TrimSpace(after))
			}
		}
	}
	return env
}

func addSystemdEnvironment(env map[string]string, definition string) {
	for _, word := range splitSystemdWords(definition) {
		if key, value, ok := strings.Cut(word, "="); ok {
			env[key] = value
		}
	}
}

func transferServiceCoordinatesMatch(account, home string, env map[string]string) bool {
	config := devconfig.ConfigDir()
	for _, path := range []struct{ key, defaultPath, destination string }{
		{devconfig.EnvHome, filepath.Join(account, ".openbox"), home},
		{trace.EnvDir, filepath.Join(config, "trace"), resolveTraceDir(os.Getenv)},
		{devconfig.EnvEnforcementFile, filepath.Join(config, "enforcements.jsonl"), hookflow.DefaultEnforcementPath()},
		{advisoryFileEnvKey, filepath.Join(config, "advisories.jsonl"), hookflow.DefaultAdvisoryPath()},
	} {
		configured := env[path.key]
		if configured == "" {
			configured = path.defaultPath
		}
		if !sameTransferServiceHome(configured, path.destination) {
			return false
		}
	}
	return true
}

func sameTransferServiceHome(configured, destination string) bool {
	if !filepath.IsAbs(configured) {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(canonicalDir(configured), canonicalDir(destination))
	}
	return canonicalDir(configured) == canonicalDir(destination)
}

func transferServiceActive(id laneIdentity, home string, args []string) (bool, int, error) {
	switch runtime.GOOS {
	case "darwin":
		doc, err := readSupervisor("launchctl", "print", "gui/"+currentUID()+"/"+id.launchdLabel)
		if launchdPrintSaysAbsent(err) {
			return false, 0, nil
		}
		if err != nil {
			return false, 0, err
		}
		var path, program string
		var pid int
		env := make(map[string]string)
		var arguments []string
		var inArguments bool
		for line := range strings.Lines(doc) {
			line = strings.TrimSuffix(line, "\n")
			if line == "\targuments = {" {
				inArguments = true
				continue
			}
			if inArguments {
				inArguments = line != "\t}"
				if inArguments {
					arguments = append(arguments, strings.TrimPrefix(line, "\t\t"))
				}
				continue
			}
			if fields, ok := strings.CutPrefix(line, "\t\t"); ok {
				if key, value, ok := strings.Cut(fields, " => "); ok {
					env[key] = value
				}
			}
			if v, ok := strings.CutPrefix(line, "\tpath = "); ok {
				path = v
			}
			if v, ok := strings.CutPrefix(line, "\tprogram = "); ok {
				program = v
			}
			if v, ok := strings.CutPrefix(line, "\tpid = "); ok {
				pid, _ = strconv.Atoi(v)
			}
		}
		if filepath.Clean(path) != filepath.Clean(id.unitPath) || filepath.Clean(program) != filepath.Clean(args[0]) ||
			len(arguments) < 2 || arguments[1] != args[1] || !transferServiceCoordinatesMatch(id.homeDir, home, env) {
			return false, 0, errors.New("loaded launchd job differs from the OpenBox service definition")
		}
		return true, pid, nil
	case "linux":
		doc, err := readSupervisor("systemctl", "--user", "show", "--property=ActiveState,FragmentPath,ExecStart,Environment", id.systemdUnit)
		if err != nil {
			return false, 0, err
		}
		fields := make(map[string]string)
		for line := range strings.Lines(doc) {
			key, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
			fields[key] = value
		}
		switch fields["ActiveState"] {
		case "inactive", "failed":
			return false, 0, nil
		case "":
			return false, 0, errors.New("systemd did not report the service state")
		}
		exec, startsWithPath := strings.CutPrefix(fields["ExecStart"], "{ path=")
		program, tail, ok := strings.Cut(exec, " ;")
		env := make(map[string]string)
		addSystemdEnvironment(env, fields["Environment"])
		if filepath.Clean(fields["FragmentPath"]) != filepath.Clean(id.unitPath) ||
			!transferServiceCoordinatesMatch(id.homeDir, home, env) || !startsWithPath || !ok || filepath.Clean(program) != filepath.Clean(args[0]) || strings.Contains(tail, "{ path=") {
			return false, 0, errors.New("loaded systemd unit differs from the OpenBox service definition")
		}
		return true, 0, nil
	default:
		return false, 0, nil
	}
}

func transferServiceSnapshot(id laneIdentity, home string) (transferService, bool, error) {
	service := transferService{Label: id.serviceLabel}
	if id.unitPath == "" {
		return service, false, nil
	}
	if runtime.GOOS == "windows" {
		task, err := laneservice.WindowsSnapshotTask(id.homeDir, id.serviceLabel)
		service.Task = &task
		if err != nil || !task.Exists || (!task.Enabled && !task.Running) {
			return service, false, err
		}
		config, err := laneservice.ReadWindowsTaskConfig(id.unitPath)
		if err != nil {
			return service, false, err
		}
		if !transferServiceCoordinatesMatch(config.Home, home, config.Env) {
			return service, false, errors.New("another OpenBox data home has a registered writer")
		}
		return service, true, nil
	}
	definition, args, env, err := transferServiceDefinition(id)
	if errors.Is(err, os.ErrNotExist) {
		return service, false, nil
	}
	if err != nil {
		return service, false, err
	}
	active, pid, err := transferServiceActive(id, home, args)
	if err != nil || !active {
		return service, false, err
	}
	if !transferServiceCoordinatesMatch(id.homeDir, home, env) {
		// Journals may be shared even when SQLite homes differ. Preserve
		// the running service and refuse to replace its possible targets.
		return service, false, errors.New("another OpenBox data home has a loaded writer")
	}
	service.Definition = definition
	service.PID = pid
	return service, true, nil
}

func writeTransferServices(home string, services []transferService) error {
	raw, err := json.Marshal(services)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(filepath.Join(home, transferServicesFile), raw, 0o600); err != nil {
		return err
	}
	return durablefs.SyncDir(home)
}

func readTransferServices(home string) ([]transferService, error) {
	raw, err := devconfig.ReadRegularNoFollow(filepath.Join(home, transferServicesFile), 4<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var services []transferService
	if err := decodeTransferJSON(raw, &services); err != nil || len(services) == 0 {
		return nil, errors.New("invalid restore service journal")
	}
	return services, nil
}

func suspendTransferServices(account, home string) error {
	var services []transferService
	ids := transferServiceIdentities(account)
	for _, id := range ids {
		service, active, err := transferServiceSnapshot(id, home)
		if err != nil {
			return err
		}
		if active {
			services = append(services, service)
		}
	}
	if len(services) == 0 {
		return nil
	}
	// Record the original supervisor state before the first stop. Recovery
	// can resume the same jobs even if this process exits during restore.
	if err := writeTransferServices(home, services); err != nil {
		return err
	}
	return suspendRecordedTransferServices(account, home, services)
}

func suspendRecordedTransferServices(account, home string, services []transferService) error {
	return visitTransferServices(transferServiceIdentities(account), services, func(id laneIdentity, service transferService) error {
		if service.Task != nil {
			_, err := laneservice.WindowsQuiesceTaskForRecovery(account, id.serviceLabel, *service.Task, nil)
			return err
		}
		_, args, _, err := transferServiceDefinition(id)
		if err != nil {
			return err
		}
		active, _, err := transferServiceActive(id, home, args)
		if err != nil || !active {
			return err
		}
		if runtime.GOOS == "linux" {
			return run("systemctl", "--user", "stop", id.systemdUnit)
		}
		return stopUnit(id)
	})
}

func visitTransferServices(ids []laneIdentity, services []transferService, visit func(laneIdentity, transferService) error) error {
	seen := make(map[string]bool)
	for _, service := range services {
		var id laneIdentity
		for _, candidate := range ids {
			if candidate.serviceLabel == service.Label {
				id = candidate
				break
			}
		}
		if id.unitPath == "" || seen[service.Label] || (service.Task != nil) != (runtime.GOOS == "windows") {
			return errors.New("unrecognized OpenBox service in restore recovery")
		}
		seen[service.Label] = true
		if service.Task == nil {
			definition, _, _, err := transferServiceDefinition(id)
			if err != nil || definition != service.Definition {
				return errors.New("OpenBox service definition changed during restore")
			}
		}
		if err := visit(id, service); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) resumeTransferServices(home string) error {
	services, err := readTransferServices(home)
	if err != nil || len(services) == 0 {
		return err
	}
	account := a.homeDir()
	if err := visitTransferServices(transferServiceIdentities(account), services, func(id laneIdentity, service transferService) error {
		if service.Task != nil {
			return laneservice.WindowsResumeTask(account, id.serviceLabel, *service.Task)
		}
		if runtime.GOOS == "linux" {
			return run("systemctl", "--user", "start", id.systemdUnit)
		}
		_, args, _, err := transferServiceDefinition(id)
		if err != nil {
			return err
		}
		active, _, err := transferServiceActive(id, home, args)
		if err != nil || active {
			return err
		}
		return a.loadUnit(id)
	}); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(home, transferServicesFile)); err != nil {
		return err
	}
	return durablefs.SyncDir(home)
}

// A stopped supervisor can briefly still report its label. The transfer
// writer lease also waits for the underlying process to release its files.
func waitForTransferServices(ctx context.Context, account, home string) error {
	services, err := readTransferServices(home)
	if err != nil {
		return err
	}
	for {
		active := false
		for _, id := range transferServiceIdentities(account) {
			_, running, err := transferServiceSnapshot(id, home)
			if err != nil {
				return err
			}
			active = active || running
		}
		for _, service := range services {
			active = active || setupProcessAlive(service.PID)
		}
		if !active {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
