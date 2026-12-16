//go:build darwin

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

// The approval key's private half is a generic-password item in the
// developer's login Keychain, under OpenBox's service name and an account
// named by its key id (keyAccount). Its access list names the
// administrator-owned engine every hook runs, so any other process, the
// agent's shell running `security` included, gets the system's prompt or a
// refusal. The public half is pinned in an administrator-owned file; hooks
// check signatures with the pin alone and never read the Keychain to check.
// Signing reads only the item the pin names, and a private key whose public
// key is not the pin's signs nothing, so an item the agent plants (under
// OpenBox's service name or any other) is never used.
//
// The elevated install step makes the pin. Root never takes key material
// from the plan: it runs the administrator-owned engine as the plan's owner
// (launchctl asuser puts it in the owner's login session, where the login
// Keychain is unlocked; sudo -u drops root before the engine starts, so it
// never runs as root), which adds a fresh item and prints only the new
// public key on a pipe; root writes that to the pin, reads it back, and only
// then has the engine remove OpenBox's older items. A failed add leaves the
// old item and pin as they were. Beside the pin, root records the code
// requirement of the engine that made the key (keyEngineRecordPath), so a
// later install can tell, without reading the key, that the engine it puts in
// place is one the item's access list does not name, and make that engine a
// key in the same step. The binary reads the Keychain in process through the
// Security framework (this build has no cgo).
const (
	keychainService = "ai.openbox.approval-signing-key"
	keychainLabel   = "OpenBox approval signing key"
)

// keychainItem names a kind of OpenBox Keychain item: its service, its
// label, how an error names it, and what mends a read the Keychain refused
// because this build is not on the item's access list (itemError).
type keychainItem struct {
	service, label, noun, refusedFix string
}

// approvalKeyItem is the approval key's items.
var approvalKeyItem = keychainItem{service: keychainService, label: keychainLabel, noun: "the approval key",
	refusedFix: "Run openbox init again; it makes a new approval key for this build"}

func platformKeyStore() secretStore {
	if approvalKeyStoreForTest != "" {
		return testFileStore()
	}
	return keychainStore{}
}

func platformApprovalSigner() approvalsig.Signer {
	if approvalKeyStoreForTest != "" {
		return storeSigner(testLocalPin().Read)
	}
	return storeSigner(readApprovalPinKey)
}

// readApprovalPinKey is the pinned public key.
func readApprovalPinKey() (ed25519.PublicKey, error) {
	raw, err := readApprovalPin()
	if err != nil {
		return nil, err
	}
	pub, err := approvalsig.ParsePublicKey(raw)
	if err != nil {
		return nil, fmt.Errorf("the approval key pin: %w; run openbox init again", err)
	}
	return pub, nil
}

