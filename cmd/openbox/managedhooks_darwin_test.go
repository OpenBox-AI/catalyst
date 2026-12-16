//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
)

// signedEngine is the engine bytes the codesign stand-in treats as signed by
// OpenBox; any other bytes fail its requirement check.
const signedEngine = "#!/bin/sh\n# the OpenBox engine, signed\nexit 0\n"

// engineCodesignFake stands in for /usr/bin/codesign in the engine checks. A
// --verify passes only for a file holding signedEngine, judged by the bytes
// at the path it is given; -d reports flags; --entitlements prints ents.
type engineCodesignFake struct {
	flags, ents string
	verified    []string
}

func (f *engineCodesignFake) run(_ context.Context, args ...string) ([]byte, []byte, error) {
	path := args[len(args)-1]
	switch {
	case args[0] == "--verify":
		f.verified = append(f.verified, path)
		if raw, err := os.ReadFile(path); err != nil || string(raw) != signedEngine {
			return nil, []byte(path + ": code failed to satisfy specified code requirement(s)"), errors.New("exit status 3")
		}
		return nil, nil, nil
	case args[1] == "--entitlements":
		return []byte(f.ents), nil, nil
	}
	return nil, []byte("CodeDirectory v=20500 size=1 flags=" + f.flags + " hashes=1+0 location=embedded\n"), nil
}

// withEngineCheck puts the real engine signature check back, with run for
// codesign and team for the linked signing team, for one test.
func withEngineCheck(t *testing.T, run confirm.Codesign, team string) {
	t.Helper()
	prevVerify, prevRun, prevTeam := verifyEngineCopy, engineCodesign, confirm.TeamID
	verifyEngineCopy, engineCodesign, confirm.TeamID = verifyEngineSignature, run, team
	t.Cleanup(func() { verifyEngineCopy, engineCodesign, confirm.TeamID = prevVerify, prevRun, prevTeam })
}

// noKeyChild fails the test if the approval key is provisioned.
func noKeyChild(t *testing.T) {
	t.Helper()
	withKeyChild(t, func(_ activation.AdminPlan, verb string) ([]byte, error) {
		t.Errorf("the approval key child ran %q", verb)
		return nil, errors.New("no key child in this test")
	})
}

// leftoverTemps lists temporary copies left in the engine folder.
func leftoverTemps(t *testing.T) []string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), ".*.tmp"))
	return matches
}

