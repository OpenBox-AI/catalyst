package main

import (
	"bufio"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Approvals (allow grants, acknowledgements, drift answers, answered
// questions) are signed with an Ed25519 key the agent cannot read; see
// approvalsig. Every reader checks signatures with the public key alone, and
// only a process that signs reaches the private key. Where each lives is
// this system's choice:
//
//   - macOS: the public key is pinned in an administrator-owned file; the
//     private key is a Keychain item named by the pin's key id, whose access
//     list names the administrator-owned engine. The pin is written by the
//     elevated install step from a key the engine had just made, running as
//     the developer: the plan carries no key material, an existing item is
//     never adopted, and a key whose public half is not the pin's signs
//     nothing.
//   - Windows: the approval service, running as the system account, holds
//     the private key sealed to the machine and signs over a named pipe for
//     the signed OpenBox binary alone; it publishes the public key in a file
//     only it can write.
//   - Elsewhere: a key file and its public key in the OpenBox home, which
//     self-protection keeps the agent from reading. This is no stronger than
//     before signing.
//
// Hook processes never show a prompt: a key they cannot reach without one
// is unavailable, and every grant fails closed until the developer runs the
// install again.

// approvalKeyStoreForTest is set at link time by tests that build this
// binary ("file"): the key lives in files under the test's home and no
// system store is touched. A release build leaves it empty.
var approvalKeyStoreForTest = ""

// secretStore holds private key seeds, each in its own item named by an
// account (keyAccount). It never answers with "whichever item comes first":
// a caller names the account it wants, and gets every item under it so it
// can pick the one whose public key is the pinned one.
type secretStore interface {
	// Add stores seed as a new item under account whose access list names
	// trusted. It fails when an item is already there: it never replaces.
	Add(account string, seed []byte, trusted []string) error
	// Read returns the seeds of the items under account that this process
	// can read without a prompt.
	Read(account string) ([][]byte, error)
	// Exists reports whether an item is under account, without reading it.
	Exists(account string) (bool, error)
	// Accounts lists the accounts of OpenBox's items.
	Accounts() ([]string, error)
	// Delete removes the items under account.
	Delete(account string) error
}

// keyStoreFn is this system's store; tests replace it with an in-memory one.
var keyStoreFn = platformKeyStore

// errNoKey is a store with no key under the pinned account.
var errNoKey = errors.New("no approval key has been set up; run openbox init")

// errNoPin is a machine on which no approval key has been pinned.
var errNoPin = errors.New("no approval key is pinned; run openbox init")

// keyAccountPrefix starts every account OpenBox's items use.
const keyAccountPrefix = "openbox-"

// keyAccountRE is an account keyAccount makes.
var keyAccountRE = regexp.MustCompile(`^openbox-[0-9a-f]{16}$`)

// keyAccount names the item that holds pub's private key.
func keyAccount(pub ed25519.PublicKey) string {
	return keyAccountPrefix + approvalsig.KeyID(pub)[:16]
}

// installApprovalSigner makes this process sign and check approvals with
// its system's key, notes every sign and check in the trace, and lets a hook
// hand a lasting reply to the out-of-band confirmation.
func installApprovalSigner() {
	approvalsig.SetSigner(platformApprovalSigner())
	installSealGenerations()
	installCredentialKey()
	installStoreKey()
	approvalsig.SetObserver(traceApprovalEvent)
	hookflow.StartConfirmation = startReplyConfirmation
	hookflow.ConfirmPromptName = replyPromptName()
	hookflow.OutOfBandConfirmCapable = replyConfirmCapable
}

func traceApprovalEvent(e approvalsig.Event) {
	op := "verify"
	if e.Sign {
		op = "sign"
	}
	detail := map[string]any{"op": op, "kind": e.Kind}
	if e.Err != nil && e.Outcome == "unavailable" {
		detail["reason"] = e.Err.Error()
	}
	trace.Emit(trace.Record{Stage: trace.StageApproval, Outcome: e.Outcome,
		DurMS: float64(e.Duration.Microseconds()) / 1000, Detail: detail})
}

// storeSigner checks signatures with the public key pin returns and signs
// with the private key the store holds under that key's account: of the
// items there, only one whose public key is the pinned one, so an item put
// in the store under OpenBox's names signs nothing.
func storeSigner(pin approvalsig.PublicKeySource) approvalsig.Signer {
	return storeKeySigner{Signer: approvalsig.NewEd25519(func() (ed25519.PrivateKey, error) {
		pub, err := pin()
		if err != nil {
			return nil, err
		}
		return storedPrivateKey(keyStoreFn(), pub)
	}, pin), pin: pin}
}

// storeKeySigner is storeSigner's signer, with a readiness check that
// signs nothing.
type storeKeySigner struct {
	approvalsig.Signer
	pin approvalsig.PublicKeySource
}

// Ready reads the pin and asks the store whether an item is under the
// pinned key's account, without reading the item: a probe never loads the
// private key (on macOS, never reaches the Keychain item's access check).
func (s storeKeySigner) Ready() error {
	pub, err := s.pin()
	if err != nil {
		return errors.Join(approvalsig.ErrUnavailable, err)
	}
	ok, err := keyStoreFn().Exists(keyAccount(pub))
	switch {
	case err != nil:
		return errors.Join(approvalsig.ErrUnavailable, err)
	case !ok:
		return errors.Join(approvalsig.ErrUnavailable, errNoKey)
	}
	return nil
}

// LoadPrivate reads the private key and checks it against the pin, signing
// nothing: a long-lived peer (the Desktop approval broker, the resource
// lane) calls it at start, because Ready reports only that an item exists
// and stays ready after a stranger replaces the item.
func (s storeKeySigner) LoadPrivate() error {
	if l, ok := s.Signer.(approvalsig.PrivateLoader); ok {
		return l.LoadPrivate()
	}
	return approvalsig.ErrUnavailable
}

// storedPrivateKey is the private key under pub's account whose public key
// is pub.
func storedPrivateKey(st secretStore, pub ed25519.PublicKey) (ed25519.PrivateKey, error) {
	seeds, err := st.Read(keyAccount(pub))
	if err != nil {
		return nil, err
	}
	for _, seed := range seeds {
		sk, err := approvalsig.KeyFromSeed(seed)
		clear(seed)
		if err == nil && pub.Equal(sk.Public()) {
			return sk, nil
		}
	}
	if len(seeds) > 0 {
		return nil, errors.New("the approval key in the store is not the pinned one; run openbox init again")
	}
	return nil, errNoKey
}

// trustedBinaries are the programs a new key's access list names: the
// administrator-owned engine every hook runs, and this binary.
func trustedBinaries() []string {
	var out []string
	add := func(p string) {
		if p == "" {
			return
		}
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = r
		}
		for _, have := range out {
			if have == p {
				return
			}
		}
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, p)
		}
	}
	add(devconfig.AdminEnginePath())
	if self, err := os.Executable(); err == nil {
		add(self)
	}
	return out
}

