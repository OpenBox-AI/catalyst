//go:build darwin

package main

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

// aclWorld models what macOS does to a delete: the Keychain removes an item
// for a process on the item's access list and refuses it (-25244) to any
// other. OpenBox's items name the administrator-owned engine, so a deletion
// counts only when the engine is the one deleting and is still installed; the
// developer's own `openbox`, or the engine once it has been removed, is
// refused.
type aclWorld struct {
	mu            sync.Mutex
	keys          *memKeyStore
	gens          []string
	caller        string // "engine" or "developer"
	engineRemoved bool
	childFails    error
}

func (w *aclWorld) allowed() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.caller == "engine" && !w.engineRemoved
}

var errACLRefused = errors.New("the Keychain refused to remove the item to a process that is not on its access list (OSStatus -25244)")

// aclStore is the approval key store with the access-list rule on delete.
type aclStore struct {
	*memKeyStore
	w *aclWorld
}

func (s aclStore) Delete(account string) error {
	if !s.w.allowed() {
		return errACLRefused
	}
	return s.memKeyStore.Delete(account)
}

// as runs fn as the named process.
func (w *aclWorld) as(caller string, fn func() error) error {
	w.mu.Lock()
	prev := w.caller
	w.caller = caller
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.caller = prev
		w.mu.Unlock()
	}()
	return fn()
}

// newACLWorld installs the model: the approval key store, the settings
// generation items, and the engine child and the engine's own removal run as
// the engine. Every seam is put back when the test ends.
func newACLWorld(t *testing.T) *aclWorld {
	t.Helper()
	w := &aclWorld{keys: &memKeyStore{}, caller: "developer", gens: []string{"g1", "g2", "g3"}}
	prevStore, prevList, prevRemove, prevItems, prevChild := keyStoreFn, listSealGenerations, removeSealGenerations, removeKeychainItems, runKeyChild
	keyStoreFn = func() secretStore { return aclStore{w.keys, w} }
	listSealGenerations = func() ([]string, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return append([]string(nil), w.gens...), nil
	}
	removeSealGenerations = func() error {
		if !w.allowed() {
			return errACLRefused
		}
		w.mu.Lock()
		w.gens = nil
		w.mu.Unlock()
		return nil
	}
	// `openbox approval-key remove` run as the developer by the engine, which
	// is the engine's identity for the Keychain while it is installed.
	runKeyChild = func(_ activation.AdminPlan, verb string) ([]byte, error) {
		if w.childFails != nil {
			return nil, w.childFails
		}
		var out bytes.Buffer
		err := w.as("engine", func() error { return platformApprovalKeyCommand(verb, &out) })
		return out.Bytes(), err
	}
	// The developer's fallback run of the engine, in the same identity.
	removeKeychainItems = func() error {
		return w.as("engine", func() error { return removeAllKeychainItems(keyStoreFn()) })
	}
	t.Cleanup(func() {
		keyStoreFn, listSealGenerations, removeSealGenerations, removeKeychainItems, runKeyChild = prevStore, prevList, prevRemove, prevItems, prevChild
	})
	removePinForTest(t)
	return w
}

// install provisions the approval key through the model and pins it. Its
// prune removes the generation items made before it, which no longer verify
// under the new key; the hooks then make new ones, signed with it.
func (w *aclWorld) install(t *testing.T) {
	t.Helper()
	writePin(t, testPlan())
	if accounts, _ := w.keys.Accounts(); len(accounts) != 1 {
		t.Fatalf("setup: %d approval key items", len(accounts))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.gens) != 0 {
		t.Fatalf("setup: the install's prune left the earlier generation items %v", w.gens)
	}
	w.gens = []string{"g4", "g5"}
}

func (w *aclWorld) left(t *testing.T) []string {
	t.Helper()
	left, err := leftoverKeychainItems(keyStoreFn())
	if err != nil {
		t.Fatal(err)
	}
	return left
}

// The old order, as the real-Mac run found it: the administrator step removes
// the pin and then the engine, and the developer's process deletes the items
// afterwards. With the engine gone, no process on the access list is left, so
// the Keychain refuses the delete and the signing key and the generation items
// stay behind. This test is what the model says about that order.
func TestTheOldUninstallOrderLeavesTheKeychainItemsBehind(t *testing.T) {
	w := newACLWorld(t)
	w.install(t)
	if err := os.Remove(devconfig.ApprovalKeyPinFor("darwin")); err != nil { // the admin step removed the pin
		t.Fatal(err)
	}
	w.engineRemoved = true // and then the engine: the plan's last operation
	err := errors.Join(pruneKeys(keyStoreFn(), nil), removeSealGenerations())
	if err == nil {
		t.Fatal("the model let a process that is not on the access list delete")
	}
	if left := w.left(t); len(left) != 2 {
		t.Fatalf("left after the old order: %v, want the signing key and the generation items", left)
	}
}