// The engine is put where the hooks run it only when the copy in the
// administrator-owned folder satisfies the signature check: the check reads
// the copy, never the source the plan names, so rewriting the plan's source
// to another file gets nothing in that the check would not accept. A refused
// copy leaves the old engine in place and no key is provisioned.
func TestEngineCopyIsRefusedUnlessItsSignatureChecks(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	removePinForTest(t)
	cs := &engineCodesignFake{flags: "0x10000(runtime)"}
	withEngineCheck(t, cs.run, "ABCDE12345")
	dir := t.TempDir()
	signed := filepath.Join(dir, "signed", "openbox")
	writeEngineFile(t, signed, signedEngine)
	if err := applyEngine(signed); err != nil {
		t.Fatalf("a signed engine was refused: %v", err)
	}
	admin := devconfig.AdminEnginePath()
	if got := string(readFileForTest(t, admin)); got != signedEngine {
		t.Fatalf("the engine in place is %q", got)
	}
	for _, p := range cs.verified {
		if filepath.Dir(p) != filepath.Dir(admin) {
			t.Fatalf("the signature check read %s, not a copy in the administrator-owned folder", p)
		}
	}

	// The plan's source rewritten to the agent's binary, with the approval
	// key made in the same step.
	other := filepath.Join(dir, "other", "openbox")
	writeEngineFile(t, other, allowAll)
	noKeyChild(t)
	ap := activation.AdminPlan{UID: os.Getuid(), Purpose: activation.AdminPurposeInstallHooks, Ops: []activation.AdminOp{
		{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": other}},
		{Kind: activation.AdminOpWriteApprovalPin},
	}}
	if err := applyHooksPlan(ap, func(activation.AdminOpResult) {}); err == nil {
		t.Fatal("an engine whose signature does not check was installed")
	}
	if got := string(readFileForTest(t, admin)); got != signedEngine {
		t.Fatalf("a refused copy replaced the engine: %q", got)
	}
	if left := leftoverTemps(t); len(left) != 0 {
		t.Fatalf("a refused copy was left behind: %v", left)
	}
	if _, err := os.Lstat(devconfig.ApprovalKeyPinFor("darwin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an approval key was pinned: %v", err)
	}

	// An engine an earlier, unchecked install left in place is not kept on
	// its bytes: the install refuses it even when the source matches it.
	writeEngineFile(t, admin, allowAll)
	if err := applyEngine(other); err == nil {
		t.Fatal("an unsigned engine already in place was kept")
	}
}

// buildTinyBinary builds a do-nothing Go program at dir/openbox, so a test
// can sign it ad hoc without touching any keychain.
func buildTinyBinary(t *testing.T, dir string) string {
	t.Helper()
	if _, err := os.Stat(codesignTool); err != nil {
		t.Skip("no /usr/bin/codesign")
	}
	src := t.TempDir()
	writeEngineFile(t, filepath.Join(src, "main.go"), "package main\n\nfunc main() {}\n")
	writeEngineFile(t, filepath.Join(src, "go.mod"), "module tiny\n\ngo 1.22\n")
	out := filepath.Join(dir, "openbox")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = src
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, msg)
	}
	return out
}

const codesignTool = "/usr/bin/codesign"

// signAdHoc signs path ad hoc (no identity, no keychain) with extra options.
func signAdHoc(t *testing.T, path string, extra ...string) {
	t.Helper()
	args := append([]string{"--force", "-s", "-"}, extra...)
	if msg, err := exec.Command(codesignTool, append(args, path)...).CombinedOutput(); err != nil {
		t.Fatalf("codesign: %v\n%s", err, msg)
	}
}

var cdhashLine = regexp.MustCompile(`(?m)^CDHash=([0-9a-f]{40})$`)

// cdhashOf is the code directory hash codesign reports for path.
func cdhashOf(t *testing.T, path string) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command(codesignTool, "-d", "--verbose=4", path)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("codesign -d: %v\n%s", err, stderr.String())
	}
	m := cdhashLine.FindStringSubmatch(stderr.String())
	if m == nil {
		t.Fatalf("no CDHash in:\n%s", stderr.String())
	}
	return m[1]
}

// writeDevFlag pins hash as the development engine, mode perm.
func writeDevFlag(t *testing.T, hash string, perm os.FileMode) {
	t.Helper()
	path := devconfig.AdminDevEngineFlagPath()
	writeManagedForTest(t, path, []byte(hash+"\n"))
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
}

