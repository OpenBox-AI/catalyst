//go:build darwin

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

func eligibleDesktopApprovalRecovery(source string) error {
	if confirm.TeamIDLinked() {
		return verifyEngineCopy(source)
	}
	if err := verifyDesktopEngineSource(source); err != nil {
		return err
	}
	pin, err := readDevEngineFlag()
	if err != nil {
		return err
	}
	if pin == "" {
		return confirm.ErrEngineNotPinned
	}
	if verifyEngineWithPin(source, pin) == nil {
		return nil
	}
	state, err := readDesktopApprovalRecovery()
	if err != nil || (state != nil && state.NextDevPin != "") {
		return err
	}
	return checkPreviousDevRecoveryEngine(pin)
}

// A new development hash may replace an established development authority.
// Keep a development package from moving a release installation to ad hoc code.
func checkPreviousDevRecoveryEngine(pin string) error {
	requirement, err := confirm.EngineRequirement(pin)
	if err != nil {
		return err
	}
	record, found, err := readKeyEngineRecord()
	if err != nil {
		return err
	}
	if !found || strings.TrimSpace(string(record)) != requirement {
		return errors.New("the existing approval key does not belong to the administrator-pinned development engine")
	}
	if err := checkAdminEngine(); err != nil {
		return err
	}
	return verifyEngineCopy(devconfig.AdminEnginePath())
}

func desktopApprovalRecoveryDir() string {
	return filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), desktopApprovalRecoveryDirName)
}

func desktopApprovalRecoveryStatePath() string {
	return filepath.Join(desktopApprovalRecoveryDir(), "state.json")
}

type desktopApprovalRecovery struct {
	Owner                int    `json:",omitempty"`
	ChoiceManifestDigest string `json:",omitempty"`
	ChoiceExportDigest   string `json:",omitempty"`
	PreviousPin          string
	NextPin              string
	PreviousDevPin       string            `json:",omitempty"`
	NextDevPin           string            `json:",omitempty"`
	Package              map[string]string // exact approved engine and companion digests
	Verified             bool              // authorization for the retirement child to remove the old key
	Items                map[string]string // destination basenames mapped to rollback digests; empty means absent
}

func readDesktopApprovalRecovery() (*desktopApprovalRecovery, error) {
	data, found, err := readManagedFile(desktopApprovalRecoveryStatePath())
	if err != nil || !found {
		return nil, err
	}
	var state desktopApprovalRecovery
	if err := json.Unmarshal(data, &state); err != nil || state.PreviousPin == "" || len(state.Package) == 0 || len(state.Package) != len(state.Items) ||
		(state.PreviousDevPin == "") != (state.NextDevPin == "") ||
		(state.NextDevPin != "" && (!confirm.ValidCDHash(state.NextDevPin) ||
			!confirm.ValidCDHash(strings.ToLower(strings.TrimSpace(state.PreviousDevPin))))) {
		return nil, errors.New("the saved protection recovery state could not be verified")
	}
	return &state, nil
}

func desktopApprovalRecoveryPending() (bool, error) {
	state, err := readDesktopApprovalRecovery()
	return state != nil, err
}

func (state *desktopApprovalRecovery) save() error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return writeManagedFile(desktopApprovalRecoveryStatePath(), raw)
}

// Save a root-owned copy of each previous item before allowing the first
// replacement. The recovery marker makes these copies usable after interruption.
func beginDesktopApprovalRecovery(items []engineItem, previousPin, previousDevPin, nextDevPin string, approved map[string]string) (*desktopApprovalRecovery, error) {
	dir := desktopApprovalRecoveryDir()
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return nil, err
	}
	state := &desktopApprovalRecovery{PreviousPin: previousPin, PreviousDevPin: previousDevPin, NextDevPin: nextDevPin, Package: approved, Items: make(map[string]string)}
	budget := int64(maxEngineBytes)
	for _, item := range items {
		name := filepath.Base(item.dst)
		if _, err := os.Lstat(item.dst); errors.Is(err, os.ErrNotExist) {
			state.Items[name] = ""
			continue
		} else if err != nil {
			return nil, err
		}
		digest, err := copyEngineTree(item.dst, filepath.Join(dir, name), item.dst == devconfig.AdminEnginePath(), checkAdminCopy, engineItemCopyBudget(item.dst, &budget))
		if err != nil {
			return nil, err
		}
		state.Items[name] = digest
	}
	if err := state.save(); err != nil {
		return nil, err
	}
	return state, nil
}