// readApprovalPin reads the pin, refusing one that is not a regular,
// administrator-owned file in an administrator-owned folder.
func readApprovalPin() (string, error) {
	path := devconfig.ApprovalKeyPinFor("darwin")
	if err := checkAdminDirChain(filepath.Dir(path), false); err != nil {
		return "", fmt.Errorf("the approval key pin: %w", err)
	}
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", errors.New("no approval key is pinned; run openbox init")
	}
	if err != nil {
		return "", err
	}
	if err := devconfig.CheckAdminFileInfo(path, fi); err != nil {
		return "", fmt.Errorf("the approval key pin: %w", err)
	}
	if fi.Size() > 4096 {
		return "", errors.New("the approval key pin is too large")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// platformApprovalInstallOps asks for the elevated step when there is no
// pin, the item it names is gone, or the engine this install puts in place
// is not one the item's access list lets read it (engineReadsPinnedKey): a
// rebuilt development engine gets a fresh key in the same step that installs
// it. A normal re-run of init, and an upgrade between releases, asks nothing.
// It reads nothing secret and changes nothing in the Keychain.
func platformApprovalInstallOps(string) ([]activation.AdminOp, error) {
	if approvalKeyStoreForTest != "" {
		if err := provisionLocal(keyStoreFn(), testLocalPin()); err != nil {
			return nil, fmt.Errorf("cannot set up the approval key: %w", err)
		}
		return nil, nil
	}
	if pub, err := readApprovalPinKey(); err == nil {
		if ok, err := keyStoreFn().Exists(keyAccount(pub)); err == nil && ok {
			// After the step the administrator-owned engine holds the source's
			// bytes (engineInstallOps), so the source is the engine to judge.
			source, err := engineSourceWithCompanions()
			if err != nil || engineReadsPinnedKey(source) {
				return nil, nil
			}
		}
	}
	return []activation.AdminOp{{Kind: activation.AdminOpWriteApprovalPin}}, nil
}

// keyEngineRecordPath is the administrator-owned record, beside the pin, of
// the code requirement of the engine the pinned key was made with: the
// requirement the elevated step had just checked that engine against
// (keyEngineRequirement). The Keychain matches a reader against the code
// requirement its access list holds for that engine, so the record says,
// without reading the key, which engines the key serves.
func keyEngineRecordPath() string {
	return filepath.Join(filepath.Dir(devconfig.ApprovalKeyPinFor("darwin")), "approval-key.engine")
}

// engineReadsPinnedKey reports whether engine, as the administrator-owned
// engine, can read the pinned key without a prompt. A seam: tests that do not
// exercise it stand in.
var engineReadsPinnedKey = recordedEngineServes

// recordedEngineServes judges engine against the recorded requirement with
// codesign, reading nothing secret and showing no prompt. A release engine
// satisfies its team's requirement across upgrades and keeps the key; a
// development build is matched by its exact code directory hash, so a rebuilt
// one does not. Only codesign's definite "does not satisfy" counts against the
// key: a check that cannot run keeps it, so a release install never loses its
// key to a failed check. With no record (a key made before it was kept), a
// release build keeps the key and a development build gets a new one once.
func recordedEngineServes(engine string) bool {
	raw, ok, err := readKeyEngineRecord()
	if err != nil || !ok {
		return confirm.TeamIDLinked()
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
	defer cancel()
	err = confirm.VerifyRequirement(ctx, engineCodesign, engine, strings.TrimSpace(string(raw)))
	return err == nil || !requirementUnmet(err)
}

// requirementUnmet is codesign's exit status for code that is validly signed
// but does not satisfy the requirement given.
func requirementUnmet(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 3
}

// desktopApprovalUpdateOps checks the developer's Keychain without loading the
// private key or prompting. Routine updates must keep the existing authority.
func desktopApprovalUpdateOps(source string) ([]activation.AdminOp, error) {
	if err := checkDesktopApprovalIdentity(source); err != nil {
		return nil, err
	}
	if ok, detail := platformApprovalOpConfirmed(activation.AdminOp{Kind: activation.AdminOpWriteApprovalPin}); !ok {
		return nil, fmt.Errorf("the pinned approval key could not be verified in Keychain: %s. Approval recovery requires a separate administrator action", detail)
	}
	return nil, nil
}

// checkDesktopApprovalIdentity uses only administrator-owned records so it can
// also run at elevation, where the developer's Keychain is unavailable.
func readKeyEngineRecord() ([]byte, bool, error) {
	pub, err := readApprovalPinKey()
	if err != nil {
		return nil, false, err
	}
	raw, found, err := readManagedFile(recoveredKeyEngineRecord(pub))
	if found || err != nil {
		return raw, found, err
	}
	return readManagedFile(keyEngineRecordPath())
}

func recoveredKeyEngineRecord(pub ed25519.PublicKey) string {
	return keyEngineRecordPath() + "." + approvalsig.KeyID(pub)
}

func checkDesktopApprovalIdentity(candidate string) error {
	if _, err := readApprovalPinKey(); err != nil {
		return errors.New("the existing approval key pin could not be verified. Approval recovery requires a separate administrator action")
	}
	raw, ok, err := readKeyEngineRecord()
	req := strings.TrimSpace(string(raw))
	if err != nil || !ok || req == "" {
		return errors.New("the existing approval key's signing requirement could not be verified. Approval recovery requires a separate administrator action")
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
	defer cancel()
	if err := confirm.VerifyRequirement(ctx, engineCodesign, candidate, req); err != nil {
		if requirementUnmet(err) {
			return errDesktopApprovalMismatch
		}
		return errors.New("this app could not be verified against the existing approval key's signing requirement. Approval recovery cannot proceed without a confirmed mismatch")
	}
	return nil
}

// keyEngineRequirement is the code requirement the administrator-owned engine
// was just checked against (verifyEngineSignature): OpenBox's team for a
// release build, the administrator's development-engine pin otherwise. A
// seam: the tests' stand-in engines carry no signature.
var keyEngineRequirement = engineRequirementNow

func engineRequirementNow() (string, error) {
	dev := ""
	if !confirm.TeamIDLinked() {
		var err error
		if dev, err = readDevEngineFlag(); err != nil {
			return "", err
		}
	}
	return confirm.EngineRequirement(dev)
}

// recordKeyEngine writes the requirement of the engine that just made the
// pinned key to the record beside the pin.
func recordKeyEngine() error {
	req, err := keyEngineRequirement()
	if err != nil {
		return err
	}
	return writeManagedFile(keyEngineRecordPath(), []byte(req+"\n"))
}

// keyChildTimeout bounds the provisioning child.
const keyChildTimeout = 2 * time.Minute

// runKeyChild runs `approval-key <verb>` with the administrator-owned
// engine as the plan's owner and returns what it printed. A seam: tests run
// the same command in process.
var runKeyChild = launchKeyChild

func launchKeyChild(ap activation.AdminPlan, verb string) ([]byte, error) {
	return launchKeyChildInput(ap, verb, nil)
}

func launchKeyChildInput(ap activation.AdminPlan, verb string, input io.Reader) ([]byte, error) {
	if ap.UID <= 0 {
		return nil, errors.New("the plan's owner is not a user account")
	}
	if err := checkAdminEngine(); err != nil {
		return nil, err
	}
	uid := strconv.Itoa(ap.UID)
	ctx, cancel := context.WithTimeout(context.Background(), keyChildTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/launchctl", "asuser", uid,
		"/usr/bin/sudo", "-n", "-H", "-u", "#"+uid, "--", devconfig.AdminEnginePath(), "approval-key", verb)
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
	cmd.Dir = "/"
	cmd.Stdin = input
	limit := 4096
	if verb == "export-rule-choices" || verb == "anchor-rule-choices" {
		limit = maxManagedFile + 1
	}
	out := &limitedBuffer{max: limit}
	errb := &limitedBuffer{max: 4096}
	cmd.Stdout, cmd.Stderr = out, errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("the approval key %s as the developer: %s", verb, msg)
	}
	if out.Len() > maxManagedFile {
		return nil, errors.New("rule choices exceed the protection recovery limit")
	}
	return out.Bytes(), nil
}

// limitedBuffer keeps the first max bytes written to it.
type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func platformApplyApprovalOp(op activation.AdminOp, ap activation.AdminPlan) (string, string, error) {
	path := devconfig.ApprovalKeyPinFor("darwin")
	fail := func(err error) (string, string, error) { return "failed", err.Error(), err }
	switch op.Kind {
	case activation.AdminOpWriteApprovalPin:
		if err := checkAdminDirChain(filepath.Dir(path), true); err != nil {
			return fail(err)
		}
		// The key is made by the developer's own engine run; only its
		// public half comes back, on the child's stdout. Nothing in the
		// plan is key material. The engine must be OpenBox's, signed with
		// the hardened runtime: the key is pinned as whatever it prints, and
		// the Keychain gives the key to whatever runs as it.
		if err := verifyEngineCopy(devconfig.AdminEnginePath()); err != nil {
			return fail(fmt.Errorf("the approval key is made only by OpenBox's signed engine: %w", err))
		}
		out, err := runKeyChild(ap, "provision")
		if err != nil {
			return fail(err)
		}
		pub, err := readPublicKey(bytes.NewReader(out))
		if err != nil {
			return fail(fmt.Errorf("the approval key provisioning: %w", err))
		}
		if err := writeManagedFile(path, []byte(approvalsig.EncodePublicKey(pub)+"\n")); err != nil {
			return fail(err)
		}
		if got, err := readApprovalPinKey(); err != nil || !got.Equal(pub) {
			return fail(fmt.Errorf("the approval key pin did not read back as written: %v", err))
		}
		detail := path
		if err := recordKeyEngine(); err != nil {
			detail += "; the engine the key was made for was not recorded, so the next init makes a development build a new key: " + err.Error()
		}
		// Only now that the new pin stands do OpenBox's older items go: the
		// older approval keys and the settings seal generations they signed.
		if _, err := runKeyChild(ap, "prune"); err != nil {
			detail += "; older approval keys or settings seal generations were left in the Keychain: " + err.Error()
		}
		return "applied", detail, nil
	case activation.AdminOpRemoveApprovalPin:
		fi, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return "skipped", "no approval key pin", nil
		}
		if err == nil {
			err = devconfig.CheckAdminFileInfo(path, fi)
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil {
			return fail(err)
		}
		// The record of the key's engine goes with the pin it describes.
		if err := os.Remove(keyEngineRecordPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fail(fmt.Errorf("the approval key pin is removed, but not the record of its engine: %w", err))
		}
		// The Keychain items go now, with the pin confirmed gone, and not after
		// the plan: the engine is the last operation of an uninstall's plan, and
		// once it is removed no binary on the items' access list is left to
		// delete them (macOS refuses the delete to any other process). The engine
		// removes its own items, as the developer, before it is removed itself.
		// A failure stops the plan here, so the engine stays for a retry.
		if _, err := runKeyChild(ap, "remove"); err != nil {
			return fail(fmt.Errorf("the approval key pin is removed, but OpenBox's Keychain items were not; the engine is left in place so the removal can be run again: %w", err))
		}
		return "applied", path, nil
	}
	return fail(fmt.Errorf("%s does not apply on macOS", op.Kind))
}

// platformApprovalOpConfirmed reads back an approval-key operation as the
// developer. A confirmed removal of the pin reads back the Keychain items the
// administrator step had the engine remove, and fails, naming what is left,
// when any is: a removal that left the signing key behind is not a removal.
func platformApprovalOpConfirmed(op activation.AdminOp) (bool, string) {
	path := devconfig.ApprovalKeyPinFor("darwin")
	switch op.Kind {
	case activation.AdminOpWriteApprovalPin:
		pub, err := readApprovalPinKey()
		if err != nil {
			return false, err.Error()
		}
		ok, err := keyStoreFn().Exists(keyAccount(pub))
		if err != nil {
			return false, err.Error()
		}
		if !ok {
			return false, "the Keychain holds no item for the pinned approval key"
		}
		return true, path
	case activation.AdminOpRemoveApprovalPin:
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false, "the approval key pin " + path + " is still there"
		}
		left, err := leftoverKeychainItems(keyStoreFn())
		if err != nil {
			return false, "the Keychain could not be read to confirm OpenBox's items are gone: " + err.Error()
		}
		if len(left) == 0 {
			return true, ""
		}
		// An older plan, or an engine that is gone: one more try, now, as the
		// developer; a process that is not on the items' access list is refused,
		// and then the items are named.
		_ = removeKeychainItems()
		if left, err = leftoverKeychainItems(keyStoreFn()); err == nil && len(left) == 0 {
			return true, ""
		}
		return false, keychainLeftMessage(left)
	}
	return false, op.Kind + " does not apply on macOS"
}

// platformApprovalRemoval asks the administrator step to remove the pin
// first; the Keychain items go when that is confirmed. With no pin left the
// items are removed now.
func platformApprovalRemoval() ([]activation.AdminOp, error) {
	if approvalKeyStoreForTest != "" {
		return nil, removeLocal(keyStoreFn(), testLocalPin())
	}
	if _, err := os.Lstat(devconfig.ApprovalKeyPinFor("darwin")); err == nil {
		return []activation.AdminOp{{Kind: activation.AdminOpRemoveApprovalPin}}, nil
	}
	// No pin to remove first: the items go now, by the engine while it is
	// there, and anything left is an error, never a silent success.
	err := removeKeychainItems()
	if left, lerr := leftoverKeychainItems(keyStoreFn()); lerr == nil && len(left) == 0 {
		return nil, nil
	} else if lerr == nil {
		return nil, errors.New(keychainLeftMessage(left))
	}
	return nil, err
}

// removeKeychainItems removes OpenBox's Keychain items as the developer, by the
// administrator-owned engine when it is there (it is on the items' access list;
// macOS refuses the delete to a process that is not), and by this process
// otherwise. A seam: tests stand in.
var removeKeychainItems = func() error {
	engine := devconfig.AdminEnginePath()
	if engine != "" && checkAdminEngine() == nil && os.Geteuid() != 0 {
		ctx, cancel := context.WithTimeout(context.Background(), keyChildTimeout)
		defer cancel()
		out, err := exec.CommandContext(ctx, engine, "approval-key", "remove").CombinedOutput()
		if err == nil {
			return nil
		}
		return fmt.Errorf("the engine could not remove OpenBox's Keychain items: %s", strings.TrimSpace(string(out)))
	}
	return removeAllKeychainItems(keyStoreFn())
}

// removeAllKeychainItems removes OpenBox's approval key items and settings
// generation items and reads back what is left.
func removeAllKeychainItems(st secretStore) error {
	err := errors.Join(pruneKeys(st, nil), removeSealGenerations())
	left, lerr := leftoverKeychainItems(st)
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	if len(left) == 0 {
		return nil
	}
	return errors.Join(err, errors.New(keychainLeftMessage(left)))
}

// leftoverKeychainItems names what OpenBox still has in the Keychain.
func leftoverKeychainItems(st secretStore) ([]string, error) {
	var left []string
	accounts, err := st.Accounts()
	if err != nil {
		return nil, err
	}
	for _, a := range accounts {
		left = append(left, fmt.Sprintf("the approval signing key (service %s, account %s)", approvalKeyItem.service, a))
	}
	gens, err := listSealGenerations()
	if err != nil {
		return nil, err
	}
	if len(gens) > 0 {
		left = append(left, fmt.Sprintf("%d settings seal generation item(s) (service %s)", len(gens), sealGenItem.service))
	}
	return left, nil
}

// keychainLeftMessage says what is left and how to remove it by hand, which is
// the one way left when OpenBox's engine is no longer there to do it.
func keychainLeftMessage(left []string) string {
	return "OpenBox's Keychain items were not all removed: " + strings.Join(left, "; ") +
		". Remove them in Keychain Access: open it, choose the login keychain, search for the service name, select each item and delete it (OpenBox cannot delete them once its engine is gone)"
}

// platformApprovalKeyCommand is the developer's half of the elevated step:
// provision adds a fresh item and prints its public key, prune removes
// OpenBox's items other than the pinned one's, remove removes them all. It
// refuses to run as root, whose Keychain is not the developer's.
//
// prune runs only in write_approval_pin, after the pin of a key provision has
// just made reads back; the uninstall runs remove. Every such pin is a new
// key, so the settings seal generations already in the Keychain were signed by
// a key that is not the pinned one, and after a replaced engine they name an
// engine that can no longer read them: they supply nothing, and prune removes
// them with the older keys. The seal store starts a new epoch at its next
// advance, so a lowering confirmed under the old key stops counting.
func platformApprovalKeyCommand(verb string, w io.Writer) error {
	if os.Geteuid() == 0 {
		return errors.New("refusing to run as root; the install runs this as the developer")
	}
	st := keyStoreFn()
	switch verb {
	case "export-rule-choices":
		return exportRuleChoices(w)
	case "anchor-rule-choices":
		return anchorRuleChoices(os.Stdin, w)
	case "provision", "provision-recovery":
		pub, err := provisionKey(st, trustedBinaries())
		if err != nil {
			return err
		}
		if verb == "provision-recovery" {
			sk, err := storedPrivateKey(st, pub)
			if err != nil {
				return err
			}
			clear(sk)
		}
		return writePublicKey(w, pub)
	case "verify-recovery":
		pub, err := readApprovalPinKey()
		if err != nil {
			return err
		}
		sk, err := storedPrivateKey(st, pub)
		if err == nil {
			clear(sk)
		}
		return err
	case "retire-recovery":
		state, err := readDesktopApprovalRecovery()
		if err != nil || state == nil || !state.Verified || state.NextPin == "" {
			return errors.Join(errors.New("no committed Desktop recovery to finish"), err)
		}
		pin, err := readApprovalPin()
		if err != nil || pin != state.NextPin {
			return errors.Join(errors.New("Desktop recovery has not committed"), err)
		}
		previous, err := approvalsig.ParsePublicKey(state.PreviousPin)
		if err != nil {
			return err
		}
		account := keyAccount(previous)
		if _, liveStore := st.(keychainStore); liveStore {
			sec, err := loadSecurity()
			if err != nil {
				return err
			}
			defer sec.interaction(false)()
			return sec.delete(approvalKeyItem, account)
		}
		return st.Delete(account)
	case "prune":
		pub, err := readApprovalPinKey()
		if err != nil {
			return err
		}
		return errors.Join(pruneKeys(st, pub), removeSealGenerations())
	case "remove":
		// The uninstall's: every item of OpenBox's, by this engine, which is on
		// their access list, before the engine itself is removed.
		return removeAllKeychainItems(st)
	}
	return fmt.Errorf("unknown verb %q", verb)
}

// keychainStore is OpenBox's items in the Keychain.
type keychainStore struct{}

func (keychainStore) Add(account string, seed []byte, trusted []string) error {
	if err := checkAccessList(trusted); err != nil {
		return err
	}
	sec, err := loadSecurity()
	if err != nil {
		return err
	}
	return sec.add(approvalKeyItem, account, seed, trusted)
}

func (keychainStore) Read(account string) ([][]byte, error) {
	sec, err := loadSecurity()
	if err != nil {
		return nil, err
	}
	return sec.read(approvalKeyItem, account)
}

func (keychainStore) Exists(account string) (bool, error) {
	sec, err := loadSecurity()
	if err != nil {
		return false, err
	}
	return sec.exists(approvalKeyItem, account)
}

func (keychainStore) Accounts() ([]string, error) {
	sec, err := loadSecurity()
	if err != nil {
		return nil, err
	}
	return sec.accounts(approvalKeyItem)
}

func (keychainStore) Delete(account string) error {
	sec, err := loadSecurity()
	if err != nil {
		return err
	}
	return sec.delete(approvalKeyItem, account)
}

// checkAccessList refuses to name a binary in the approval key's access list
// unless it is signed with the hardened runtime and none of the entitlements
// that let another process run code in it: the Keychain hands the key to
// whatever code runs as a listed binary, so one that DYLD_INSERT_LIBRARIES or
// a debugger can enter would hand it to the agent.
func checkAccessList(trusted []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), engineCheckTimeout)
	defer cancel()
	for _, path := range trusted {
		if err := confirm.CheckHardenedRuntime(ctx, engineCodesign, path); err != nil {
			return fmt.Errorf("refusing to name %s in the approval key's access list: %w", path, err)
		}
	}
	return nil
}

