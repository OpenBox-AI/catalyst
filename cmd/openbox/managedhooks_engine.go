package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Every managed hook runs one administrator-owned engine
// (devconfig.AdminEnginePath), by absolute path. A copy the developer owns,
// in their home or a tool's plugin bundle, is never a hook's target: the
// agent runs as the developer and could swap it for one that allows
// everything. The install copies the engine it would have used into that
// location in the same administrator step that writes the managed files
// (install_engine), and uninstall removes it last (remove_engine).

// engineSourceFn is the binary an install copies into the administrator-owned
// engine; a seam so a test, whose own binary is not named openbox, can stand
// one in.
var engineSourceFn = providers.EngineSource

func engineSourceWithCompanions() (string, error) {
	source, err := engineSourceFn()
	if err != nil || (runtime.GOOS != "darwin" && runtime.GOOS != "windows") || lms.JevScorerSHA256 == "" {
		return source, err
	}
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return selectEngineSourceWithCompanions(source, executable)
}

func selectEngineSourceWithCompanions(source, executable string) (string, error) {
	// Desktop setup stages the CLI in the developer's bin directory. The
	// pinned scorer stays in the app's Resources for the installer.
	if hasJevBundle(engineItems(source)) {
		return source, nil
	}
	if hasJevBundle(engineItems(executable)) {
		return executable, nil
	}
	// A direct Terminal invocation runs the staged CLI, outside the app.
	// Only use the app's resources when its engine is the same build.
	// On macOS the app is Catalyst.app; OpenBox.app is its name before that, which an in-place
	// update keeps.
	var packages []string
	switch runtime.GOOS {
	case "darwin":
		packages = []string{"/Applications/Catalyst.app/Contents/MacOS/openbox", "/Applications/OpenBox.app/Contents/MacOS/openbox"}
	case "windows":
		programFiles := filepath.Dir(filepath.Dir(devconfig.AdminEnginePath()))
		packages = []string{filepath.Join(programFiles, "OpenBox Desktop", "openbox.exe")}
	}
	for _, packaged := range packages {
		if source == executable && matchesDesktopPackage(executable, packaged) {
			return packaged, nil
		}
	}
	return "", errors.New("cannot find the matching OpenBox Desktop Jev-Style bundle; run setup from the installed Catalyst app")
}

func matchesDesktopPackage(executable, packaged string) bool {
	if !hasJevBundle(engineItems(packaged)) {
		return false
	}
	digest := func(path string) (string, error) {
		f, _, err := openEngineFile(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		sum, err := fileSum(f)
		return hex.EncodeToString(sum), err
	}
	want, err := digest(executable)
	if err != nil {
		return false
	}
	got, err := digest(packaged)
	return err == nil && got == want
}

// maxEngineBytes bounds what the elevated step copies: the engine and its
// helpers together.
const maxEngineBytes = 512 << 20

const maxJevBundleBytes = 1400 << 20

// engineFolderCost is what a folder takes from the copy budget, so a source
// cannot make the elevated step create folders without end.
const engineFolderCost = 64 << 10

// unsealedName reports a file codesign leaves out of an app's seal. Finder
// writes .DS_Store into folders it shows.
func unsealedName(name string) bool {
	return strings.EqualFold(name, ".DS_Store") || strings.EqualFold(name, "locversion.plist")
}

// engineItemCopyBudget gives the bundled model its own bounded allowance.
// The engine and the other helpers share the caller's remaining budget.
func engineItemCopyBudget(dest string, remaining *int64) *int64 {
	if filepath.Base(dest) == lms.JevBundleDir {
		jevBudget := int64(maxJevBundleBytes)
		return &jevBudget
	}
	return remaining
}

// approvalAppBundle is the Allow once dialog the macOS app bundles beside the
// confirmation helper.
const approvalAppBundle = "OpenBox Approval.app"

// engineHelperNames are what the out-of-band confirmation finds beside the
// engine it runs from (oobconfirm.go), copied with it when the source has
// them: macOS's confirmation helper and Allow once dialog.
var engineHelperNames = []string{confirm.Binary, approvalAppBundle}

// Protected access lists for OpenBox's administrator-owned folders on
// Windows: nothing inherited, the system account and Administrators in full
// control, every user reading. The engine folder also lets users run what is
// in it.
const (
	sddlUsersReadExecute = "0x1200a9" // FILE_GENERIC_READ | FILE_GENERIC_EXECUTE
	sddlUsersRead        = "0x120089" // FILE_GENERIC_READ
)

// protectedDirSDDL is a folder's protected access list: SYSTEM and
// BUILTIN\Administrators in full control, BUILTIN\Users with usersMask,
// inherited by every file and folder below.
func protectedDirSDDL(usersMask string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;" + usersMask + ";;;BU)"
}