// Recovery snapshots cover the entire original tree, including model bytes.
func verifyRecoveryCopy(path, want string) error {
	return verifyItemDigest(path, want, func(root string) (string, error) { return engineTreeDigest(root, checkAdminCopy) })
}

func (state *desktopApprovalRecovery) restore(items []engineItem) error {
	if state.NextDevPin != "" {
		path := devconfig.AdminDevEngineFlagPath()
		live, _, err := readManagedFile(path)
		if err != nil {
			return err
		}
		switch string(live) {
		case state.PreviousDevPin:
		case state.NextDevPin + "\n":
			if err := writeRecoveryDevPin(path, state.PreviousDevPin); err != nil {
				return err
			}
		default:
			return errors.New("the development engine pin changed since recovery started")
		}
	}
	budget := int64(maxEngineBytes)
	for _, item := range items {
		name := filepath.Base(item.dst)
		digest, ok := state.Items[name]
		if !ok {
			return errors.New("a protected file has no recorded rollback state")
		}
		if digest == "" {
			if err := os.RemoveAll(item.dst); err != nil {
				return err
			}
			continue
		}
		previous := filepath.Join(desktopApprovalRecoveryDir(), name)
		if err := verifyRecoveryCopy(previous, digest); err != nil {
			return err
		}
		if verifyRecoveryCopy(item.dst, digest) == nil {
			continue
		}
		temp, err := tempNameBeside(item.dst)
		if err != nil {
			return err
		}
		copied, err := copyEngineTree(previous, temp, item.dst == devconfig.AdminEnginePath(), checkAdminCopy, engineItemCopyBudget(item.dst, &budget))
		if err == nil && copied != digest {
			err = errors.New("the protected rollback copy changed")
		}
		if err == nil {
			err = swapInto(temp, item.dst)
		}
		_ = os.RemoveAll(temp)
		if err != nil {
			return err
		}
		if err := verifyRecoveryCopy(item.dst, digest); err != nil {
			return err
		}
	}
	return nil
}

func writeRecoveryDevPin(path, value string) error {
	if err := writeManagedFile(path, []byte(value)); err != nil {
		return err
	}
	got, found, err := readManagedFile(path)
	if err != nil || !found || string(got) != value {
		return errors.Join(errors.New("could not read back the development engine pin"), err)
	}
	return nil
}

func recoveryPackageDigests(items []engineItem) (map[string]string, error) {
	approved := make(map[string]string, len(items))
	for _, item := range items {
		digest, err := checkedEngineSourceDigest(item, nilEngineCheck)
		if err != nil {
			return nil, err
		}
		if err := verifyPackagedCompanion(item); err != nil {
			return nil, err
		}
		approved[filepath.Base(item.dst)] = digest
	}
	return approved, nil
}

func verifyRecoveredPackage(items []engineItem, approved map[string]string, verify func(string) error) error {
	for _, item := range items {
		digest, ok := approved[filepath.Base(item.dst)]
		if !ok {
			return errors.New("the recovered protection package has an unexpected file")
		}
		if err := verifyEngineItemReadback(item.dst, digest); err != nil {
			return err
		}
		if err := verifyDesktopCompanion(item.dst, item.dst); err != nil {
			return err
		}
	}
	if err := verify(devconfig.AdminEnginePath()); err != nil {
		return err
	}
	if used, err := managedEngineInUse(); err != nil || !used {
		return errors.Join(errors.New("could not confirm the managed hook target"), err)
	}
	return nil
}

func verifyDesktopApprovalRecovery(ap activation.AdminPlan, items []engineItem, approved map[string]string, verify func(string) error) error {
	if err := verifyRecoveredPackage(items, approved, verify); err != nil {
		return err
	}
	if err := verifyEngineCopy(devconfig.AdminEnginePath()); err != nil {
		return err
	}
	if err := checkDesktopApprovalIdentity(devconfig.AdminEnginePath()); err != nil {
		return err
	}

	state, err := readDesktopApprovalRecovery()
	if err != nil || state == nil {
		return errors.Join(errors.New("the protection recovery journal is missing"), err)
	}
	if state.ChoiceExportDigest != "" {
		path, err := choiceManifestPath(state.NextPin)
		if err != nil {
			return err
		}
		raw, exists, err := readManagedFile(path)
		if err != nil || !exists || state.ChoiceManifestDigest == "" || hashName(string(raw)) != state.ChoiceManifestDigest {
			return errors.Join(errors.New("the recovered rule choices could not be verified"), err)
		}
	}
	_, err = runKeyChild(ap, "verify-recovery")
	return err
}

