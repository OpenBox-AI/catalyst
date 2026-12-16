package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func writeDesktopTransfer(ctx context.Context, home, output, passphrase, appearance, desktop string, captured func()) (resultErr error) {
	stage, err := datatransfer.TempPrivateDir("", "openbox-transfer-capture-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	capture, err := newTransferCapture(timelineNow().UTC())
	if err != nil {
		return err
	}
	capture.meta.Appearance = appearance
	if err := capture.readSnapshotSource(ctx, home, stage, desktop); err != nil {
		return err
	}
	if captured != nil {
		captured()
	}
	if err := capture.finalize(ctx, stage); err != nil {
		return err
	}
	meta, err := json.Marshal(capture.meta)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = errors.Join(resultErr, file.Close())
		if resultErr != nil {
			_ = os.Remove(output)
		}
	}()
	if err := datatransfer.WriteZIP(ctx, file, passphrase, datatransfer.Manifest{Metadata: meta}, capture.files); err != nil {
		return err
	}
	return file.Sync()
}

// A new home is provisioned only after a confirmed, fully validated preview.
// The maintenance lock stays inside that home for its entire lifetime.
func initializeTransferDestination(ctx context.Context, home string, opts transferArgs) error {
	preview, err := loadTransferPreview(opts)
	if err != nil {
		return errors.New("transfer preview changed")
	}
	digest, populated, err := transferDestination(ctx, home, opts["--desktop-state"])
	if err != nil || populated != preview.Preview.Populated || digest != preview.Destination {
		return errors.New("transfer destination changed")
	}
	return os.Mkdir(home, 0o700)
}

func loadTransferPreview(opts transferArgs) (validatedTransfer, error) {
	var preview validatedTransfer
	stage := opts["--stage"]
	if err := datatransfer.CheckPrivateDir(stage); err != nil {
		return preview, err
	}
	raw, err := devconfig.ReadRegularNoFollow(filepath.Join(stage, "preview.json"), 4<<20)
	if err != nil || decodeTransferJSON(raw, &preview) != nil || !time.Now().Before(preview.Expires) || preview.DesktopState != opts["--desktop-state"] {
		return preview, errors.New("invalid transfer preview")
	}
	digest, err := transferDataDigest(filepath.Join(stage, "data"))
	if err != nil || digest != preview.DataDigest {
		return preview, errors.New("transfer files changed")
	}
	return preview, nil
}

// transferPauseJournal checks the durable state under the protection lock.
func transferPauseJournal(home, account string) ([]setuptransaction.Entry, error) {
	pause, err := readProtection(home)
	if err != nil || pause == nil {
		return nil, err
	}
	if pause.Phase != "paused" || !pause.InventorySaved || !pause.FilesDetached || pause.AdminPlan != "" ||
		(pause.Relay != nil && !pause.RelayDetached) {
		return nil, errors.New("incomplete OpenBox protection transition")
	}
	dir, err := setuptransaction.Path(protectionRoot(home), pause.Transaction)
	if err != nil {
		return nil, err
	}
	journal, err := setuptransaction.Read(dir)
	if err != nil || journal.Status != "active" {
		return nil, errors.New("unverified OpenBox pause journal")
	}
	if err := pause.verifyPaused(home, account); err != nil {
		return nil, err
	}
	return journal.Entries, nil
}

func transferOverlapsPauseJournal(home, desktop string, names []string, entries []setuptransaction.Entry) bool {
	if len(entries) == 0 {
		return false
	}
	canonicalPath := func(path string) string {
		// A detached file may be absent, so resolve its parent.
		path = filepath.Join(canonicalDir(filepath.Dir(path)), filepath.Base(path))
		if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
			path = strings.ToLower(path)
		}
		return path
	}
	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		paths = append(paths, canonicalPath(entry.Path))
	}
	for _, name := range names {
		target, ok := transferTarget(home, desktop, name)
		if !ok {
			continue
		}
		target = canonicalPath(target)
		if slices.ContainsFunc(paths, func(path string) bool {
			return within(path, target) || within(target, path)
		}) {
			return true
		}
	}
	return false
}