// OSStatus values the store tells apart.
const (
	errSecSuccess                      = 0
	errSecUserCanceled                 = -128
	errSecAuthFailed                   = -25293
	errSecDuplicateItem                = -25299
	errSecItemNotFound                 = -25300
	errSecInteractionNotAllowed        = -25308
	kCFStringEncodingUTF8       uint32 = 0x08000100
)

// security is the Security and CoreFoundation calls the store makes.
type security struct {
	itemCopyMatching          func(query uintptr, result *uintptr) int32
	itemAdd                   func(attrs uintptr, result *uintptr) int32
	itemDelete                func(query uintptr) int32
	accessCreate              func(descriptor, trusted uintptr, access *uintptr) int32
	trustedAppFromPath        func(path *byte, app *uintptr) int32
	setUserInteractionAllowed func(allowed bool) int32

	stringCreate     func(alloc uintptr, s string, encoding uint32) uintptr
	stringGetCString func(s uintptr, buf *byte, size int, encoding uint32) bool
	dataCreate       func(alloc uintptr, b *byte, n int) uintptr
	dataLength       func(d uintptr) int
	dataBytes        func(d uintptr) *byte
	dictionaryCreate func(alloc uintptr, keys, values *uintptr, n int, keyCB, valueCB uintptr) uintptr
	dictionaryGet    func(d, key uintptr) uintptr
	arrayCreate      func(alloc uintptr, values *uintptr, n int, cb uintptr) uintptr
	arrayCount       func(a uintptr) int
	arrayAt          func(a uintptr, i int) uintptr
	release          func(ref uintptr)

	// Constants, read from the frameworks.
	class, genericPassword, service, account, label, returnData, returnAttributes, returnRef,
	matchLimit, matchOne, matchAll, valueData, valueRef, access, cfTrue uintptr
	dictKeyCB, dictValueCB, arrayCB uintptr

	mu sync.Mutex // the interaction flag is process-wide
}

