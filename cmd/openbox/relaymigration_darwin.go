package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func installRelayBridge() error {
	if !confirm.TeamIDLinked() {
		return errRelayUnavailable
	}
	if err := checkAdminEngine(); err != nil {
		return err
	}
	if err := verifyEngineSignature(devconfig.AdminEnginePath()); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	for _, base := range []string{filepath.Dir(exe), filepath.Join(filepath.Dir(exe), "../Resources")} {
		src, info, err := openEngineFile(filepath.Join(base, relayBridgeName))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		defer src.Close()
		if info.Size() <= 0 || info.Size() > 16<<20 {
			return errRelayUnavailable
		}
		dst, err := os.CreateTemp(relayDirectory(), ".bridge-")
		if err != nil {
			return err
		}
		defer os.Remove(dst.Name())
		n, err := io.CopyN(dst, src, info.Size())
		if err == nil && n == info.Size() {
			err = dst.Chmod(0755)
		}
		if err = errors.Join(err, dst.Sync(), dst.Close()); err != nil {
			return err
		}
		if err = verifyRelayLibrary(dst.Name()); err != nil {
			return err
		}
		return os.Rename(dst.Name(), relayBridge())
	}
	return verifyRelayLibrary(relayBridge())
}

func restoreRelayRouting(ctx context.Context, ap activation.AdminPlan, entry *activation.SystemEntry) error {
	if entry == nil || entry.PACURL != systemPACURL(transport.DefaultAddr) || entry.AdminPlan != ap.ID {
		return errors.New("relay: invalid pending network state")
	}
	ap.Purpose = activation.AdminPurposeDeactivate
	ap.Ops = nil
	for _, scope := range entry.Scopes {
		ap.Ops = append(ap.Ops, activation.AdminOp{Kind: activation.AdminOpRestoreScope, Args: map[string]string{"service": scope.Service}})
	}
	if err := activation.ApplyAdminPlan(ctx, systemPACRunner, ap, entry, activation.AdminCA{}, adminNow(), func(activation.AdminOpResult) {}); err != nil {
		return err
	}
	live, err := activation.LiveSystemPAC(ctx, systemPACRunner)
	if err != nil {
		return err
	}
	for _, state := range live {
		if state.Enabled && state.URL == entry.PACURL {
			return errors.New("relay: routing still active, keeping listener available")
		}
	}
	return nil
}

