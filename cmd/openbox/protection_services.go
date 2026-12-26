package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

type protectionService struct {
	Name    string                        `json:"name"`
	Digest  string                        `json:"digest"`
	Loaded  bool                          `json:"loaded"`
	Address string                        `json:"address,omitempty"`
	Task    *laneservice.WindowsTaskState `json:"windows_task,omitempty"`
}

func protectionServices() []laneservice.Spec {
	return []laneservice.Spec{
		scannerUnitSpec(),
		laneservice.LegacyLMS(),
		laneservice.Gateway("", "", "", false),
		laneservice.Telemetry("", "", false),
		laneservice.Transport("", "", false),
	}
}

func protectionServiceIdentity(home, name string) (laneIdentity, error) {
	for _, spec := range protectionServices() {
		if spec.Label == name {
			return identityOf(spec, home), nil
		}
	}
	return laneIdentity{}, errors.New("unknown OpenBox service in the protection record")
}

func protectionJobLoaded(id laneIdentity) (bool, error) {
	err := run("launchctl", "print", "gui/"+currentUID()+"/"+id.launchdLabel)
	if launchdPrintSaysAbsent(err) {
		return false, nil
	}
	return err == nil, err
}

func protectionUnitDigest(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("OpenBox service definition must be a regular file")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func inventoryProtectionServices(home, openboxHome string) ([]protectionService, error) {
	if runtime.GOOS == "windows" {
		return inventoryProtectionTasks(home, openboxHome)
	}
	var services []protectionService
	for _, spec := range protectionServices() {
		id := identityOf(spec, home)
		if _, err := os.Lstat(id.unitPath + ".paused"); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("a suspended definition already exists for %s", spec.Label)
		}
		digest, err := protectionUnitDigest(id.unitPath)
		if errors.Is(err, os.ErrNotExist) {
			if loaded, err := protectionJobLoaded(id); err != nil || loaded {
				return nil, fmt.Errorf("cannot verify the %s service definition", spec.Label)
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		loaded, err := protectionJobLoaded(id)
		if err != nil {
			return nil, err
		}
		service := protectionService{Name: spec.Label, Digest: digest, Loaded: loaded}
		if loaded || spec.Label == laneservice.Transport("", "", false).Label {
			address, err := protectionServiceAddress(id)
			if err != nil {
				return nil, fmt.Errorf("read the %s listener: %w", spec.Label, err)
			}
			service.Address = address
		}
		services = append(services, service)
	}
	return services, nil
}

func protectionServiceAddress(id laneIdentity) (string, error) {
	if id.serviceLabel == laneservice.LegacyLMS().Label {
		return "", nil
	}
	raw, err := readSupervisor("/usr/bin/plutil", "-extract", "ProgramArguments", "json", "-o", "-", id.unitPath)
	if err != nil {
		return "", err
	}
	var args []string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return "", err
	}
	return protectionAddressFromArgs(id.serviceLabel, args)
}

func protectionAddressFromArgs(label string, args []string) (string, error) {
	flag := "--addr"
	if label == scannerUnitSpec().Label {
		flag = "--socket"
	}
	i := slices.Index(args, flag)
	if i < 0 || i+1 >= len(args) || args[i+1] == "" {
		return "", errors.New("missing listener address")
	}
	address := args[i+1]
	if flag == "--addr" {
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			return "", errors.New("listener address is not loopback")
		}
	} else if !filepath.IsAbs(address) {
		return "", errors.New("scanner socket path is not absolute")
	}
	return address, nil
}

func isProtectionRelayService(service protectionService) bool {
	return service.Name == laneservice.Transport("", "", false).Label
}

func protectionRelayAddress(services []protectionService) string {
	for _, svc := range services {
		if isProtectionRelayService(svc) {
			return svc.Address
		}
	}
	return ""
}

func protectionRelayKnown(services []protectionService, relay *activation.SystemEntry) bool {
	if relay.ManagedRelay {
		return relay.PACURL == systemPACURL(transport.DefaultAddr) && relay.CATrust != nil && relay.CATrust.CAPath == managedRootPEM() && len(relay.Providers) > 0
	}
	pacURL := relay.PACURL
	return slices.ContainsFunc(services, func(service protectionService) bool {
		return isProtectionRelayService(service) && service.Loaded &&
			service.Address != "" && systemPACURL(service.Address) == pacURL
	})
}