var (
	securityOnce sync.Once
	securityLib  *security
	securityErr  error
)

func loadSecurity() (*security, error) {
	securityOnce.Do(func() { securityLib, securityErr = openSecurity() })
	return securityLib, securityErr
}

func openSecurity() (*security, error) {
	secLib, err := purego.Dlopen("/System/Library/Frameworks/Security.framework/Security", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, fmt.Errorf("load the Security framework: %w", err)
	}
	cfLib, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, fmt.Errorf("load CoreFoundation: %w", err)
	}
	s := &security{}
	var errs []error
	fn := func(lib uintptr, ptr any, name string) {
		sym, err := purego.Dlsym(lib, name)
		if err != nil {
			errs = append(errs, err)
			return
		}
		purego.RegisterFunc(ptr, sym)
	}
	// value reads a framework constant: a pointer-sized global.
	value := func(lib uintptr, name string) uintptr {
		sym, err := purego.Dlsym(lib, name)
		if err != nil {
			errs = append(errs, err)
			return 0
		}
		return **(**uintptr)(unsafe.Pointer(&sym))
	}
	address := func(lib uintptr, name string) uintptr {
		sym, err := purego.Dlsym(lib, name)
		if err != nil {
			errs = append(errs, err)
		}
		return sym
	}
	fn(secLib, &s.itemCopyMatching, "SecItemCopyMatching")
	fn(secLib, &s.itemAdd, "SecItemAdd")
	fn(secLib, &s.itemDelete, "SecItemDelete")
	fn(secLib, &s.accessCreate, "SecAccessCreate")
	fn(secLib, &s.trustedAppFromPath, "SecTrustedApplicationCreateFromPath")
	fn(secLib, &s.setUserInteractionAllowed, "SecKeychainSetUserInteractionAllowed")
	fn(cfLib, &s.stringCreate, "CFStringCreateWithCString")
	fn(cfLib, &s.stringGetCString, "CFStringGetCString")
	fn(cfLib, &s.dataCreate, "CFDataCreate")
	fn(cfLib, &s.dataLength, "CFDataGetLength")
	fn(cfLib, &s.dataBytes, "CFDataGetBytePtr")
	fn(cfLib, &s.dictionaryCreate, "CFDictionaryCreate")
	fn(cfLib, &s.dictionaryGet, "CFDictionaryGetValue")
	fn(cfLib, &s.arrayCreate, "CFArrayCreate")
	fn(cfLib, &s.arrayCount, "CFArrayGetCount")
	fn(cfLib, &s.arrayAt, "CFArrayGetValueAtIndex")
	fn(cfLib, &s.release, "CFRelease")
	s.class = value(secLib, "kSecClass")
	s.genericPassword = value(secLib, "kSecClassGenericPassword")
	s.service = value(secLib, "kSecAttrService")
	s.account = value(secLib, "kSecAttrAccount")
	s.label = value(secLib, "kSecAttrLabel")
	s.returnData = value(secLib, "kSecReturnData")
	s.returnAttributes = value(secLib, "kSecReturnAttributes")
	s.returnRef = value(secLib, "kSecReturnPersistentRef")
	s.matchLimit = value(secLib, "kSecMatchLimit")
	s.matchOne = value(secLib, "kSecMatchLimitOne")
	s.matchAll = value(secLib, "kSecMatchLimitAll")
	s.valueData = value(secLib, "kSecValueData")
	s.valueRef = value(secLib, "kSecValuePersistentRef")
	s.access = value(secLib, "kSecAttrAccess")
	s.cfTrue = value(cfLib, "kCFBooleanTrue")
	s.dictKeyCB = address(cfLib, "kCFTypeDictionaryKeyCallBacks")
	s.dictValueCB = address(cfLib, "kCFTypeDictionaryValueCallBacks")
	s.arrayCB = address(cfLib, "kCFTypeArrayCallBacks")
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("the Security framework is missing a call: %w", err)
	}
	return s, nil
}

