//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

// ensureResources fills the missing unit on an already configured installation.
// Existing units, supervisor overrides, and foreground servers belong to their
// current lifecycle owner. Only regular setup may replace them.
func (a *app) ensureResources(deadline time.Time) (string, error) {
	if deadline.IsZero() {
		deadline = time.Now().Add(time.Minute)
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	read := func(name string, args ...string) (string, error) { return resourceSupervisor(ctx, name, args...) }
	home, err := devconfig.Home()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(home); errors.Is(err, os.ErrNotExist) {
		return "not_configured", nil
	} else if err != nil {
		return "", err
	}
	unlock, err := lockProtection(home)
	if err != nil {
		return "", err
	}
	defer unlock()
	if lifecycle, err := readProtection(home); err != nil {
		return "", err
	} else if lifecycle != nil {
		return "protection_suspended", nil
	}
	if !slices.ContainsFunc(installedTools(), hooksInstalled) {
		return "not_configured", nil
	}
	pending, err := setupPending()
	if err != nil {
		return "", err
	}
	if pending["recovery_required"] == true {
		return "setup_pending", nil
	}
	id := identityOf(resourcesUnitSpec(), a.homeDir())
	if _, err := os.Lstat(id.unitPath); err == nil {
		return "preserved", nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	socket := lane.SocketPath(resourcesDir(home))
	if exists, err := existingResourceSocket(socket, deadline); err != nil {
		return "", err
	} else if exists {
		return "preserved", nil
	}
	missing, err := resourceRegistrationMissing(runtime.GOOS, id, read)
	if err != nil {
		return "", err
	}
	if !missing {
		return "preserved", nil
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := a.installResources(laneservice.Resources(resourcesDir(home), false), socket, ctx); err != nil {
		return "", err
	}
	return "installed", nil
}

func existingResourceSocket(socket string, deadline time.Time) (bool, error) {
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return false, fmt.Errorf("unexpected file at the resource socket path; left unchanged")
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, context.DeadlineExceeded
		}
		if _, err := fetchResourcesStatus(socket, min(time.Second, remaining)); err != nil {
			return false, fmt.Errorf("an existing resource socket does not answer; left unchanged: %w", err)
		}
		return true, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	return false, nil
}

var resourceSupervisor = func(ctx context.Context, name string, args ...string) (string, error) {
	var out bytes.Buffer
	err := runSupervisorContext(ctx, name, &out, args...)
	return out.String(), err
}

func resourceRegistrationMissing(goos string, id laneIdentity, read func(string, ...string) (string, error)) (bool, error) {
	if goos == "darwin" {
		domain := "gui/" + currentUID()
		if disabled, err := launchAgentDisabledWith(read, domain, id.launchdLabel, false); err != nil || disabled {
			return false, err
		}
		job, err := readLaunchAgentJobWith(read, domain+"/"+id.launchdLabel)
		return job.program == "" && err == nil, err
	}
	// systemd also loads vendor and runtime units outside the user unit
	// directory. A removed unit file can still have an active registration.
	out, err := read("systemctl", "--user", "show", "--property=LoadState,ActiveState", id.systemdUnit)
	fields := strings.Fields(out)
	if slices.Contains(fields, "LoadState=not-found") && slices.Contains(fields, "ActiveState=inactive") {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if len(fields) != 2 || !slices.ContainsFunc(fields, func(s string) bool { return strings.HasPrefix(s, "LoadState=") }) ||
		!slices.ContainsFunc(fields, func(s string) bool { return strings.HasPrefix(s, "ActiveState=") }) {
		return false, fmt.Errorf("could not determine systemd state of %s", id.systemdUnit)
	}
	return false, nil
}