// The real codesign decides, on real binaries signed ad hoc: an ad hoc
// hardened-runtime build fails a team requirement, so a build linked with
// OpenBox's team refuses it, development pin or not. A build with no team
// refuses it unless an administrator pinned its exact code directory hash, in
// a file nobody else can write; it then installs it. A build without the
// hardened runtime is refused even when pinned.
func TestEngineSignatureCheckWithTheRealCodesign(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	dir := t.TempDir()
	hardened := buildTinyBinary(t, filepath.Join(dir, "hardened"))
	signAdHoc(t, hardened, "-o", "runtime", "-i", confirm.EngineIdentifier)
	plain := buildTinyBinary(t, filepath.Join(dir, "plain"))
	signAdHoc(t, plain, "-i", confirm.EngineIdentifier)
	hash, plainHash := cdhashOf(t, hardened), cdhashOf(t, plain)
	admin := devconfig.AdminEnginePath()
	old := "#!/bin/sh\n# the engine installed before\n"

	install := func(source string) error {
		t.Helper()
		writeEngineFile(t, admin, old)
		err := applyEngine(source)
		if err != nil {
			if got := string(readFileForTest(t, admin)); got != old {
				t.Fatal("a refused engine replaced the one in place")
			}
			if left := leftoverTemps(t); len(left) != 0 {
				t.Fatalf("a refused copy was left behind: %v", left)
			}
		}
		return err
	}

	withEngineCheck(t, confirm.ExecCodesign, "ABCDE12345")
	if err := install(hardened); err == nil {
		t.Fatal("a team build installed an ad hoc engine")
	}
	writeDevFlag(t, hash, 0o644)
	if err := install(hardened); err == nil {
		t.Fatal("a team build honoured the development pin")
	}

	confirm.TeamID = ""
	_ = os.Remove(devconfig.AdminDevEngineFlagPath())
	if err := install(hardened); err == nil || !strings.Contains(err.Error(), "allow-dev-engine") {
		t.Fatalf("an unpinned development engine: %v", err)
	}
	writeDevFlag(t, strings.Repeat("0", 40), 0o644)
	if err := install(hardened); err == nil {
		t.Fatal("an engine other than the pinned one was installed")
	}
	writeDevFlag(t, hash, 0o664)
	if err := install(hardened); err == nil {
		t.Fatal("a development pin its group can write was honoured")
	}
	writeDevFlag(t, plainHash, 0o644)
	if err := install(plain); err == nil || !strings.Contains(err.Error(), "hardened runtime") {
		t.Fatalf("a pinned engine without the hardened runtime: %v", err)
	}
	writeDevFlag(t, hash, 0o644)
	if err := install(hardened); err != nil {
		t.Fatalf("the pinned development engine was refused: %v", err)
	}
	if !bytes.Equal(readFileForTest(t, admin), readFileForTest(t, hardened)) {
		t.Fatal("the pinned engine is not what was installed")
	}
}

// The installed engine's version is read only once its signature checks, as
// a fresh copy's must: a newer signed engine blocks an older signed one, and
// one that fails the check is never run and is replaced, whatever version it
// would report.
func TestOnlyASignedInstalledEngineBlocksADowngrade(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	const mark = "# signed by OpenBox"
	withEngineCheck(t, func(_ context.Context, args ...string) ([]byte, []byte, error) {
		path := args[len(args)-1]
		switch {
		case args[0] == "--verify":
			if raw, err := os.ReadFile(path); err != nil || !strings.Contains(string(raw), mark) {
				return nil, []byte("code failed to satisfy specified code requirement(s)"), errors.New("exit status 3")
			}
			return nil, nil, nil
		case args[1] == "--entitlements":
			return nil, nil, nil
		}
		return nil, []byte("CodeDirectory v=20500 size=1 flags=0x10000(runtime) hashes=1+0 location=embedded\n"), nil
	}, "ABCDE12345")
	older := sourceEngineForTest(t, versionedEngine("1.2.0", "release", mark))

	installedEngineForTest(t, versionedEngine("1.5.0", "release", mark))
	if err := applyEngine(older); err == nil || !strings.Contains(err.Error(), "older") {
		t.Fatalf("an older signed engine replaced a newer signed one: %v", err)
	}

	ran := filepath.Join(t.TempDir(), "ran")
	installedEngineForTest(t, "#!/bin/sh\ntouch '"+ran+"'\nprintf '%s\\n' '"+versionDoc("9.0.0", "release")+"'\n")
	if err := applyEngine(older); err != nil {
		t.Fatalf("an installed engine that fails its signature check blocked the install: %v", err)
	}
	if _, err := os.Lstat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the unsigned installed engine was run: %v", err)
	}
	if got := string(readFileForTest(t, devconfig.AdminEnginePath())); !strings.Contains(got, mark) {
		t.Errorf("the engine is %q", got)
	}
}