// engineItem is one thing install_engine places: the engine, or a helper
// that sits beside it.
type engineItem struct{ src, dst string }

// engineItems are the engine and the helpers found beside source, each with
// where it goes. A helper is beside the engine, or, for an engine inside a
// macOS app (Contents/MacOS), in the app's Resources, as oobconfirm.go looks.
func engineItems(source string) []engineItem {
	dest := devconfig.AdminEnginePath()
	items := []engineItem{{source, dest}}
	dirs := []string{filepath.Dir(source)}
	if contents := filepath.Dir(filepath.Dir(source)); filepath.Base(filepath.Dir(source)) == "MacOS" &&
		filepath.Base(contents) == "Contents" && strings.HasSuffix(filepath.Base(filepath.Dir(contents)), ".app") {
		dirs = append(dirs, filepath.Join(contents, "Resources"))
	}
	helpers := engineHelperNames
	if lms.JevScorerSHA256 != "" {
		helpers = append(append([]string(nil), helpers...), lms.JevBundleDir)
	}
	for _, name := range helpers {
		for _, dir := range dirs {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				items = append(items, engineItem{filepath.Join(dir, name), filepath.Join(filepath.Dir(dest), name)})
				break
			}
		}
	}
	return items
}

// engineInstallOps is the install_engine operation a hooks install starts
// with, or none when the administrator-owned engine already holds source's
// bytes (and its helpers') and is administrator-owned.
func engineInstallOps(source string) ([]activation.AdminOp, error) {
	if devconfig.AdminEnginePath() == "" {
		return nil, nil
	}
	if err := activation.ValidateEngineName(source); err != nil {
		return nil, err
	}
	if adminEngineCurrent(source) {
		return nil, nil
	}
	return []activation.AdminOp{{Kind: activation.AdminOpInstallEngine, Args: map[string]string{"source": source}}}, nil
}

// adminEngineCurrent reports an administrator-owned engine with source's
// bytes, and every helper beside source in place beside it.
func adminEngineCurrent(source string) bool {
	if checkAdminEngine() != nil {
		return false
	}
	items := engineItems(source)
	if lms.JevScorerSHA256 != "" && !hasJevBundle(items) {
		return false
	}
	for _, it := range items {
		if same, err := sameEngineTree(it.src, it.dst); err != nil || !same {
			return false
		}
		if filepath.Base(it.dst) == lms.JevBundleDir && lms.VerifyJevPackage(it.src) != nil {
			return false
		}
	}
	return true
}

func hasJevBundle(items []engineItem) bool {
	for _, item := range items {
		if filepath.Base(item.dst) == lms.JevBundleDir {
			return true
		}
	}
	return false
}

// sameEngineTree reports whether dst holds src's bytes, dst every part of it
// administrator-owned.
func sameEngineTree(src, dst string) (bool, error) {
	want, err := engineTreeDigest(src, func(*os.File, os.FileInfo) error { return nil })
	if err != nil {
		return false, err
	}
	got, err := installedEngineDigest(dst)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil && got == want, err
}

// installAdminEngine is install_engine's elevated half: every item is checked
// on the file (a regular file or folder of them, no link, owned by the plan's
// owner or an administrator, size-bounded), copied into the
// administrator-owned folder through a temporary name, swapped into place and
// read back. The engine's copy is put in place only when its signature checks
// (verifyEngineCopy) on the copy itself, which only an administrator can
// change: the source the plan names is in the developer's home, where the
// agent can replace it. An item already holding the same bytes is left alone,
// the engine once its signature checks.
func installAdminEngine(source string, ap activation.AdminPlan) (status, detail string, err error) {
	return installAdminEngineChecked(source, ap, verifyEngineCandidate)
}