// provisionKey makes a fresh key and stores it as a new item under its own
// account, readable by trusted, and returns its public key. It never reads,
// adopts or replaces an item that is already in the store.
func provisionKey(st secretStore, trusted []string) (ed25519.PublicKey, error) {
	sk, err := approvalsig.NewKey()
	if err != nil {
		return nil, err
	}
	pub := sk.Public().(ed25519.PublicKey)
	seed := sk.Seed()
	defer clear(seed)
	if err := st.Add(keyAccount(pub), seed, trusted); err != nil {
		return nil, err
	}
	return pub, nil
}

// pruneKeys removes OpenBox's items other than keep's. It runs only after
// the pin naming keep was written and read back.
func pruneKeys(st secretStore, keep ed25519.PublicKey) error {
	accounts, err := st.Accounts()
	if err != nil {
		return err
	}
	var errs []error
	for _, account := range accounts {
		if keep != nil && account == keyAccount(keep) {
			continue
		}
		errs = append(errs, st.Delete(account))
	}
	return errors.Join(errs...)
}

// writePublicKey writes pub as the provisioning child's one line of output.
func writePublicKey(w io.Writer, pub ed25519.PublicKey) error {
	_, err := fmt.Fprintln(w, approvalsig.EncodePublicKey(pub))
	return err
}

// readPublicKey reads the provisioning child's output: one line, a public
// key, nothing else.
func readPublicKey(r io.Reader) (ed25519.PublicKey, error) {
	sc := bufio.NewScanner(io.LimitReader(r, 4096))
	var lines []string
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			lines = append(lines, l)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(lines) != 1 {
		return nil, fmt.Errorf("the key provisioning printed %d lines, not one public key", len(lines))
	}
	return approvalsig.ParsePublicKey(lines[0])
}

// localPin is the public key file where no administrator-owned pin exists
// (Linux, and binaries built by tests): in the OpenBox home, as unprotected
// as the key beside it.
type localPin struct{ path string }

func (p localPin) Read() (ed25519.PublicKey, error) {
	raw, err := os.ReadFile(p.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoKey
	}
	if err != nil {
		return nil, err
	}
	return approvalsig.ParsePublicKey(string(raw))
}