// refs collects CoreFoundation objects to release together.
type refs []uintptr

func (r *refs) add(ref uintptr) uintptr {
	if ref != 0 {
		*r = append(*r, ref)
	}
	return ref
}

func (s *security) releaseAll(r refs) {
	for _, ref := range r {
		s.release(ref)
	}
}

func (s *security) str(r *refs, v string) uintptr {
	return r.add(s.stringCreate(0, v, kCFStringEncodingUTF8))
}

// goString reads a CFString the caller does not own.
func (s *security) goString(ref uintptr) string {
	if ref == 0 {
		return ""
	}
	buf := make([]byte, 512)
	if !s.stringGetCString(ref, &buf[0], len(buf), kCFStringEncodingUTF8) {
		return ""
	}
	if i := bytes.IndexByte(buf, 0); i >= 0 {
		buf = buf[:i]
	}
	return string(buf)
}

func (s *security) dict(r *refs, kv ...uintptr) uintptr {
	n := len(kv) / 2
	keys, values := make([]uintptr, n), make([]uintptr, n)
	for i := range n {
		keys[i], values[i] = kv[2*i], kv[2*i+1]
	}
	return r.add(s.dictionaryCreate(0, &keys[0], &values[0], n, s.dictKeyCB, s.dictValueCB))
}