func installAdminEngineChecked(source string, ap activation.AdminPlan, verifyCandidate func(string) error) (status, detail string, err error) {
	dest := devconfig.AdminEnginePath()
	if dest == "" {
		return "", "", errors.New("this system has no administrator-owned engine location")
	}
	if err := activation.ValidateEngineName(source); err != nil {
		return "", "", err
	}
	if err := ensureAdminEngineDir(filepath.Dir(dest)); err != nil {
		return "", "", err
	}
	// Serialize first setup with other installers and protection updates.
	if lms.JevScorerSHA256 != "" {
		var unlock func()
		var lockErr error
		if runtime.GOOS == "darwin" {
			unlock, lockErr = lockMacDesktopEngine(filepath.Dir(filepath.Dir(dest)))
		} else {
			unlock, lockErr = lockDesktopEngineFile(filepath.Join(filepath.Dir(dest), desktopUpdateLockName))
		}
		if lockErr != nil {
			return "", "", lockErr
		}
		defer unlock()
	}
	srcCheck := func(f *os.File, fi os.FileInfo) error { return checkEngineSource(f, fi, ap) }
	var placed []string
	budget := int64(maxEngineBytes)
	items := engineItems(source)
	if lms.JevScorerSHA256 != "" && !hasJevBundle(items) {
		return "", "", errors.New("the engine package is missing its Jev-Style bundle")
	}
	for _, it := range items {
		want, err := checkedEngineSourceDigest(it, srcCheck)
		if err != nil {
			return "", "", err
		}
		if got, err := installedEngineDigest(it.dst); err == nil && got == want {
			// The engine already in place is held to what a fresh copy is: one an
			// earlier, unchecked install put there is not kept on its bytes.
			if it.dst == dest {
				if err := verifyCandidate(dest); err != nil {
					return "", "", err
				}
			} else if filepath.Base(it.dst) == lms.JevBundleDir {
				// Matching trees can both lack a newly pinned scorer.
				if err := lms.VerifyStagedJevBundle(it.dst); err != nil {
					return "", "", err
				}
			}
			continue
		}
		if it.dst == dest {
			if err := requireRelayDetached(); err != nil {
				return "", "", err
			}
		}
		note, err := copyEngineItem(it, it.dst == dest, ap, srcCheck, &budget, verifyCandidate)
		if err != nil {
			return "", "", err
		}
		placed = append(placed, it.dst+note)
	}
	if err := checkAdminEngine(); err != nil {
		return "", "", err
	}
	if len(placed) == 0 {
		return "skipped", dest + " already holds this engine", nil
	}
	return "applied", strings.Join(placed, ", "), nil
}

func checkedEngineSourceDigest(it engineItem, check func(*os.File, os.FileInfo) error) (string, error) {
	fi, err := os.Lstat(it.src)
	if err != nil {
		return "", err
	}
	name := filepath.Base(it.dst)
	if fi.IsDir() != (name == approvalAppBundle || name == lms.JevBundleDir) {
		return "", fmt.Errorf("%s is not the kind of file OpenBox installs there", it.src)
	}
	return engineTreeDigest(it.src, check)
}

// copyEngineItem copies one item to a temporary name beside its destination,
// swaps it in and verifies that the bytes read back are the bytes copied.
func copyEngineItem(it engineItem, isEngine bool, ap activation.AdminPlan,
	srcCheck func(*os.File, os.FileInfo) error, budget *int64, verifyCandidate func(string) error) (string, error) {
	tmp, copied, note, err := stageEngineItem(it, isEngine, ap, srcCheck, budget, verifyCandidate)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	if err := swapInto(tmp, it.dst); err != nil {
		return "", err
	}
	return note, verifyEngineItemReadback(it.dst, copied)
}

