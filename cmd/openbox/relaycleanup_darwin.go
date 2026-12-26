package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func managedRelayInstalled() bool {
	return fileExists(relayRootPath()) && fileExists(relayDaemonPath)
}

func relayLegacyPaths(home string) ([]string, error) {
	dir, err := devconfig.Home()
	if err != nil {
		return nil, err
	}
	cert, key := transport.CAPaths(dir)
	return []string{laneservice.Transport("", "", false).LaunchdPath(home), key, cert}, nil
}

func legacyRelayFilesPresent(home string) bool {
	paths, err := relayLegacyPaths(home)
	if err != nil {
		return true
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return true
		}
	}
	return false
}

func remainingRelayTrust(ctx context.Context, active bool) (bool, error) {
	dir, err := os.MkdirTemp("", "openbox-relay-inventory-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	state, err := readRetirementState(retirementCommand(ctx), dir)
	if err != nil {
		return false, err
	}
	// Only the privileged pass reads the protected retirement history.
	// Recheck the public certificates and trust domains independently here.
	if active {
		roots, err := retirementRoots(relayRootPath())
		if err != nil || len(roots) != 1 {
			return false, errRelayUnavailable
		}
		ids, err := state.candidates(roots[0], nil, nil)
		return len(ids) > 0, err
	}
	ids, err := state.candidates(nil, nil, nil)
	return len(ids) > 0, err
}

// Keep machine-wide files and certificate trust separate from the routing
// probe so proxy tests never inspect the developer's trust settings.
var orphanRelayArtifacts = func(ctx context.Context, home string) (bool, error) {
	paths, err := relayLegacyPaths(home)
	if err != nil {
		return false, err
	}
	for _, path := range append(paths, relayRootPath(), relayGrantPath(), relayDaemonPath) {
		if _, err := os.Lstat(path); err == nil {
			return true, nil
		} else if !os.IsNotExist(err) {
			return false, err
		}
	}
	if err = checkUserRelayTrust(ctx); err != nil {
		return false, err
	}
	return remainingRelayTrust(ctx, false)
}

func orphanRelayEntry(home string) (*activation.SystemEntry, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	orphan := &activation.SystemEntry{ManagedRelay: true, PACURL: systemPACURL(transport.DefaultAddr)}
	pending, err := orphanRelayArtifacts(ctx, home)
	if err != nil {
		return nil, err
	}
	if pending {
		return orphan, nil
	}
	// Routing outlives the files when a record is lost part-way through a
	// removal. Refusing here would leave no step that could ever clear it.
	if err = relayRoutingClear(ctx); errors.Is(err, errRelayStillRouted) {
		return orphan, nil
	}
	return nil, err
}

// Only the protected receipt can recover prior proxy values when the
// developer's activation record has been lost. With no receipt either, the
// prior value is unknown, so each service whose URL is exactly the Relay's is
// cleared; every other service is left alone.
func recoverOrphanRelayScopes(ctx context.Context, uid int, entry *activation.SystemEntry) error {
	if !entry.ManagedRelay || len(entry.Scopes) != 0 {
		return nil
	}
	r, err := loadRelayReceipt(uid)
	if err != nil {
		return err
	}
	if len(r.Scopes) > 0 {
		entry.Scopes = r.Scopes
		return nil
	}
	live, err := activation.LiveSystemPAC(ctx, systemPACRunner)
	if err != nil {
		return err
	}
	for _, state := range live {
		if state.URLPresent && state.URL == entry.PACURL {
			entry.Scopes = append(entry.Scopes, activation.ProxyScope{Service: state.Service})
		}
	}
	return nil
}

func cleanupLegacyRelay(ctx context.Context, ap activation.AdminPlan) error {
	active := ap.Purpose == activation.AdminPurposeActivate
	if !active {
		if err := relayRoutingClear(ctx); err != nil {
			return err
		}
		for _, path := range []string{relayRootPath(), relayGrantPath(), relayDaemonPath} {
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				return errors.New("protected Relay removal has not completed")
			}
		}
		job, err := readLaunchAgentJob(relayDaemonJob)
		if err != nil || job.program != "" {
			return errors.New("cannot verify Relay daemon removal")
		}
	}
	job, err := readLaunchAgentJob(fmt.Sprintf("gui/%d/%s", os.Getuid(), laneservice.Transport("", "", false).LaunchdLabel(ap.Home)))
	if err != nil || job.program != "" {
		return errors.New("cannot verify legacy Relay shutdown")
	}
	pending, err := remainingRelayTrust(ctx, active)
	if err != nil {
		return err
	}
	if pending {
		return errors.New("legacy Relay certificates still need administrator review")
	}
	return removeLegacyRelayFiles(ap.Home)
}

// Check all files before removing any. Never open a legacy private key, follow
// a substituted directory, or remove an unrelated launch agent.
func removeLegacyRelayFiles(home string) error {
	paths, err := relayLegacyPaths(home)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return err
	}
	defer root.Close()
	type target struct {
		name string
		fi   os.FileInfo
	}
	var files []target
	for i, path := range paths {
		name, err := filepath.Rel(home, path)
		if err != nil || !filepath.IsLocal(name) {
			if _, statErr := os.Lstat(path); os.IsNotExist(statErr) {
				continue
			}
			return errors.New("Relay data outside the account home needs manual cleanup")
		}
		fi, err := root.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			info, err := root.Lstat(parent)
			if err != nil || !info.IsDir() {
				return fmt.Errorf("unsafe Relay cleanup directory %s", parent)
			}
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != os.Getuid() || st.Nlink != 1 || !fi.Mode().IsRegular() {
			return fmt.Errorf("unsafe Relay cleanup file %s", name)
		}
		if i == 0 {
			raw, err := activation.ReadOwnedFile(path, os.Getuid())
			if err != nil {
				return err
			}
			job, err := readLaunchAgent(raw)
			if err != nil || job.label != laneservice.Transport("", "", false).LaunchdLabel(home) || job.argv[1].value != "transport" || filepath.Base(job.executable()) != "openbox" {
				return errors.New("unexpected legacy Relay agent. Review its ownership before retrying")
			}
		}
		files = append(files, target{name, fi})
	}
	for _, file := range files {
		now, err := root.Lstat(file.name)
		if err != nil || !os.SameFile(now, file.fi) {
			return fmt.Errorf("Relay cleanup file changed: %s", file.name)
		}
		if err = root.Remove(file.name); err != nil {
			return err
		}
		if _, err = root.Lstat(file.name); !os.IsNotExist(err) {
			return fmt.Errorf("could not verify removal of %s", file.name)
		}
	}
	return nil
}