// query is OpenBox's items of kind it (account "" for all of them), plus
// extra key-value pairs.
func (s *security) query(r *refs, it keychainItem, account string, extra ...uintptr) uintptr {
	kv := []uintptr{s.class, s.genericPassword, s.service, s.str(r, it.service)}
	if account != "" {
		kv = append(kv, s.account, s.str(r, account))
	}
	return s.dict(r, append(kv, extra...)...)
}

// interaction sets whether this process may show a Keychain prompt and
// returns the function that sets it back to allowed.
func (s *security) interaction(allowed bool) func() {
	s.mu.Lock()
	s.setUserInteractionAllowed(allowed)
	return func() {
		s.setUserInteractionAllowed(true)
		s.mu.Unlock()
	}
}

// read returns the data of every item under account this process may read
// without a prompt: the items are listed by reference first, so one that
// would prompt (an item the agent planted) is skipped rather than failing
// the rest.
func (s *security) read(it keychainItem, account string) ([][]byte, error) {
	defer s.interaction(false)()
	var r refs
	defer func() { s.releaseAll(r) }()
	var list uintptr
	status := s.itemCopyMatching(s.query(&r, it, account, s.returnRef, s.cfTrue, s.matchLimit, s.matchAll), &list)
	if status != errSecSuccess {
		return nil, itemError(it, "read", status, false)
	}
	r.add(list)
	var seeds [][]byte
	var firstErr error
	for i := range s.arrayCount(list) {
		item := s.arrayAt(list, i)
		var data uintptr
		status := s.itemCopyMatching(s.query(&r, it, account, s.valueRef, item, s.returnData, s.cfTrue, s.matchLimit, s.matchOne), &data)
		if status != errSecSuccess {
			if firstErr == nil {
				firstErr = itemError(it, "read", status, false)
			}
			continue
		}
		r.add(data)
		n := s.dataLength(data)
		seed := make([]byte, n)
		if n > 0 {
			copy(seed, unsafe.Slice(s.dataBytes(data), n))
		}
		seeds = append(seeds, seed)
	}
	if len(seeds) == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, errNoKey
	}
	return seeds, nil
}