// stageEngineItem checks the candidate signature and applies the version floor
// before the caller can publish the engine. The caller owns tmp on success.
func stageEngineItem(it engineItem, isEngine bool, ap activation.AdminPlan,
	srcCheck func(*os.File, os.FileInfo) error, budget *int64, verifyCandidate func(string) error) (tmp, copied, note string, err error) {
	tmp, err = tempNameBeside(it.dst)
	if err != nil {
		return "", "", "", err
	}
	if filepath.Base(it.dst) == approvalAppBundle {
		tmp += ".app"
	}
	isJev := filepath.Base(it.dst) == lms.JevBundleDir
	// The confirmation helper is a program too. A source without the
	// executable bit would leave one that cannot run, and the digest of a
	// single file does not show it.
	isProgram := isEngine || filepath.Base(it.dst) == confirm.Binary
	copied, err = copyEngineTree(it.src, tmp, isProgram, srcCheck, engineItemCopyBudget(it.dst, budget))
	if err == nil && isJev {
		err = stageJevWeight(it.dst, tmp, ap)
		if err == nil {
			err = lms.VerifyStagedJevBundle(tmp)
		}
	}
	if err == nil && isEngine {
		err = verifyCandidate(tmp)
	}
	if err == nil && isEngine {
		note, err = admitEngineVersion(tmp, it.dst, ap)
	}
	if err != nil {
		_ = os.RemoveAll(tmp)
		return "", "", "", err
	}
	return tmp, copied, note, nil
}

func verifyEngineItemReadback(dest, copied string) error {
	return verifyItemDigest(dest, copied, installedEngineDigest)
}

func verifyItemDigest(dest, copied string, digest func(string) (string, error)) error {
	back, err := digest(dest)
	if err != nil {
		return fmt.Errorf("reading back %s: %w", dest, err)
	}
	if back != copied {
		return fmt.Errorf("%s does not read back as copied", dest)
	}
	return nil
}

// An install never puts an older engine in place of a newer one: an older
// release, validly signed, may carry a hole a later one closed, and the
// governed agent can name any engine it likes as the plan's source. Each
// engine's version is what the engine itself reports (`version --json`), run
// from the administrator-owned folder after its signature checked, as the
// plan's owner where this process can drop to it (Unix), so no plan field and
// no file the developer can write decides it.
//
// Versions are semantic versions (a leading "v" dropped). Two release builds
// (build_channel "release") are ordered by full precedence, a pre-release
// below its release. When either is a development build, only the release
// cores (major.minor.patch) are compared: a source build's suffix (git
// describe's "-N-gHASH", "-dirty", the default "-dev") does not order, so two
// development builds of the same core never block each other, and one of a
// lower core counts as older. A new engine whose version cannot be read or is
// no semantic version (a bare commit hash) counts as older. An installed
// engine whose version cannot be read never blocks: one that fails its
// signature check, cannot run here, exits without a version document, or
// reports no semantic version is replaced, so a broken install can always be
// repaired. One that is stopped or times out while reporting fails the
// install, to be retried: the developer's account can stop a process that
// runs as it.
//
// An administrator allows one downgrade by writing the exact version to
// devconfig.AdminEngineDowngradeFlagPath; the install that uses it removes it.

// engineVersionTimeout bounds one engine's `version --json` run.
const engineVersionTimeout = 30 * time.Second

// maxEngineVersionLen bounds the version string an engine may report.
const maxEngineVersionLen = 128

// errEngineVersionUnknown is an engine that ran, or could not run here, and
// reported no version.
var errEngineVersionUnknown = errors.New("the engine reported no version")

// engineVersion is what an engine reports of itself.
type engineVersion struct {
	raw     string
	release bool
	sem     *semver.Version // nil when raw is no semantic version
}

// parseEngineVersion reads `openbox version --json`; false when it is not one.
func parseEngineVersion(out []byte) (engineVersion, bool) {
	var doc struct {
		Schema  int    `json:"schema_version"`
		Version string `json:"version"`
		Channel string `json:"build_channel"`
	}
	if json.Unmarshal(out, &doc) != nil || doc.Schema != 1 {
		return engineVersion{}, false
	}
	return engineVersionOf(doc.Version, doc.Channel)
}