func quiesceLegacyRelay(ctx context.Context, ap activation.AdminPlan) error {
	spec := laneservice.Transport("", "", false)
	target := fmt.Sprintf("gui/%d/%s", ap.UID, spec.Label)
	job, err := readLaunchAgentJobWith(relayLaunchctl, target)
	if err != nil || job.program == "" {
		return err
	}
	if job.path != filepath.Join(ap.Home, "Library", "LaunchAgents", spec.Label+".plist") {
		return errors.New("relay: unexpected legacy service location")
	}
	if _, err = relayLaunchctl("launchctl", "bootout", target); err != nil {
		return err
	}
	for {
		job, err = readLaunchAgentJobWith(relayLaunchctl, target)
		if err != nil || job.program == "" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func approveRelayScope(ctx context.Context, providers []string) error {
	var lines []string
	for _, p := range providers {
		rows := transport.RowsFor(p)
		if len(rows) == 0 {
			return errRelayUnavailable
		}
		for _, r := range rows {
			name := r.Host
			if r.IncludeSubdomains {
				name += " and subdomains"
			}
			lines = append(lines, p+" — "+name)
		}
	}
	if len(lines) == 0 || len(lines) > 8 {
		return errRelayUnavailable
	}
	// The dialog receives only compiled provider names and host rules.
	text := "Allow OpenBox to install an SSL root and inspect traffic for these hosts? Existing Relay trust will be retired.\n\n" + strings.Join(lines, "\n")
	cmd := exec.CommandContext(ctx, "/usr/bin/osascript", "-e", `on run argv
 display dialog (item 1 of argv) with title "OpenBox Relay" buttons {"Cancel","Approve"} default button "Cancel" cancel button "Cancel" with icon caution
 end run`, text)
	cmd.Env = []string{relaySafePath}
	if cmd.Run() != nil {
		return errors.New("relay: approval declined or unavailable")
	}
	return nil
}

func prepareRelayMigration(ctx context.Context, ap activation.AdminPlan, entry *activation.SystemEntry) error {
	if err := approveRelayScope(ctx, entry.Providers); err != nil {
		return err
	}
	if err := restoreRelayRouting(ctx, ap, entry); err != nil {
		return err
	}
	if err := quiesceLegacyRelay(ctx, ap); err != nil {
		return err
	}
	if err := retireLegacyRelay(ctx, ap, entry.CATrust); err != nil {
		return err
	}
	return installRelayBridge()
}

func applyProtectedRelay(ap activation.AdminPlan, entry *activation.SystemEntry, report func(activation.AdminOpResult)) error {
	if entry == nil || entry.AdminPlan != ap.ID || ap.UID <= 0 || entry.PACURL != systemPACURL(transport.DefaultAddr) {
		return errRelayUnavailable
	}
	if err := ap.CheckFresh(adminNow()); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if ap.Purpose == activation.AdminPurposeDeactivate {
		return withRelayLock(func() error {
			if err := recoverOrphanRelayScopes(ctx, ap.UID, entry); err != nil {
				return err
			}
			if err := checkRelayRecoveryScopes(ap.UID, entry); err != nil {
				return err
			}
			if err := restoreRelayRouting(ctx, ap, entry); err != nil {
				return err
			}
			if err := quiesceLegacyRelay(ctx, ap); err != nil {
				return err
			}
			if err := retireLegacyRelay(ctx, ap, entry.CATrust); err != nil {
				return err
			}
			return stopManagedRelay(ap.UID)
		})
	}
	if !entry.ManagedRelay || !entry.Pending || ap.Purpose != activation.AdminPurposeActivate {
		return errRelayUnavailable
	}
	if err := activation.ValidateManagedActivation(*entry, ap); err != nil {
		return err
	}
	unlock, err := lockMacDesktopEngine(filepath.Dir(filepath.Dir(devconfig.AdminEnginePath())))
	if err != nil {
		return err
	}
	defer unlock()
	return runRelayTransaction(ctx, ap, entry, func(ca activation.AdminCA) error {
		if err := verifyRelayUserDomain(ap.UID); err != nil {
			return err
		}
		verify := ca.VerifyTLS
		ca.VerifyTLS = func() error {
			if err := verifyRelayUserDomain(ap.UID); err != nil {
				return err
			}
			return verify()
		}
		if err := activation.BindManagedRelay(entry, ca); err != nil {
			return err
		}
		return activation.ApplyAdminPlan(ctx, systemPACRunner, ap, entry, ca, adminNow(), report)
	})
}

// Administrator trust is not the only way a legacy issuer can remain active.
// Run as the developer and refuse to finalize over an unresolved user override.
func checkUserRelayTrust(ctx context.Context) error {
	if os.Geteuid() == 0 {
		return errRelayUnavailable
	}
	dir, err := os.MkdirTemp("", "relay-trust-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "user.plist")
	cmd := exec.CommandContext(ctx, "/usr/bin/security", "trust-settings-export", path)
	if _, err := cmd.Output(); err != nil {
		var ex *exec.ExitError
		if errors.As(err, &ex) && strings.HasSuffix(strings.TrimSpace(string(ex.Stderr)), ": No Trust Settings were found.") {
			return nil
		}
		return errors.New("cannot verify user certificate trust")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	trust, err := activation.AdminTrustInventory(raw)
	if err != nil {
		return err
	}
	return relayUserTrustReview(trust)
}

func relayUserTrustReview(trust map[string][]byte) error {
	var review relayTrustError
	for _, id := range slices.Sorted(maps.Keys(trust)) {
		if strings.Contains(string(trust[id]), activation.CACommonName) {
			review.entries = append(review.entries, fmt.Sprintf("review remaining user Relay trust %s before retrying (only the issuer name matches, ownership not confirmed)", id))
		}
	}
	if len(review.entries) > 0 {
		return &review
	}
	return nil
}

func verifyRelayUserDomain(uid int) error {
	cmd, err := relayWorkerCommand(uid)
	if err != nil {
		return err
	}
	cmd.Args[1] = "relay-check-trust"
	if cmd.Run() != nil {
		return errors.New("cannot confirm retirement in the user trust domain. Check Keychain Access before retrying")
	}
	return nil
}

// The launcher pins the exact engine. A replacement underneath a live worker
// would prevent the next supervised launch while the system PAC is active.
func requireRelayDetached() error {
	for _, path := range []string{relayGrantPath(), relayRootPath()} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			return errors.New("disable Relay and confirm proxy restoration before changing the managed engine. Re-enable Relay after updating")
		}
	}
	return nil
}