// exists reports an item under account, reading its attributes only: no
// secret, no prompt.
func (s *security) exists(it keychainItem, account string) (bool, error) {
	defer s.interaction(false)()
	var r refs
	defer func() { s.releaseAll(r) }()
	var out uintptr
	switch status := s.itemCopyMatching(s.query(&r, it, account, s.returnAttributes, s.cfTrue, s.matchLimit, s.matchOne), &out); status {
	case errSecSuccess:
		r.add(out)
		return true, nil
	case errSecItemNotFound:
		return false, nil
	default:
		return false, itemError(it, "find", status, false)
	}
}

// accounts lists the accounts of every item under OpenBox's service name.
func (s *security) accounts(it keychainItem) ([]string, error) {
	defer s.interaction(false)()
	var r refs
	defer func() { s.releaseAll(r) }()
	var list uintptr
	switch status := s.itemCopyMatching(s.query(&r, it, "", s.returnAttributes, s.cfTrue, s.matchLimit, s.matchAll), &list); status {
	case errSecSuccess:
	case errSecItemNotFound:
		return nil, nil
	default:
		return nil, itemError(it, "list", status, false)
	}
	r.add(list)
	seen := map[string]bool{}
	var out []string
	for i := range s.arrayCount(list) {
		if name := s.goString(s.dictionaryGet(s.arrayAt(list, i), s.account)); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

// add creates a new item under account. An item already there is an error:
// it is never replaced.
func (s *security) add(it keychainItem, account string, seed []byte, trusted []string) error {
	if len(seed) == 0 {
		return errors.New("no key to store")
	}
	var r refs
	defer func() { s.releaseAll(r) }()
	apps := make([]uintptr, 0, len(trusted))
	for _, path := range trusted {
		p, err := syscall.BytePtrFromString(path)
		if err != nil {
			return err
		}
		var app uintptr
		if status := s.trustedAppFromPath(p, &app); status != errSecSuccess {
			return itemError(it, "name "+path+" in the access list", status, true)
		}
		apps = append(apps, r.add(app))
	}
	if len(apps) == 0 {
		return errors.New("no binary to name in the key's access list")
	}
	list := r.add(s.arrayCreate(0, &apps[0], len(apps), s.arrayCB))
	var access uintptr
	if status := s.accessCreate(s.str(&r, it.label), list, &access); status != errSecSuccess {
		return itemError(it, "create the access list", status, true)
	}
	r.add(access)
	data := r.add(s.dataCreate(0, &seed[0], len(seed)))
	attrs := s.query(&r, it, account, s.label, s.str(&r, it.label), s.valueData, data, s.access, access)
	if status := s.itemAdd(attrs, nil); status != errSecSuccess {
		return itemError(it, "add", status, true)
	}
	return nil
}

func (s *security) delete(it keychainItem, account string) error {
	if account == "" {
		return errors.New("no account to remove")
	}
	var r refs
	defer func() { s.releaseAll(r) }()
	switch status := s.itemDelete(s.query(&r, it, account)); status {
	case errSecSuccess, errSecItemNotFound:
		return nil
	default:
		return itemError(it, "remove", status, true)
	}
}

// errItemExists is an add that found an item under its account: nothing was
// replaced.
var errItemExists = errors.New("an item is already there")

// itemExistsError is the developer-facing message of errItemExists.
type itemExistsError struct{ msg string }

func (e itemExistsError) Error() string      { return e.msg }
func (itemExistsError) Is(target error) bool { return target == errItemExists }

func keychainError(what string, status int32, prompts bool) error {
	return itemError(approvalKeyItem, what, status, prompts)
}

// itemError is a Keychain status for an item of kind it, as the developer
// reads it; prompts says whether the call let the Keychain show a prompt. An
// item that is not there is errNoKey.
//
// A call made with interaction off (read, exists, accounts) never shows a
// prompt, so a refusal there was not declined by anybody: the Keychain asks
// before handing an item to a program its access list does not name, and,
// unable to ask, refuses (errSecAuthFailed, errSecInteractionNotAllowed). The
// usual cause is an engine replaced by another build, which the Keychain
// does not take for the one the key was made with.
func itemError(it keychainItem, what string, status int32, prompts bool) error {
	switch status {
	case errSecItemNotFound:
		return errNoKey
	case errSecDuplicateItem:
		return itemExistsError{fmt.Sprintf("the Keychain already holds an item where a new %s was to go; nothing was replaced", strings.TrimPrefix(it.noun, "the "))}
	}
	if !prompts {
		switch status {
		case errSecInteractionNotAllowed, errSecAuthFailed, errSecUserCanceled:
			return fmt.Errorf("the Keychain refused to let this program %s %s without asking (no prompt was shown): "+
				"this OpenBox build is not on the access list of %s, which names the OpenBox build that made it. %s",
				what, it.noun, it.noun, it.refusedFix)
		}
	} else {
		switch status {
		case errSecInteractionNotAllowed:
			return fmt.Errorf("the Keychain would ask before this program may %s %s; run openbox init again", what, it.noun)
		case errSecUserCanceled, errSecAuthFailed:
			return fmt.Errorf("the Keychain prompt to %s %s was declined", what, it.noun)
		}
	}
	return fmt.Errorf("the Keychain could not %s %s (OSStatus %d)", what, it.noun, status)
}

// approvalPublicKey is this machine's approval public key, as the Team Vault enrols it.
func approvalPublicKey() (ed25519.PublicKey, error) {
	if approvalKeyStoreForTest != "" {
		return testLocalPin().Read()
	}
	return readApprovalPinKey()
}