func engineVersionOf(version, channel string) (engineVersion, bool) {
	raw := strings.TrimSpace(version)
	if raw == "" || len(raw) > maxEngineVersionLen || strings.IndexFunc(raw, func(r rune) bool { return r <= ' ' || r > '~' }) >= 0 {
		return engineVersion{}, false
	}
	v := engineVersion{raw: raw, release: channel == devconfig.ReleaseChannel}
	if s, err := semver.StrictNewVersion(strings.TrimPrefix(raw, "v")); err == nil {
		v.sem = s
	}
	return v, true
}

// olderThan reports whether v counts as older than installed.
func (v engineVersion) olderThan(installed engineVersion) bool {
	switch {
	case installed.sem == nil:
		return false
	case v.sem == nil:
		return true
	case v.release && installed.release:
		return v.sem.LessThan(installed.sem)
	}
	core := func(s *semver.Version) *semver.Version { return semver.New(s.Major(), s.Minor(), s.Patch(), "", "") }
	return core(v.sem).LessThan(core(installed.sem))
}

// admitEngineVersion refuses to put the engine copy at tmp in place of an
// installed engine at dest that is newer, unless the administrator's
// downgrade flag names tmp's version; the flag is then removed. note says
// when it was used.
func admitEngineVersion(tmp, dest string, ap activation.AdminPlan) (note string, err error) {
	if _, err := os.Lstat(dest); errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	// An installed engine that does not pass the check a fresh copy must pass
	// is not run, and is replaced.
	if verifyEngineCopy(dest) != nil {
		return "", nil
	}
	installed, err := readEngineVersion(dest, ap)
	if errors.Is(err, errEngineVersionUnknown) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading the version of the installed engine: %w", err)
	}
	next, err := readEngineVersion(tmp, ap)
	if err != nil && !errors.Is(err, errEngineVersionUnknown) {
		return "", fmt.Errorf("reading the version of the engine to install: %w", err)
	}
	if err == nil && !next.olderThan(installed) {
		return "", nil
	}
	flag := devconfig.AdminEngineDowngradeFlagPath()
	nextName := "an engine that reports no version"
	if err == nil {
		nextName = "version " + next.raw
		allowed, ok, ferr := readManagedFile(flag)
		if ferr != nil {
			return "", fmt.Errorf("the engine downgrade flag: %w", ferr)
		}
		if ok && strings.TrimSpace(string(allowed)) == next.raw {
			if err := os.Remove(flag); err != nil {
				return "", fmt.Errorf("removing the engine downgrade flag %s: %w", flag, err)
			}
			return fmt.Sprintf(" (downgraded from %s to %s, allowed by %s, now removed)", installed.raw, next.raw, flag), nil
		}
	}
	return "", fmt.Errorf("refusing to replace the installed engine, version %s, with %s, which is older: "+
		"an older engine may have a hole a newer one closed. To allow this one downgrade, have an administrator "+
		"write the exact version to %s (see Development builds in docs/getting-started.md)",
		installed.raw, nextName, flag)
}

// readEngineVersion runs the engine at path with `version --json`, as the
// plan's owner where this process can drop to it, in an empty environment
// with a scratch folder beside the engine for anything it writes, and reads
// what it reports. errEngineVersionUnknown is an engine that could not run
// here or exited without a version document; any other error, one that was
// stopped or timed out.
func readEngineVersion(path string, ap activation.AdminPlan) (engineVersion, error) {
	scratch, err := tempNameBeside(path)
	if err != nil {
		return engineVersion{}, err
	}
	if err := os.Mkdir(scratch, 0o755); err != nil {
		return engineVersion{}, err
	}
	defer os.RemoveAll(scratch)
	return probeEngineVersion(path, ap, scratch)
}