// The new order: the administrator step removes the pin and has the engine
// remove the items as the developer, while the engine is still installed, and
// only then removes the engine. Nothing is left and the read-back confirms it.
func TestTheEngineRemovesTheKeychainItemsBeforeItIsRemoved(t *testing.T) {
	w := newACLWorld(t)
	w.install(t)
	op := activation.AdminOp{Kind: activation.AdminOpRemoveApprovalPin}
	if status, detail, err := applyApprovalOp(op, testPlan()); err != nil || status != "applied" {
		t.Fatalf("remove_approval_pin = %s %s %v", status, detail, err)
	}
	if left := w.left(t); len(left) != 0 {
		t.Fatalf("left after the administrator step: %v", left)
	}
	w.engineRemoved = true // remove_engine, the plan's last operation
	results, confirmed, err := finalizeHooksPlan(activation.AdminPlan{Ops: []activation.AdminOp{op}})
	if err != nil || !confirmed || len(results) != 1 || results[0].Status != "applied" {
		t.Fatalf("finalize = %+v %v %v", results, confirmed, err)
	}
}

// A removal that cannot run the engine stops the plan at that operation, so
// the engine is still installed for the retry, and says so; the retry, with no
// pin left, removes the items through the engine.
func TestAFailedKeychainRemovalLeavesTheEngineForARetry(t *testing.T) {
	w := newACLWorld(t)
	w.install(t)
	w.childFails = errors.New("the approval key remove as the developer: no session")
	op := activation.AdminOp{Kind: activation.AdminOpRemoveApprovalPin}
	status, detail, err := applyApprovalOp(op, testPlan())
	if err == nil || status != "failed" || !strings.Contains(detail, "engine is left in place") {
		t.Fatalf("remove_approval_pin = %s %q %v, want a failure that says the engine stays", status, detail, err)
	}
	if left := w.left(t); len(left) != 2 {
		t.Fatalf("the items were removed although the child failed: %v", left)
	}
	w.childFails = nil
	if ops, err := approvalKeyRemoval(); err != nil || len(ops) != 0 {
		t.Fatalf("retry with no pin left: ops %+v, %v", ops, err)
	}
	if left := w.left(t); len(left) != 0 {
		t.Fatalf("the retry left %v", left)
	}
}

// With no engine to do it, a removal that cannot remove what it should is an
// error naming what is left, never a quiet success.
func TestARemovalWithNoEngineNamesWhatIsLeft(t *testing.T) {
	w := newACLWorld(t)
	w.install(t)
	_ = os.Remove(devconfig.ApprovalKeyPinFor("darwin"))
	w.engineRemoved = true
	ops, err := approvalKeyRemoval()
	if err == nil || len(ops) != 0 {
		t.Fatalf("a removal that left the key behind = %+v, %v", ops, err)
	}
	for _, want := range []string{"approval signing key", "ai.openbox.approval-signing-key", "settings seal generation", "Keychain Access"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q:\n%v", want, err)
		}
	}
}

// In text mode, an uninstall whose Keychain items were left behind is a failure
// the developer reads: the run returns false, the items are named with where to
// remove them, and it is not reported as done.
func TestTheTextModeUninstallNamesTheItemsLeftInTheKeychain(t *testing.T) {
	isolateHome(t)
	w := newACLWorld(t)
	w.install(t)
	prev := elevateFn
	elevateFn = func(*app, activation.AdminPlanRef) (elevation, string) {
		// The administrator step as it ran before this change: the pin and the
		// engine go, and nothing removes the items.
		_ = os.Remove(devconfig.ApprovalKeyPinFor("darwin"))
		w.engineRemoved = true
		return elevationApplied, ""
	}
	t.Cleanup(func() { elevateFn = prev })

	a, out, errb := testApp(nil)
	ok := a.runHooksPlan(activation.AdminPlan{Purpose: activation.AdminPurposeRemoveHooks,
		Ops: []activation.AdminOp{{Kind: activation.AdminOpRemoveApprovalPin}}}, nil)
	if ok {
		t.Fatalf("a removal that left the approval key in the Keychain was reported as done\nstdout: %s\nstderr: %s", out, errb)
	}
	got := errb.String()
	for _, want := range []string{"approval signing key", "ai.openbox.approval-signing-key", "settings seal generation", "Keychain Access"} {
		if !strings.Contains(got, want) {
			t.Errorf("text mode does not say %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "run `openbox doctor`") {
		t.Errorf("the generic hooks message was given for a Keychain failure:\n%s", got)
	}
}