func applyDesktopApprovalRecovery(ap activation.AdminPlan, source, devPin string, report func(activation.AdminOpResult)) error {
	if len(ap.Ops) != 2 || filepath.Clean(ap.Ops[0].Args["source"]) != filepath.Clean(source) {
		return errors.New("the requested source differs from the approved Desktop package")
	}
	staged, err := desktopEngineExecutable()
	if err != nil {
		return err
	}
	if err := devconfig.CheckAdminOwned(staged); err != nil {
		return err
	}
	signature := verifyEngineCopy
	if confirm.TeamIDLinked() {
		if devPin != "" {
			return errors.New("a signed release cannot change the development pin")
		}
	} else {
		if !confirm.ValidCDHash(devPin) {
			return errors.New("the approved Desktop development engine has no valid staged identity")
		}
		signature = func(path string) error { return verifyEngineWithPin(path, devPin) }
	}
	if err := signature(staged); err != nil {
		return err
	}
	// The bundle may belong to the plan owner. Compare it with the protected
	// native copy now, then verify each administrator-owned installation copy.
	same, err := sameEngineTree(source, staged)
	if err != nil {
		return err
	}
	if !same {
		return errors.New("the bundled engine differs from the administrator-approved Desktop executable")
	}
	verify := desktopCandidateVerifier(staged, signature)
	items := engineItems(source)
	if !completeDesktopEngineItems(items) {
		return errors.New("the Desktop package is missing a required protection companion")
	}
	if used, err := managedEngineInUse(); err != nil || !used {
		return errors.Join(errors.New("could not verify managed hook targets"), err)
	}
	unlock, err := lockDesktopEngineUpdate()
	if err != nil {
		return err
	}
	defer unlock()
	releaseChoices, err := lockChoiceDirectory(syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer releaseChoices()

	approved, err := recoveryPackageDigests(items)
	if err != nil {
		return err
	}
	pin, err := readApprovalPin()
	if err != nil {
		return err
	}
	state, err := readDesktopApprovalRecovery()
	if err != nil {
		return err
	}
	if state != nil {
		if state.Owner != 0 && state.Owner != ap.UID {
			return errors.New("reopen protection recovery from the account that started it")
		}
		switch pin {
		case state.NextPin: // The commit already happened. Finish verification without issuing a second key.
			if !maps.Equal(state.Package, approved) || (state.NextDevPin != "" && state.NextDevPin != devPin) {
				return errors.New("Open the same OpenBox Desktop build that started recovery, then choose Recover Protection again")
			}
			if err := verifyDesktopApprovalRecovery(ap, items, state.Package, verify); err != nil {
				return err
			}
			return finishDesktopApprovalRecovery(state, ap, report)
		case state.PreviousPin:
			if err := state.restore(items); err != nil {
				return fmt.Errorf("restoring the previous protection files: %w", err)
			}
		default:
			return errors.New("the approval key changed since recovery started")
		}
	}
	if err := checkDesktopApprovalIdentity(staged); !errors.Is(err, errDesktopApprovalMismatch) {
		return errors.Join(errors.New("a confirmed approval signing mismatch is required for recovery"), err)
	}
	// Staging enforces the version floor using the verified candidate and the
	// plan owner's credentials, before any file is published.
	var previousDevPin, nextDevPin string
	if devPin != "" {
		live, err := readDevEngineFlag()
		if err != nil {
			return err
		}
		if live == "" {
			return confirm.ErrEngineNotPinned
		}
		if live != devPin {
			if err := checkPreviousDevRecoveryEngine(live); err != nil {
				return err
			}
			raw, _, err := readManagedFile(devconfig.AdminDevEngineFlagPath())
			if err != nil {
				return err
			}
			if strings.ToLower(strings.TrimSpace(string(raw))) != live {
				return errors.New("the development engine pin changed while preparing recovery")
			}
			previousDevPin, nextDevPin = string(raw), devPin
		}
	}
	if err := checkDesktopApprovalIdentity(devconfig.AdminEnginePath()); err != nil {
		return fmt.Errorf("could not verify the outgoing engine against its approval identity: %w", err)
	}
	state, err = beginDesktopApprovalRecovery(items, pin, previousDevPin, nextDevPin, approved)
	if err != nil {
		return err
	}

	state.Owner = ap.UID
	if err := state.save(); err != nil {
		return err
	}
	choiceData, err := runKeyChild(ap, "export-rule-choices")
	if err != nil {
		cleanup := os.RemoveAll(desktopApprovalRecoveryDir())
		return errors.Join(fmt.Errorf("the installed engine could not transfer its authenticated rule choices; protection and the approval key are still in place. Use a package with the same signing identity to keep your approvals. For an older ad-hoc build, follow the development-engine re-enrollment steps in Getting started, then confirm your rule choices again: %w", err), cleanup)
	}
	choiceData, err = reserveChoiceAccounts(pin, ap.UID, choiceData)
	if err != nil {
		return err
	}
	state.ChoiceExportDigest = hashName(string(choiceData))
	commit := func() error {
		if err := verifyRecoveredPackage(items, state.Package, verify); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
		defer cancel()
		requirement := keyEngineRequirement
		if devPin != "" {
			requirement = func() (string, error) { return confirm.EngineRequirement(devPin) }
		}
		req, err := requirement()
		if err != nil {
			return err
		}
		if err := confirm.VerifyRequirement(ctx, engineCodesign, devconfig.AdminEnginePath(), req); err != nil {
			return err
		}
		out, err := runKeyChild(ap, "provision-recovery")
		if err != nil {
			return err
		}
		pub, err := readPublicKey(bytes.NewReader(out))
		if err != nil {
			return err
		}
		if err := writeManagedFile(recoveredKeyEngineRecord(pub), []byte(req+"\n")); err != nil {
			return err
		}
		state.NextPin = approvalsig.EncodePublicKey(pub)
		if err := state.save(); err != nil {
			return err
		}
		if err := installChoiceManifest(state, ap, choiceData); err != nil {
			return err
		}
		live, err := readApprovalPin()
		if err != nil || live != state.PreviousPin {
			return errors.Join(errors.New("the approval key changed during recovery"), err)
		}
		if state.NextDevPin != "" {
			path := devconfig.AdminDevEngineFlagPath()
			raw, _, err := readManagedFile(path)
			if err != nil || string(raw) != state.PreviousDevPin {
				return errors.Join(errors.New("the development engine pin changed during recovery"), err)
			}
			if err := writeRecoveryDevPin(path, state.NextDevPin+"\n"); err != nil {
				return err
			}
		}
		// Changing the approval key pin is the commit. The new private key has already
		// passed readback by this exact installed engine. No old Keychain
		// item is deleted, so an interrupted pre-commit recovery can roll back.
		return writeManagedFile(devconfig.ApprovalKeyPinFor("darwin"), []byte(state.NextPin+"\n"))
	}
	if _, _, err := installDesktopEngineFiles(source, ap, verify, commit); err != nil {
		if live, readErr := readApprovalPin(); readErr == nil && live == state.PreviousPin {
			err = errors.Join(err, state.restore(items))
		}
		return err
	}
	if err := verifyDesktopApprovalRecovery(ap, items, state.Package, verify); err != nil {
		return err
	}
	return finishDesktopApprovalRecovery(state, ap, report)
}

func finishDesktopApprovalRecovery(state *desktopApprovalRecovery, ap activation.AdminPlan, report func(activation.AdminOpResult)) error {
	if !state.Verified {
		state.Verified = true
		if err := state.save(); err != nil {
			return err
		}
	}
	if err := finishDesktopEngineUpdate(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The old authority cannot verify signatures after the pin has changed.
	// Its old ACL may also prevent this engine from deleting the private item.
	// Seal generations signed by that key are already ignored. A bulk
	// cleanup here could remove fresh generations created after the commit.
	_, retireErr := runKeyChild(ap, "retire-recovery")
	// The new manifest now includes every retained witness. The previous pin
	// cannot be selected by any subsequent retry of this committed recovery.
	if state.ChoiceManifestDigest != "" {
		path, err := choiceManifestPath(state.PreviousPin)
		if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.RemoveAll(desktopApprovalRecoveryDir()); err != nil {
		return err
	}
	for _, op := range ap.Ops {
		detail := "Verified managed protection"
		if op.Kind == activation.AdminOpWriteApprovalPin && retireErr != nil {
			detail += ". The previous Keychain item could not be removed"
		}
		report(activation.AdminOpResult{Op: op, Status: "applied", Detail: detail})
	}
	return nil
}
