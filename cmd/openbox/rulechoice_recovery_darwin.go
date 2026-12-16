//go:build darwin

package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
)

// Each pin selects its own immutable manifest. Publishing it before switching
// the pin keeps both the rollback and the newly committed state readable.

func choiceManifestPath(pin string) (string, error) {
	pk, err := approvalsig.ParsePublicKey(pin)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), choiceRecoveryDirName, approvalsig.KeyID(pk)), nil
}

type choiceTransfer struct {
	Epochs map[string]string `json:"epochs,omitempty"`
	rulechoice.RecoveryExport
	RetiredAccounts []string `json:"retired_accounts,omitempty"`
}

type choiceManifest struct {
	RetiredAccounts []string             `json:"retired_accounts,omitempty"`
	Owner           int                  `json:"owner"`
	Entries         rulechoice.Witnesses `json:"entries"`
}

func readChoiceManifest(pin string, uid int) (choiceManifest, error) {
	var m choiceManifest
	path, err := choiceManifestPath(pin)
	if err != nil {
		return m, err
	}
	raw, found, err := readManagedFile(path)
	if err != nil || !found {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.Owner != uid {
		return m, errors.New("rule choice recovery state belongs to another account")
	}
	return m, m.Entries.Validate()
}

type macChoiceRecovery struct{ pin string }

func (r macChoiceRecovery) ReadWitnesses() (rulechoice.Witnesses, error) {
	if r.pin == "" {
		return nil, nil
	}
	m, err := readChoiceManifest(r.pin, os.Getuid())
	return m.Entries, err
}

// Writers share the stable bin directory inode. It exists before recovery and
// does not move when the native executable and its companions are swapped.
func lockChoiceDirectory(how int) (func(), error) {
	dir := filepath.Dir(devconfig.AdminEnginePath())
	if err := devconfig.CheckAdminDirChain(dir); err != nil {
		return nil, err
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("rule choices are busy; retry after the protection update or rule change finishes: %w", err)
	}
	return func() { _ = f.Close() }, nil
}
func (r macChoiceRecovery) LockChoiceWrite() (func(), error) {
	unlock, err := lockChoiceDirectory(syscall.LOCK_SH)
	if err != nil {
		return nil, err
	}
	pin, err := readApprovalPin()
	if err != nil || pin != r.pin {
		unlock()
		return nil, errors.Join(errors.New("the approval key changed; reopen OpenBox to save this rule choice"), err)
	}
	pending, err := desktopApprovalRecoveryPending()
	if err != nil || pending {
		unlock()
		return nil, errors.Join(errors.New("finish protection recovery before changing rule choices"), err)
	}
	return unlock, nil
}

var choiceRecoveryKeychain = func() genKeychain { return securityGenKeychain{} }

// The outgoing engine reads the native generations as their owner. This exit
// path only uses generations that validate against the live public pin.
func exportRuleChoices(out io.Writer) error {
	state, err := readDesktopApprovalRecovery()
	if err != nil || state == nil || state.Owner != os.Getuid() {
		return errors.Join(errors.New("no authorized rule choice recovery for this account"), err)
	}
	pin, err := readApprovalPin()
	if err != nil || pin != state.PreviousPin {
		return errors.Join(errors.New("approval key changed before rule choice recovery"), err)
	}
	pk, err := approvalsig.ParsePublicKey(pin)
	if err != nil {
		return err
	}
	sk, err := storedPrivateKey(keyStoreFn(), pk)
	if err != nil {
		return err
	}
	clear(sk)
	previous, err := readChoiceManifest(pin, os.Getuid())
	if err != nil {
		return err
	}
	store := keychainGenerations{kc: choiceRecoveryKeychain()}
	// The normal hook skips foreign items. A migration must distinguish
	// those left by an earlier witnessed rotation from an ambiguous partial
	// read, before retiring the only authority that can still read them.
	known := make(map[string]bool, len(previous.RetiredAccounts))
	for _, id := range previous.RetiredAccounts {
		known[id] = true
	}
	loaded, vanished, err := store.loadOnce(nil)
	if vanished {
		return errors.New("protected generations changed during export; retry protection recovery")
	}
	if err != nil {
		return err
	}
	retired := make([]string, 0, len(loaded.items)+len(loaded.foreign))
	for account := range loaded.foreign {
		id := hashName(account)
		if !known[id] {
			return errors.New("the outgoing engine could not authenticate all protected generations; the previous approval key is still required")
		}
		retired = append(retired, id)
	}
	for _, it := range loaded.items {
		retired = append(retired, hashName(it.account))
	}
	slices.Sort(retired)
	records, err := previous.Entries.Export(pin, fold(loaded.items))
	if err != nil {
		return err
	}
	transfer := choiceTransfer{RecoveryExport: records, RetiredAccounts: retired}
	return json.NewEncoder(out).Encode(transfer)
}

func anchorRuleChoices(input io.Reader, output io.Writer) error {
	state, err := readDesktopApprovalRecovery()
	if err != nil || state == nil || state.Owner != os.Getuid() || state.NextPin == "" || state.ChoiceExportDigest == "" {
		return errors.Join(errors.New("no authorized rule choice handoff"), err)
	}
	pin, err := readApprovalPin()
	if err != nil || pin != state.PreviousPin {
		return errors.Join(errors.New("rule choice handoff already finished or approval key changed"), err)
	}
	raw, err := io.ReadAll(io.LimitReader(input, maxManagedFile+1))
	if err != nil || len(raw) > maxManagedFile || hashName(string(raw)) != state.ChoiceExportDigest {
		return errors.Join(errors.New("rule choices differ from the verified outgoing engine"), err)
	}
	var transfer choiceTransfer
	if err := json.Unmarshal(raw, &transfer); err != nil {
		return err
	}
	pk, err := approvalsig.ParsePublicKey(state.NextPin)
	if err != nil {
		return err
	}
	signer := storeSigner(func() (ed25519.PublicKey, error) { return pk, nil })
	defer approvalsig.SetSigner(signer)()
	w, err := transfer.Anchor(keychainGenerations{kc: choiceRecoveryKeychain(), recoveryEpochs: transfer.Epochs}, randomHex)
	if err != nil {
		return err
	}
	return json.NewEncoder(output).Encode(w)
}

var runChoiceAnchorChild = func(ap activation.AdminPlan, raw []byte) ([]byte, error) {
	return launchKeyChildInput(ap, "anchor-rule-choices", bytes.NewReader(raw))
}

// Reserve the exact native accounts this attempt could leave behind. The old
// key cannot read an interrupted new key's items. These hashes distinguish
// them on retry without exempting an existing active generation from export.
func reserveChoiceAccounts(pin string, uid int, raw []byte) ([]byte, error) {
	var t choiceTransfer
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if t.Entries == nil || t.Scopes == nil {
		return nil, errors.New("incomplete authenticated rule choice export")
	}
	m, err := readChoiceManifest(pin, uid)
	if err != nil {
		return nil, err
	}
	if m.Entries == nil {
		m = choiceManifest{Owner: uid, Entries: rulechoice.Witnesses{}}
	}
	actual := map[string]bool{}
	for _, id := range t.RetiredAccounts {
		actual[id] = true
	}
	// Keep prior reservations only if their items still exist.
	var reserved []string
	for _, id := range m.RetiredAccounts {
		if actual[id] {
			reserved = append(reserved, id)
		}
	}
	t.Epochs = map[string]string{}
	for scope, keys := range t.Scopes {
		epoch, err := randomHex()
		if err != nil {
			return nil, err
		}
		t.Epochs[scope] = epoch
		accounts := []string{epochAccount(scope, epoch)}
		for _, k := range keys {
			accounts = append(accounts, genAccount(scope, epoch, k, 1))
		}
		for _, account := range accounts {
			id := hashName(account)
			if actual[id] {
				return nil, errors.New("a new rule choice recovery account already exists")
			}
			actual[id] = true
			reserved = append(reserved, id)
		}
	}
	m.RetiredAccounts = reserved
	if err := writeChoiceManifest(pin, m); err != nil {
		return nil, err
	}
	data, err := json.Marshal(t)
	if len(data) > maxManagedFile {
		return nil, errors.New("rule choice recovery export exceeds the protected file limit")
	}
	return data, err
}

func writeChoiceManifest(pin string, m choiceManifest) error {
	path, err := choiceManifestPath(pin)
	if err != nil {
		return err
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if len(data) > maxManagedFile {
		return errors.New("recovered rule choices exceed the protected file limit")
	}
	if err := writeManagedFile(path, data); err != nil {
		return err
	}
	back, ok, err := readManagedFile(path)
	if err != nil || !ok || !bytes.Equal(back, data) {
		return errors.Join(errors.New("could not read back the recovered rule choices"), err)
	}
	return nil
}

func installChoiceManifest(state *desktopApprovalRecovery, ap activation.AdminPlan, raw []byte) error {
	out, err := runChoiceAnchorChild(ap, raw)
	if err != nil {
		return err
	}
	var entries rulechoice.Witnesses
	if err := json.Unmarshal(out, &entries); err != nil {
		return err
	}
	if err := entries.Validate(); err != nil {
		return err
	}
	var before choiceTransfer
	if err := json.Unmarshal(raw, &before); err != nil {
		return err
	}
	if len(entries) != len(before.Entries) {
		return errors.New("rule choices were lost in recovery")
	}
	for k, v := range before.Entries {
		got, ok := entries[k]
		if !ok || got.Pin != v.Pin || got.Generation != v.Generation {
			return errors.New("a recovered rule choice differs from its verified generation")
		}
	}
	m := choiceManifest{Owner: ap.UID, Entries: entries, RetiredAccounts: before.RetiredAccounts}
	if err := writeChoiceManifest(state.NextPin, m); err != nil {
		return err
	}
	rawManifest, err := json.Marshal(m)
	if err != nil {
		return err
	}
	state.ChoiceManifestDigest = hashName(string(rawManifest))
	return state.save()
}