func probeEngineVersion(path string, ap activation.AdminPlan, scratch string) (engineVersion, error) {
	ctx, cancel := context.WithTimeout(context.Background(), engineVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version", "--json")
	cmd.Dir = scratch
	cmd.Env = engineProbeEnv(scratch)
	cmd.WaitDelay = time.Second
	var out versionProbeOutput
	cmd.Stdout, cmd.Stderr = &out, io.Discard
	if err := runAsPlanOwner(cmd, ap); err != nil {
		return engineVersion{}, err
	}
	runErr := cmd.Run()
	switch {
	case ctx.Err() != nil:
		return engineVersion{}, fmt.Errorf("%s did not report its version within %s", path, engineVersionTimeout)
	case cmd.ProcessState == nil:
		if badExecutable(runErr) {
			return engineVersion{}, errEngineVersionUnknown
		}
		return engineVersion{}, fmt.Errorf("running %s: %w", path, runErr)
	case !cmd.ProcessState.Exited():
		return engineVersion{}, fmt.Errorf("%s was stopped (%s) before it reported its version", path, cmd.ProcessState)
	}
	v, ok := parseEngineVersion(out.Bytes())
	if !ok {
		return engineVersion{}, errEngineVersionUnknown
	}
	return v, nil
}

// engineProbeBaseEnv is what every system's engine version run is given:
// its home, temporary folder and trace in scratch, nothing of this process's
// environment. engineProbeEnv adds what the system itself needs.
func engineProbeBaseEnv(scratch string) []string {
	return []string{"HOME=" + scratch, "TMPDIR=" + scratch, trace.EnvDir + "=" + filepath.Join(scratch, "trace")}
}

const desktopApprovalRecoveryDirName = ".desktop-approval-recovery"
const choiceRecoveryDirName = ".desktop-rule-choices"

func macDesktopEngineRemovalNames(dest string) []string {
	// Keep confirmation available until the other files are gone.
	return []string{desktopApprovalRecoveryDirName, choiceRecoveryDirName, filepath.Base(dest), lms.JevBundleDir, approvalAppBundle, desktopUpdateLockName, confirm.Binary}
}

func adminEngineRemovalPending(dest string) bool {
	if _, err := os.Lstat(dest); err == nil {
		return true
	}
	if runtime.GOOS == "darwin" {
		if checkServiceInstalled() {
			return true
		}
		dir := filepath.Dir(dest)
		for _, name := range macDesktopEngineRemovalNames(dest) {
			if _, err := os.Lstat(filepath.Join(dir, name)); err == nil {
				return true
			}
		}
	}
	return false
}

func lockMacDesktopEngineRemoval(removeEngine bool) (func(), error) {
	dest := devconfig.AdminEnginePath()
	dir := filepath.Dir(dest)
	unlock, err := lockMacDesktopEngine(filepath.Dir(dir))
	if err != nil || !removeEngine {
		return unlock, err
	}
	unlockLegacy, err := prepareMacDesktopEngineRemoval(dest, dir)
	if err != nil {
		unlock()
		return nil, err
	}
	return func() { unlockLegacy(); unlock() }, nil
}

func prepareMacDesktopEngineRemoval(dest, dir string) (func(), error) {
	err := checkAdminEngineDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := macDesktopEngineRemovalNames(dest)
	for _, entry := range entries {
		if !slices.Contains(names, entry.Name()) {
			return nil, fmt.Errorf("cannot remove the OpenBox engine folder while it contains %s", filepath.Join(dir, entry.Name()))
		}
		if entry.Name() == desktopApprovalRecoveryDirName || entry.Name() == choiceRecoveryDirName {
			if err := checkAdminEngineDir(filepath.Join(dir, entry.Name())); err != nil {
				return nil, err
			}
		}
	}
	return lockLegacyMacDesktopEngine(dir, true)
}

// removeAdminEngine is remove_engine's elevated half: the engine and its
// helpers go, then their folder when nothing else is in it. A file Windows
// still runs is moved aside and removed at the next restart.
func removeAdminEngine() (status, detail string, err error) {
	dest := devconfig.AdminEnginePath()
	if dest == "" {
		return "skipped", "this system has no administrator-owned engine location", nil
	}
	// The service runs the engine, so it goes first.
	if err := removeCheckService(); err != nil {
		return "", "", fmt.Errorf("removing the update service: %w", err)
	}
	dir := filepath.Dir(dest)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return "skipped", "no administrator-owned engine", nil
	}
	if err := checkAdminEngineDir(dir); err != nil {
		return "", "", err
	}
	if err := requireRelayDetached(); err != nil {
		return "", "", err
	}
	var removed []string
	names := append([]string{filepath.Base(dest), lms.JevBundleDir}, engineHelperNames...)
	if runtime.GOOS == "darwin" {
		names = macDesktopEngineRemovalNames(dest)
	}
	for _, name := range names {
		path := filepath.Join(dir, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		remove := removeOrSetAside
		switch name {
		case desktopApprovalRecoveryDirName, choiceRecoveryDirName:
			// A partial rollback copy may have no state file. Remove it in
			// place so a failed deletion can be retried at the same path.
			remove = os.RemoveAll
		case desktopUpdateLockName:
			// The plan validated and locked the legacy file. Unlink it
			// without recursing into anything at this path.
			remove = os.Remove
		}
		if err := remove(path); err != nil {
			return "", "", err
		}
		removed = append(removed, path)
	}
	if err := os.Remove(dir); err != nil && runtime.GOOS == "darwin" && !errors.Is(err, os.ErrNotExist) {
		return "", "", fmt.Errorf("removing the OpenBox engine folder: %w", err)
	}
	if len(removed) == 0 {
		return "skipped", "no administrator-owned engine", nil
	}
	return "applied", strings.Join(removed, ", "), nil
}

// engineOpConfirmed is the developer's read-back of an engine operation.
func engineOpConfirmed(op activation.AdminOp) (bool, string) {
	dest := devconfig.AdminEnginePath()
	if op.Kind == activation.AdminOpRemoveEngine {
		if runtime.GOOS == "darwin" {
			dest = filepath.Dir(dest)
		}
		if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
			return false, dest + " is still there"
		}
		if checkServiceInstalled() {
			return false, devconfig.AdminCheckServicePath() + " is still there"
		}
		return true, dest
	}
	if err := checkAdminEngine(); err != nil {
		return false, err.Error()
	}
	if !adminEngineCurrent(op.Args["source"]) {
		return false, dest + " does not hold " + op.Args["source"]
	}
	return true, dest
}