func protectionListenerOwned(id laneIdentity, address string) bool {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	job, err := readSupervisor("/bin/launchctl", "print", "gui/"+currentUID()+"/"+id.launchdLabel)
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(job, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "pid" || fields[1] != "=" {
			continue
		}
		pid, err := strconv.Atoi(fields[2])
		if err != nil || pid <= 1 {
			return false
		}
		out, err := readSupervisor("/usr/sbin/lsof", "-nP", "-a", "-p", fields[2], "-iTCP:"+port, "-sTCP:LISTEN", "-t")
		return err == nil && strings.TrimSpace(out) == fields[2]
	}
	return false
}

// moveProtectionUnit moves a retained LaunchAgent within its own directory.
// Linking first preserves a destination created concurrently. An interrupted
// move can leave both links, so a retry verifies their shared identity.
func moveProtectionUnit(source, target, want string) error {
	from, fromErr := protectionUnitDigest(source)
	to, toErr := protectionUnitDigest(target)
	switch {
	case errors.Is(fromErr, os.ErrNotExist) && toErr == nil && to == want:
		return nil
	case fromErr == nil && from == want && errors.Is(toErr, os.ErrNotExist):
		if err := os.Link(source, target); err != nil {
			return err
		}
		return os.Remove(source)
	case fromErr == nil && from == want && toErr == nil && to == want:
		fromFile, fromErr := os.Lstat(source)
		toFile, toErr := os.Lstat(target)
		if fromErr == nil && toErr == nil && os.SameFile(fromFile, toFile) {
			return os.Remove(source)
		}
		return errors.New("the OpenBox service definition has an unrelated copy")
	default:
		return errors.New("the OpenBox service definition changed during the operation")
	}
}

func (s *protectionRecord) pauseServices(home string) error {
	if runtime.GOOS == "windows" {
		return s.pauseTasks(home)
	}
	for _, service := range s.Services {
		id, err := protectionServiceIdentity(home, service.Name)
		if err != nil {
			return err
		}
		if err := stopUnit(id); err != nil {
			return fmt.Errorf("stop %s: %w", service.Name, err)
		}
		if err := waitForLaunchdJobAbsent("gui/"+currentUID()+"/"+id.launchdLabel, time.Now().Add(gatewayStopTimeout)); err != nil {
			return fmt.Errorf("could not verify that the %s service stopped: %w", service.Name, err)
		}
		if err := moveProtectionUnit(id.unitPath, id.unitPath+".paused", service.Digest); err != nil {
			return fmt.Errorf("suspend %s at login: %w", service.Name, err)
		}
	}
	return nil
}

func (s *protectionRecord) resumeServices(a *app, home string, afterRoutes bool) error {
	if runtime.GOOS == "windows" {
		return s.resumeTasks(home, afterRoutes)
	}
	for _, service := range s.Services {
		// Never restore a legacy Relay LaunchAgent after upgrading a paused install.
		if (a.managedRelay || (s.Relay != nil && s.Relay.ManagedRelay)) && isProtectionRelayService(service) {
			if afterRoutes {
				// A suspended legacy unit must not block every subsequent pause.
				if err := removePausedProtectionUnit(home, service); err != nil {
					return err
				}
			}
			continue
		}
		// The guard must not sweep a partially restored configuration.
		if (service.Name == scannerUnitSpec().Label) != afterRoutes {
			continue
		}
		id, err := protectionServiceIdentity(home, service.Name)
		if err != nil {
			return err
		}
		if err := moveProtectionUnit(id.unitPath+".paused", id.unitPath, service.Digest); err != nil {
			return fmt.Errorf("restore %s: %w", service.Name, err)
		}
		if !service.Loaded {
			continue
		}
		loaded, err := protectionJobLoaded(id)
		if err != nil {
			return err
		}
		if !loaded {
			if service.Address != "" && !afterRoutes {
				if busy, _ := portOccupied(service.Address); busy {
					return fmt.Errorf("the %s listen address is already in use", service.Name)
				}
			}
			if err := a.loadUnit(id); err != nil {
				return err
			}
		}
		if loaded, err := protectionJobLoaded(id); err != nil || !loaded {
			return fmt.Errorf("the %s service has not started yet", service.Name)
		}
		if service.Address == "" {
			continue
		}
		if afterRoutes {
			if err := waitForScannerFn(laneIdentity{}, service.Address, gatewayReadyTimeout); err != nil {
				return fmt.Errorf("the scanner could not prove readiness: %w", err)
			}
		} else if !waitForListenerFn(service.Address, gatewayReadyTimeout) || !protectionListenerOwned(id, service.Address) {
			return fmt.Errorf("the %s service is not listening", service.Name)
		}
	}
	return nil
}