func (p localPin) Write(pub ed25519.PublicKey) error {
	if err := os.MkdirAll(filepath.Dir(p.path), 0o700); err != nil {
		return err
	}
	tmp := p.path + ".tmp"
	if err := os.WriteFile(tmp, []byte(approvalsig.EncodePublicKey(pub)+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.path)
}

func (p localPin) Remove() error {
	if err := os.Remove(p.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// provisionLocal sets up a key where this account owns both halves: nothing
// when the pin's key is in the store; otherwise a fresh key, then the pin,
// then the older keys go.
func provisionLocal(st secretStore, pin localPin) error {
	if pub, err := pin.Read(); err == nil {
		if ok, err := st.Exists(keyAccount(pub)); err == nil && ok {
			return nil
		}
	}
	pub, err := provisionKey(st, trustedBinaries())
	if err != nil {
		return err
	}
	if err := pin.Write(pub); err != nil {
		return err
	}
	return pruneKeys(st, pub)
}

// removeLocal removes the pin first, then every key.
func removeLocal(st secretStore, pin localPin) error {
	if err := pin.Remove(); err != nil {
		return err
	}
	return pruneKeys(st, nil)
}

// testFileStore is the key store a test-built binary uses.
func testFileStore() secretStore {
	return fileKeyStore{dir: filepath.Join(openboxHomeOrTemp(), "approval-test-keys")}
}

// testLocalPin is the pin a test-built binary uses.
func testLocalPin() localPin {
	return localPin{path: filepath.Join(openboxHomeOrTemp(), "approval-test.pub")}
}

func openboxHomeOrTemp() string {
	home, err := devconfig.Home()
	if err != nil {
		return os.TempDir()
	}
	return home
}

// fileKeyStore keeps each seed in a 0600 file named by its account.
type fileKeyStore struct{ dir string }

func (f fileKeyStore) file(account string) (string, error) {
	if !keyAccountRE.MatchString(account) || f.dir == "" {
		return "", fmt.Errorf("%q is not an approval key account", account)
	}
	return filepath.Join(f.dir, account+".key"), nil
}

func (f fileKeyStore) Add(account string, seed []byte, _ []string) error {
	path, err := f.file(account)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := out.Write(seed)
	if err := errors.Join(werr, out.Sync(), out.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func (f fileKeyStore) Read(account string) ([][]byte, error) {
	path, err := f.file(account)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errNoKey
	}
	if err != nil {
		return nil, err
	}
	return [][]byte{b}, nil
}

func (f fileKeyStore) Exists(account string) (bool, error) {
	path, err := f.file(account)
	if err != nil {
		return false, err
	}
	_, err = os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (f fileKeyStore) Accounts() ([]string, error) {
	entries, err := os.ReadDir(f.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".key"); ok && keyAccountRE.MatchString(name) {
			out = append(out, name)
		}
	}
	return out, nil
}

func (f fileKeyStore) Delete(account string) error {
	path, err := f.file(account)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// approvalKeyInstallOps sets up this system's approval key as far as this
// account can, and returns the administrator operations that finish it (none
// when the key is already in place). engine is the administrator-owned
// engine the hooks run.
func approvalKeyInstallOps(engine string) ([]activation.AdminOp, error) {
	return platformApprovalInstallOps(engine)
}

// approvalKeyReady reports whether this process's approval key can be
// reached now, and why not, without signing anything: the pin and the store
// item on macOS and elsewhere, the published key and a ping of the service
// on Windows.
func approvalKeyReady() error {
	return approvalsig.Ready()
}

// applyApprovalOp is the elevated half of one approval-key operation.
func applyApprovalOp(op activation.AdminOp, ap activation.AdminPlan) (status, detail string, err error) {
	return platformApplyApprovalOp(op, ap)
}

// approvalOpConfirmed is the developer's read-back of one approval-key
// operation after the elevated step; for a removal it also removes what the
// developer's account owns, which only then is safe to.
func approvalOpConfirmed(op activation.AdminOp) (bool, string) {
	return platformApprovalOpConfirmed(op)
}

// approvalKeyRemoval returns the administrator operations that remove the
// approval key, and removes it itself where no administrator step is
// involved.
func approvalKeyRemoval() ([]activation.AdminOp, error) {
	return platformApprovalRemoval()
}

// runApprovalKey is `openbox approval-key provision|prune|remove`, the developer's
// half of the macOS key set-up that the elevated step runs as the plan's
// owner. Elsewhere it is refused.
func (a *app) runApprovalKey(args []string) int {
	if len(args) != 1 {
		return a.errorf("approval-key is run by the OpenBox installer or Desktop")
	}
	switch args[0] {
	case "provision", "prune", "remove", "provision-recovery", "verify-recovery", "retire-recovery", "export-rule-choices", "anchor-rule-choices":
	default:
		return a.errorf("unknown approval-key operation")
	}
	if err := platformApprovalKeyCommand(args[0], a.stdout); err != nil {
		return a.errorf("approval-key %s: %v", args[0], err)
	}
	return exitOK
}