// removeOrSetAside removes path; what cannot go now (a running engine on
// Windows) is renamed aside and removed later.
func removeOrSetAside(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	aside, err := tempNameBeside(path)
	if err != nil {
		return err
	}
	if err := os.Rename(path, aside); err != nil {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	if err := os.RemoveAll(aside); err != nil {
		return removeLater(aside)
	}
	return nil
}

// swapInto puts tmp at dest. Where a rename cannot replace dest (a folder, or
// an engine Windows is running), dest is moved aside first and put back if
// the swap fails.
func swapInto(tmp, dest string) error {
	if err := os.Rename(tmp, dest); err == nil {
		return nil
	}
	aside, err := tempNameBeside(dest)
	if err != nil {
		return err
	}
	if err := os.Rename(dest, aside); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("replacing %s: %w", dest, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Rename(aside, dest)
		return fmt.Errorf("replacing %s: %w", dest, err)
	}
	if err := os.RemoveAll(aside); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = removeLater(aside)
	}
	return nil
}

// tempNameBeside is an unused name in path's folder.
func tempNameBeside(path string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+"."+hex.EncodeToString(b[:])+".tmp"), nil
}

// engineTreeDigest is a digest of a file's bytes, or of a folder's names,
// file bytes and executable bits, every file passed to check first. A link,
// or anything that is neither a regular file nor a folder, is refused.
func engineTreeDigest(root string, check func(*os.File, os.FileInfo) error) (string, error) {
	return checkedTreeDigest(root, check, lms.JevWeight{})
}