func (s *protectionRecord) verifyPausedServices(home string) error {
	if runtime.GOOS == "windows" {
		return s.verifyPausedTasks(home)
	}
	for _, service := range s.Services {
		id, err := protectionServiceIdentity(home, service.Name)
		if err != nil {
			return err
		}
		if loaded, err := protectionJobLoaded(id); err != nil || loaded {
			return fmt.Errorf("the %s service is still loaded or could not be checked", service.Name)
		}
		if _, err := os.Lstat(id.unitPath); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("the %s service can still start at login", service.Name)
		}
		if digest, err := protectionUnitDigest(id.unitPath + ".paused"); err != nil || digest != service.Digest {
			return fmt.Errorf("the retained %s service definition could not be verified", service.Name)
		}
	}
	return nil
}

// A pause that still has its own administrator step must finish that change.
// An uninstall can always retry its own inventory after a cancelled prompt.
func (s *protectionRecord) canUninstall(userHome string) bool {
	switch s.Phase {
	case "paused":
		return s.AdminPlan == ""
	case "uninstalling":
		return true
	case "resuming":
		return s.AdminPlan == "" && s.interruptedUninstall(userHome)
	}
	return false
}

// A previous desktop uninstall could remove all suspended LaunchAgents and
// apply its hooks plan, then refuse admin-finalize. Following the old Resume
// instruction left a resuming record that cannot restore the missing units.
// Only admit a fresh uninstall confirmation when the removal plan survived
// and no service or proxy restoration is underway.
func (s *protectionRecord) interruptedUninstall(userHome string) bool {
	if runtime.GOOS != "darwin" || !filepath.IsAbs(userHome) ||
		!s.InventorySaved || !s.FilesDetached || len(s.Services) == 0 || (s.Relay != nil && !s.RelayDetached) {
		return false
	}
	if entry, err := activation.LoadSystemEntry(userHome); err != nil || entry != nil {
		return false
	}
	for _, service := range s.Services {
		id, err := protectionServiceIdentity(userHome, service.Name)
		if err != nil {
			return false
		}
		for _, path := range []string{id.unitPath, id.unitPath + ".paused"} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		if loaded, err := protectionJobLoaded(id); err != nil || loaded {
			return false
		}
	}
	dir := activation.AdminDir(userHome)
	plans, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, file := range plans {
		if !file.Type().IsRegular() || !strings.HasPrefix(file.Name(), "plan-") || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		plan, err := activation.LoadOwnAdminPlan(filepath.Join(dir, file.Name()), userHome)
		if err == nil && plan.Purpose == activation.AdminPurposeRemoveHooks {
			return true
		}
	}
	return false
}

// Checkpoint the handoff before removing the first retained service. A crash
// or a cancelled administrator prompt must leave a retryable removal, never
// a Resume that would try to reinstall the files just removed.
func (s *protectionRecord) beginUninstall(home, userHome string) error {
	if runtime.GOOS != "darwin" || s == nil {
		return nil
	}
	s.Phase, s.AdminPlan, s.ResumeOnLaunch = "uninstalling", "", false
	if err := s.save(home); err != nil {
		return err
	}
	for _, service := range s.Services {
		if err := removePausedProtectionUnit(userHome, service); err != nil {
			return err
		}
	}
	return nil
}

func removePausedProtectionUnit(userHome string, service protectionService) error {
	id, err := protectionServiceIdentity(userHome, service.Name)
	if err != nil {
		return err
	}
	if loaded, err := protectionJobLoaded(id); err != nil || loaded {
		return fmt.Errorf("cannot remove the paused %s definition while its job may be running", service.Name)
	}
	path := id.unitPath + ".paused"
	digest, err := protectionUnitDigest(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || digest != service.Digest {
		return errors.New("a paused OpenBox service definition changed")
	}
	return os.Remove(path)
}