func (a *app) applyDesktopTransfer(ctx context.Context, home string, opts transferArgs, in transferInput, pauseEntries []setuptransaction.Entry, confirmedRules []string) (transferMetadata, string) {
	fail := func(code string) (transferMetadata, string) { return transferMetadata{}, code }
	if err := drainTransferScanner(ctx, home); err != nil {
		return fail("busy")
	}
	preview, err := loadTransferPreview(opts)
	if err != nil {
		return fail("preview_changed")
	}
	stage := opts["--stage"]
	record, incoming := filepath.Join(stage, "preview.json"), filepath.Join(stage, "data")
	dest, populated, err := transferDestination(ctx, home, opts["--desktop-state"])
	if err != nil || populated != preview.Preview.Populated || dest != preview.Destination {
		return fail("preview_changed")
	}
	desktop := opts["--desktop-state"]
	names, err := transferJournalNames(home)
	if err != nil {
		return fail("transfer_failed")
	}
	names = append(names, transferReplacementNames...)
	if desktop != "" {
		// The setup receipt belongs to this device. Keep it for the
		// desktop to validate against the local protection state.
		names = append(names, "notify-settings.json")
	}
	if transferOverlapsPauseJournal(home, desktop, names, pauseEntries) {
		return fail("protection_transition")
	}
	if err := os.Remove(record); err != nil {
		return fail("preview_changed")
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return fail("transfer_failed")
	}
	// The backup's personal rules are installed as the preview and the
	// confirmation showed them: a rule that blocks comes back in probation.
	if err := stageRestoredTransferRules(home, incoming); err != nil {
		return fail("transfer_failed")
	}
	meta := preview.Preview.transferMetadata
	days := meta.RetentionDays
	if populated && in.KeepRetention {
		days = preview.Preview.DestinationRetentionDays
	}
	if err := os.WriteFile(filepath.Join(incoming, "retention.json"), fmt.Appendf(nil, `{"days":%d}`, days), 0o600); err != nil {
		return fail("transfer_failed")
	}
	raw, err := json.Marshal(meta)
	if err != nil || os.WriteFile(filepath.Join(incoming, "desktop-transfer.json"), raw, 0o600) != nil {
		return fail("transfer_failed")
	}
	if meta.FinOps {
		ledger, err := finops.Open(incoming)
		if err != nil || ledger.Ensure() != nil {
			return fail("invalid_backup")
		}
		_ = ledger.Close()
	}
	if desktop != "" {
		if err := os.MkdirAll(desktop, 0o700); err != nil {
			return fail("transfer_failed")
		}
	}
	if err := applyTransferTargets(ctx, home, incoming, names, desktop, func() error {
		if err := validateDesktopTransferStore(ctx, home, meta); err != nil {
			return err
		}
		return checkInstalledTransferRules(home, confirmedRules)
	}); err != nil {
		if recoverDesktopTransfer(home, desktop) != nil {
			return fail("pending_recovery")
		}
		if errors.Is(err, errTransferRulesUnconfirmed) {
			return fail("rules_loosening_unconfirmed")
		}
		return fail("transfer_failed")
	}
	return meta, ""
}

// runTransferApply serializes service maintenance separately from the data
// lease. Installed writers must be stopped before that lease can be taken.
func (a *app) runTransferApply(ctx context.Context, home string, opts transferArgs, in transferInput, confirmedRules []string) (_ transferMetadata, code string) {
	if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
		if err := initializeTransferDestination(ctx, home, opts); err != nil {
			return transferMetadata{}, "preview_changed"
		}
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	operation, err := lockTransferOperation(wait, home)
	cancel()
	if err != nil {
		return transferMetadata{}, "busy"
	}
	defer operation()
	unlockProtection, err := lockProtection(home)
	if err != nil {
		return transferMetadata{}, "protection_transition"
	}
	defer unlockProtection()
	account := a.homeDir()
	pauseEntries, err := transferPauseJournal(home, account)
	if err != nil {
		return transferMetadata{}, "protection_transition"
	}
	if services, err := readTransferServices(home); err != nil || len(services) > 0 {
		return transferMetadata{}, "pending_recovery"
	}
	if blocked, err := transferBlocked(home); err != nil || blocked {
		return transferMetadata{}, "pending_recovery"
	}
	defer func() {
		// Leave services stopped until recovery has restored or committed
		// every file. The operation lock stays held while resuming them.
		pending, err := transferExists(filepath.Join(home, transferTransactionDir))
		if err != nil || pending || a.resumeTransferServices(home) != nil {
			code = "pending_recovery"
		}
	}()
	if err := suspendTransferServices(account, home); err != nil {
		return transferMetadata{}, "busy"
	}
	wait, cancel = context.WithTimeout(ctx, gatewayStopTimeout)
	defer cancel()
	if err := waitForTransferServices(wait, account, home); err != nil {
		return transferMetadata{}, "busy"
	}
	release, err := lockDesktopTransfer(wait, home, true)
	if err != nil {
		return transferMetadata{}, "busy"
	}
	defer release()
	if err := waitForTransferServices(wait, account, home); err != nil {
		return transferMetadata{}, "busy"
	}
	if blocked, err := transferBlocked(home); err != nil || blocked {
		return transferMetadata{}, "pending_recovery"
	}
	return a.applyDesktopTransfer(ctx, home, opts, in, pauseEntries, confirmedRules)
}

func (a *app) recoverTransferOperation(ctx context.Context, home, desktop string) string {
	if _, err := os.Lstat(home); errors.Is(err, os.ErrNotExist) {
		return ""
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	operation, err := lockTransferOperation(wait, home)
	if err != nil {
		return "busy"
	}
	defer operation()
	pending, err := transferExists(filepath.Join(home, transferTransactionDir))
	if err != nil {
		return "pending_recovery"
	}
	services, err := readTransferServices(home)
	if err != nil {
		return "pending_recovery"
	}
	if !pending && len(services) == 0 {
		return ""
	}
	unlockProtection, err := lockProtection(home)
	if err != nil {
		return "busy"
	}
	defer unlockProtection()
	if pending {
		account := a.homeDir()
		if len(services) == 0 {
			err = suspendTransferServices(account, home)
		} else {
			err = suspendRecordedTransferServices(account, home, services)
		}
		if err != nil {
			return "pending_recovery"
		}
		wait, stopWait := context.WithTimeout(ctx, gatewayStopTimeout)
		defer stopWait()
		if err := waitForTransferServices(wait, account, home); err != nil {
			return "busy"
		}
		release, err := lockDesktopTransfer(wait, home, true)
		if err != nil {
			return "busy"
		}
		err = recoverDesktopTransfer(home, desktop)
		release()
		if err != nil {
			return "pending_recovery"
		}
	}
	if err := a.resumeTransferServices(home); err != nil {
		return "pending_recovery"
	}
	return ""
}
