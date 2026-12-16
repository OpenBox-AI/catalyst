//go:build darwin

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

// countingCodesign stands in for codesign and counts the hardened-runtime
// reads (`-d --verbose=2`): one per binary the check actually runs on.
func countingCodesign(flags string, runs *atomic.Int32) func(context.Context, ...string) ([]byte, []byte, error) {
	cs := &engineCodesignFake{flags: flags}
	return func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if len(args) > 1 && args[0] == "-d" && args[1] == "--verbose=2" {
			runs.Add(1)
		}
		return cs.run(ctx, args...)
	}
}

func twoBinaries(t *testing.T) (a, b string) {
	t.Helper()
	dir := t.TempDir()
	a, b = filepath.Join(dir, "engine"), filepath.Join(dir, "openbox")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, []byte("binary "+filepath.Base(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

// A binary that passed the hardened-runtime check is not checked again by the
// next process while its content is the same, and is checked again once the
// content changes.
func TestTheHardenedCheckRunsOncePerBinaryContent(t *testing.T) {
	isolateHome(t)
	resetHardenedMemo()
	t.Cleanup(approvalsigtest.Use())
	var runs atomic.Int32
	withEngineCheck(t, countingCodesign("0x10000(runtime)", &runs), "ABCDE12345")
	a, b := twoBinaries(t)

	if err := checkAccessListRemembered([]string{a, b}); err != nil {
		t.Fatal(err)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("the first check read %d signatures, want 2", got)
	}
	for range 3 {
		resetHardenedMemo() // as a new process: only the signed memory file remains
		if err := checkAccessListRemembered([]string{a, b}); err != nil {
			t.Fatal(err)
		}
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("the signatures were read again for unchanged binaries: %d reads", got)
	}
	if err := os.WriteFile(b, []byte("binary openbox, rebuilt"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkAccessListRemembered([]string{a, b}); err != nil {
		t.Fatal(err)
	}
	if got := runs.Load(); got != 3 {
		t.Fatalf("a rebuilt binary was not checked again: %d reads, want 3", got)
	}
}

// Only a pass is remembered: a binary that fails keeps failing, and is read
// again each time.
func TestAFailedHardenedCheckIsNeverRemembered(t *testing.T) {
	isolateHome(t)
	resetHardenedMemo()
	t.Cleanup(approvalsigtest.Use())
	var runs atomic.Int32
	withEngineCheck(t, countingCodesign("0x20002(adhoc,linker-signed)", &runs), "ABCDE12345")
	a, b := twoBinaries(t)
	for i := range 3 {
		resetHardenedMemo()
		if err := checkAccessListRemembered([]string{a, b}); err == nil {
			t.Fatalf("check %d passed a binary with no hardened runtime", i)
		}
	}
	if got := runs.Load(); got != 3 {
		t.Fatalf("%d reads over three checks, want one each", got)
	}
}

// The memory is a file the agent can write: an entry it writes, or one it
// copies from another binary, does not verify and the binary is checked.
func TestAForgedHardenedEntryDoesNotSkipTheCheck(t *testing.T) {
	isolateHome(t)
	t.Cleanup(approvalsigtest.Use())
	a, _ := twoBinaries(t)
	content, err := os.ReadFile(a)
	if err != nil {
		t.Fatal(err)
	}
	sumBytes := sha256.Sum256(content)
	sum := hex.EncodeToString(sumBytes[:])
	path, err := hardenedCachePath()
	if err != nil {
		t.Fatal(err)
	}

	var good atomic.Int32
	resetHardenedMemo()
	withEngineCheck(t, countingCodesign("0x10000(runtime)", &good), "ABCDE12345")
	if err := checkAccessListRemembered([]string{a}); err != nil {
		t.Fatal(err)
	}
	var real []hardenedEntry
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &real); err != nil || len(real) != 1 {
		t.Fatalf("setup: the memory holds %d entries (%v)", len(real), err)
	}

	for name, forged := range map[string][]hardenedEntry{
		"no signature":       {{hardenedFields{Path: a, SHA256: sum}, ""}},
		"made-up signature":  {{hardenedFields{Path: a, SHA256: sum}, "v1.forged"}},
		"another path's one": {{hardenedFields{Path: a + "x", SHA256: sum}, real[0].Sig}},
		"another content's":  {{hardenedFields{Path: a, SHA256: "00" + sum[2:]}, real[0].Sig}},
	} {
		raw, _ := json.Marshal(forged)
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		var runs atomic.Int32
		resetHardenedMemo()
		withEngineCheck(t, countingCodesign("0x20002(adhoc,linker-signed)", &runs), "ABCDE12345")
		if err := checkAccessListRemembered([]string{a}); err == nil {
			t.Fatalf("%s: a forged entry let a binary with no hardened runtime through", name)
		}
		if runs.Load() != 1 {
			t.Fatalf("%s: the binary was not checked (%d reads)", name, runs.Load())
		}
	}

	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var runs atomic.Int32
	resetHardenedMemo()
	withEngineCheck(t, countingCodesign("0x10000(runtime)", &runs), "ABCDE12345")
	if err := checkAccessListRemembered([]string{a}); err != nil || runs.Load() != 1 {
		t.Fatalf("an unreadable memory: %v, %d reads, want a full check", err, runs.Load())
	}
}

// resetHardenedMemo forgets which binaries this process already passed.
func resetHardenedMemo() {
	hardenedChecked.mu.Lock()
	hardenedChecked.key = ""
	hardenedChecked.mu.Unlock()
}

// The check runs once for a set of binaries in a process, however many items
// are written: a second call with the same binaries does not read a signature
// even when the memory file is gone.
func TestTheHardenedCheckRunsOncePerProcessForTheSameBinaries(t *testing.T) {
	isolateHome(t)
	t.Cleanup(approvalsigtest.Use())
	resetHardenedMemo()
	var runs atomic.Int32
	withEngineCheck(t, countingCodesign("0x10000(runtime)", &runs), "ABCDE12345")
	a, b := twoBinaries(t)
	for range 4 {
		if err := checkAccessListRemembered([]string{a, b}); err != nil {
			t.Fatal(err)
		}
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("%d signature reads over four calls, want the two of the first", got)
	}
	path, _ := hardenedCachePath()
	_ = os.Remove(path)
	if err := checkAccessListRemembered([]string{a, b}); err != nil || runs.Load() != 2 {
		t.Fatalf("with the memory file gone: %v, %d reads", err, runs.Load())
	}
}

// The binaries are checked where they are, never on a copy in a folder the
// agent owns: codesign is given each binary's own path.
func TestTheHardenedCheckLooksAtTheBinaryInPlace(t *testing.T) {
	isolateHome(t)
	t.Cleanup(approvalsigtest.Use())
	resetHardenedMemo()
	a, b := twoBinaries(t)
	var handed []string
	cs := &engineCodesignFake{flags: "0x10000(runtime)"}
	withEngineCheck(t, func(ctx context.Context, args ...string) ([]byte, []byte, error) {
		if len(args) > 1 && args[0] == "-d" && args[1] == "--verbose=2" {
			handed = append(handed, args[len(args)-1])
		}
		return cs.run(ctx, args...)
	}, "ABCDE12345")
	if err := checkAccessListRemembered([]string{a, b}); err != nil {
		t.Fatal(err)
	}
	if len(handed) != 2 || handed[0] != a || handed[1] != b {
		t.Fatalf("codesign was given %v, want %v", handed, []string{a, b})
	}
}

// Only a binary that an administrator alone can change is named in an item's
// access list: root-owned, not writable by anyone else, in a folder chain of
// the same kind. Anything the account itself owns is left off, and with no
// binary left nothing is written.
func TestOnlyAdministratorOwnedBinariesAreNamedInTheAccessList(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "openbox")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Only root is an administrator, as on a real machine: the file is owned by
	// the account that runs the test, so it is left off.
	restore := devconfig.SetAdminOwnerForTest(func(owner string) bool { return owner == "0" })
	if got := rootOwnedBinaries([]string{bin}); len(got) != 0 {
		restore()
		t.Fatalf("a binary the account owns was kept: %v", got)
	}
	restore()
	// With this account's uid standing in for root, the rule keeps it, and the
	// folder chain and the file mode still decide.
	defer devconfig.SetAdminOwnerForTest(func(owner string) bool { return owner == "0" || owner == fmt.Sprint(os.Getuid()) })()
	if got := rootOwnedBinaries([]string{bin}); len(got) != 1 {
		t.Skipf("the temporary folder's chain is not one the rule accepts here: %v", got)
	}
	if err := os.Chmod(bin, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := rootOwnedBinaries([]string{bin}); len(got) != 0 {
		t.Fatalf("a world-writable binary was kept: %v", got)
	}
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := rootOwnedBinaries([]string{bin}); len(got) != 0 {
		t.Fatalf("a binary in a world-writable folder was kept: %v", got)
	}
	_ = os.Chmod(dir, 0o700)
	if got := rootOwnedBinaries([]string{filepath.Join(dir, "missing")}); len(got) != 0 {
		t.Fatalf("a missing binary was kept: %v", got)
	}
}