func checkedTreeDigest(root string, check func(*os.File, os.FileInfo) error, weight lms.JevWeight) (string, error) {
	h := sha256.New()
	err := walkEngineTree(root, check, func(rel string, isDir, exec bool, r io.Reader) error {
		if isDir {
			return digestEntry(h, rel, true, false, nil)
		}
		sum, err := fileSum(r)
		if err != nil {
			return err
		}
		if rel == weight.Name {
			if hex.EncodeToString(sum) != weight.SHA256 {
				return errors.New("installed Jev model checksum mismatch")
			}
			return nil
		}
		return digestEntry(h, rel, false, exec, sum)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// copyEngineTree copies root to tmp (which must not exist), returning the
// digest engineTreeDigest gives the bytes copied. A single program is 0755;
// inside a folder a file keeps whether it runs (0755) or not (0644).
func copyEngineTree(root, tmp string, isProgram bool, check func(*os.File, os.FileInfo) error, budget *int64) (string, error) {
	h := sha256.New()
	limit := *budget
	err := walkEngineTree(root, check, func(rel string, isDir, exec bool, r io.Reader) error {
		dst := tmp
		if rel != "." {
			dst = filepath.Join(tmp, filepath.FromSlash(rel))
		}
		if isDir {
			if *budget -= engineFolderCost; *budget < 0 {
				return fmt.Errorf("%s exceeds its remaining copy budget of %d bytes", root, limit)
			}
			if err := os.Mkdir(dst, 0o755); err != nil {
				return err
			}
			if err := os.Chmod(dst, 0o755); err != nil {
				return err
			}
			return digestEntry(h, rel, true, false, nil)
		}
		mode := os.FileMode(0o644)
		if exec || isProgram {
			mode = 0o755
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		fh := sha256.New()
		n, err := io.Copy(io.MultiWriter(f, fh), io.LimitReader(r, *budget+1))
		if err == nil && n > *budget {
			err = fmt.Errorf("%s exceeds its remaining copy budget of %d bytes", root, limit)
		}
		*budget -= n
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Chmod(dst, mode)
		}
		if err != nil {
			return err
		}
		return digestEntry(h, rel, false, exec, fh.Sum(nil))
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// digestEntry adds one entry to a tree digest: a folder by name, a file by
// name and the SHA-256 of its bytes. Only a file inside a folder carries its
// executable bit: the engine itself is always made 0755.
func digestEntry(h io.Writer, rel string, isDir, exec bool, sum []byte) error {
	if isDir {
		_, err := fmt.Fprintf(h, "d %s\x00", rel)
		return err
	}
	x := "-"
	if exec && rel != "." {
		x = "x"
	}
	_, err := fmt.Fprintf(h, "f %s %s %x\x00", rel, x, sum)
	return err
}

// fileSum is the SHA-256 of what r reads.
func fileSum(r io.Reader) ([]byte, error) {
	fh := sha256.New()
	if _, err := io.Copy(fh, r); err != nil {
		return nil, err
	}
	return fh.Sum(nil), nil
}

// walkEngineTree visits root (a file, or a folder and everything in it, in
// name order) with each entry's slash path relative to root ("." for root).
// Every file is opened without following a link and passed to check before
// it is read. A name no signature covers is skipped, in a copy and in a
// comparison alike.
func walkEngineTree(root string, check func(*os.File, os.FileInfo) error,
	visit func(rel string, isDir, exec bool, r io.Reader) error) error {
	var walk func(path, rel string) error
	walk = func(path, rel string) error {
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		switch {
		case fi.Mode()&os.ModeSymlink != 0 || isLinkLike(path):
			return fmt.Errorf("%s is a link; refusing to copy through it", path)
		case fi.IsDir():
			if err := visit(rel, true, false, nil); err != nil {
				return err
			}
			entries, err := os.ReadDir(path)
			if err != nil {
				return err
			}
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				if !unsealedName(e.Name()) {
					names = append(names, e.Name())
				}
			}
			sort.Strings(names)
			for _, name := range names {
				child := name
				if rel != "." {
					child = rel + "/" + name
				}
				if err := walk(filepath.Join(path, name), child); err != nil {
					return err
				}
			}
			return nil
		case !fi.Mode().IsRegular():
			return fmt.Errorf("%s is not a regular file", path)
		}
		f, ofi, err := openEngineFile(path)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := check(f, ofi); err != nil {
			return err
		}
		limit := int64(maxEngineBytes)
		if rel == lms.JevLargeFile {
			// The per-tree copy budget and staged model digest still apply.
			limit = 1300 << 20
		}
		if ofi.Size() > limit {
			return fmt.Errorf("%s is larger than %d bytes", path, limit)
		}
		return visit(rel, false, ofi.Mode().Perm()&0o111 != 0, io.LimitReader(f, limit+1))
	}
	return walk(root, ".")
}
