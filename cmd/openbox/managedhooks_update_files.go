package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func desktopEngineUpdateMarker() string {
	return filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), ".desktop-update-pending")
}

const desktopUpdateLockName = ".desktop-update.lock"

func lockDesktopEngineUpdate() (func(), error) {
	dir := filepath.Dir(devconfig.AdminEnginePath())
	if runtime.GOOS == "darwin" {
		unlock, err := lockMacDesktopEngine(filepath.Dir(dir))
		if err != nil {
			return nil, err
		}
		// Uninstall may have removed the hooks since the caller's preflight.
		// Recheck under its lock before creating the protected engine folder.
		used, err := managedEngineInUse()
		if err != nil || !used {
			unlock()
			return nil, errors.Join(errors.New("could not verify OpenBox managed hook targets to update"), err)
		}
		if err := prepareDesktopEngineDir(dir); err != nil {
			unlock()
			return nil, err
		}
		unlockLegacy, err := lockLegacyMacDesktopEngine(dir, false)
		if err != nil {
			unlock()
			return nil, err
		}
		return func() { unlockLegacy(); unlock() }, nil
	}
	if err := prepareDesktopEngineDir(dir); err != nil {
		return nil, err
	}
	return lockDesktopEngineFile(filepath.Join(dir, desktopUpdateLockName))
}

func prepareDesktopEngineDir(dir string) error {
	err := checkAdminEngineDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return ensureAdminEngineDir(dir)
	}
	return err
}

// The macOS lock survives removal of bin. Keep it at a stable path so updates
// and elevated removal always contend on the same file.
func lockMacDesktopEngine(parent string) (func(), error) {
	if err := prepareDesktopEngineDir(parent); err != nil {
		return nil, err
	}
	return lockDesktopEngineFile(filepath.Join(parent, desktopUpdateLockName))
}

func lockDesktopEngineFile(lockPath string) (func(), error) {
	if _, _, err := readManagedFile(lockPath); err != nil {
		return nil, err
	}
	return tryDesktopEngineLock(lockPath)
}

// Older packages may still lock bin. Uninstall takes that lock even when it
// has to create it, so those packages cannot acquire it during removal.
func lockLegacyMacDesktopEngine(dir string, create bool) (func(), error) {
	path := filepath.Join(dir, desktopUpdateLockName)
	raw, exists, err := readManagedFile(path)
	if err != nil {
		return nil, err
	}
	if !exists && !create {
		return func() {}, nil
	}
	if len(raw) != 0 {
		return nil, fmt.Errorf("the legacy Desktop protection update lock %s is not empty", path)
	}
	return tryDesktopEngineLock(path)
}

func tryDesktopEngineLock(lockPath string) (func(), error) {
	lock := flock.New(lockPath, flock.SetPermissions(0o600))
	ok, err := lock.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("another Desktop protection update is running")
	}
	return func() { _ = lock.Unlock() }, nil
}

type desktopEngineFile struct {
	dest, staged, previous, digest, note string
}

func completeDesktopEngineItems(items []engineItem) bool {
	if lms.JevScorerSHA256 != "" && !hasJevBundle(items) {
		return false
	}
	count := len(items)
	if hasJevBundle(items) {
		count--
	}
	return runtime.GOOS != "darwin" || count == 1+len(engineHelperNames)
}

func verifyPackagedCompanion(item engineItem) error {
	if filepath.Base(item.dst) == lms.JevBundleDir {
		return lms.VerifyJevPackage(item.src)
	}
	return verifyDesktopCompanion(item.dst, item.src)
}

func verifyDesktopCompanion(dest, candidate string) error {
	if filepath.Base(dest) == lms.JevBundleDir {
		return lms.VerifyStagedJevBundle(candidate)
	}
	return verifyPlatformDesktopCompanion(dest, candidate)
}

// stageDesktopEngineFiles validates the complete replacement before touching
// the installed engine or companions. The engine is published last.
func stageDesktopEngineFiles(source string, ap activation.AdminPlan, verify func(string) error) ([]desktopEngineFile, error) {
	if err := activation.ValidateEngineName(source); err != nil {
		return nil, err
	}
	items := engineItems(source)
	if !completeDesktopEngineItems(items) {
		return nil, errors.New("the Desktop package is missing a required protection companion")
	}
	engine := items[0]
	items = append(items[1:], engine)
	dest := devconfig.AdminEnginePath()
	srcCheck := func(f *os.File, fi os.FileInfo) error { return checkEngineSource(f, fi, ap) }
	budget := int64(maxEngineBytes)
	var staged []desktopEngineFile
	for _, item := range items {
		file, err := stageDesktopEngineFile(item, item.dst == dest, ap, srcCheck, &budget, verify)
		if err != nil {
			for _, file := range staged {
				_ = os.RemoveAll(file.staged)
			}
			return nil, err
		}
		if file.staged != "" {
			staged = append(staged, file)
		}
	}
	return staged, nil
}

func stageDesktopEngineFile(item engineItem, isEngine bool, ap activation.AdminPlan,
	srcCheck func(*os.File, os.FileInfo) error, budget *int64, verify func(string) error) (desktopEngineFile, error) {
	var file desktopEngineFile
	want, err := checkedEngineSourceDigest(item, srcCheck)
	if err != nil {
		return file, err
	}
	if got, err := installedEngineDigest(item.dst); err == nil && got == want {
		if isEngine {
			return file, verify(item.dst)
		}
		return file, verifyDesktopCompanion(item.dst, item.dst)
	}
	if filepath.Base(item.dst) == lms.JevBundleDir {
		// Updates may refresh the scorer, but only initial setup may fetch weights.
		if _, err := lms.InstalledJevWeight(item.dst); err != nil {
			return file, err
		}
	}
	tmp, digest, note, err := stageEngineItem(item, isEngine, ap, srcCheck, budget, verify)
	if err != nil {
		return file, err
	}
	if digest != want {
		_ = os.RemoveAll(tmp)
		return file, fmt.Errorf("%s changed while preparing the protection update", item.src)
	}
	if !isEngine {
		if err := verifyDesktopCompanion(item.dst, tmp); err != nil {
			_ = os.RemoveAll(tmp)
			return file, fmt.Errorf("could not verify the staged protection companion %s: %w", filepath.Base(item.dst), err)
		}
	}
	return desktopEngineFile{dest: item.dst, staged: tmp, digest: digest, note: note}, nil
}

// installDesktopEngineFiles keeps the old paths through readback and the
// atomic development-pin write. On interruption the marker leaves Desktop
// with a recovery action, which revalidates the package before writing again.
func installDesktopEngineFiles(source string, ap activation.AdminPlan, verify func(string) error, commitPin func() error) (string, string, error) {
	if err := requireRelayDetached(); err != nil {
		return "", "", err
	}
	marker := desktopEngineUpdateMarker()
	_, interrupted, err := readManagedFile(marker)
	if err != nil {
		return "", "", err
	}
	files, err := stageDesktopEngineFiles(source, ap, verify)
	if err != nil {
		return "", "", err
	}
	defer func() {
		for _, file := range files {
			_ = os.RemoveAll(file.staged)
		}
	}()
	if !interrupted {
		if err := writeManagedFile(marker, []byte("pending\n")); err != nil {
			return "", "", err
		}
	}
	var published []string
	for i := range files {
		file := &files[i]
		if err := file.publish(); err != nil {
			return "", "", rollbackDesktopEngineFiles(files[:i+1], marker, interrupted, err)
		}
		published = append(published, file.dest+file.note)
	}
	if err := checkAdminEngine(); err != nil {
		return "", "", rollbackDesktopEngineFiles(files, marker, interrupted, err)
	}
	if err := commitPin(); err != nil {
		return "", "", rollbackDesktopEngineFiles(files, marker, interrupted, err)
	}
	for _, file := range files {
		if file.previous != "" {
			_ = removeOrSetAside(file.previous)
		}
	}
	if len(published) == 0 {
		return "skipped", devconfig.AdminEnginePath() + " already holds this engine", nil
	}
	return "applied", strings.Join(published, ", "), nil
}

func (file *desktopEngineFile) publish() error {
	fi, err := os.Lstat(file.dest)
	if err == nil {
		previous, err := tempNameBeside(file.dest)
		if err != nil {
			return err
		}
		// Regular files can stay visible until the atomic replacement. A
		// directory (or a volume without hard links) needs a rename aside.
		if !fi.Mode().IsRegular() || isLinkLike(file.dest) || os.Link(file.dest, previous) != nil {
			if err := os.Rename(file.dest, previous); err != nil {
				return fmt.Errorf("preserving %s for rollback: %w", file.dest, err)
			}
		}
		file.previous = previous
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := swapInto(file.staged, file.dest); err != nil {
		return err
	}
	file.staged = ""
	return verifyEngineItemReadback(file.dest, file.digest)
}

func rollbackDesktopEngineFiles(files []desktopEngineFile, marker string, interrupted bool, failure error) error {
	var rollbackErr error
	for i := len(files) - 1; i >= 0; i-- {
		file := files[i]
		var err error
		if file.previous != "" {
			err = swapInto(file.previous, file.dest)
			if err == nil {
				// A failed replacement can leave both names on the same inode.
				_ = removeOrSetAside(file.previous)
			}
		} else if file.staged == "" {
			err = removeOrSetAside(file.dest)
		}
		if err != nil {
			rollbackErr = errors.Join(rollbackErr, err)
		}
	}
	if rollbackErr == nil && !interrupted {
		rollbackErr = os.Remove(marker)
	}
	if rollbackErr != nil {
		return errors.Join(failure, fmt.Errorf("restoring the previous protection files: %w", rollbackErr))
	}
	return failure
}

// Keep recovery visible until the whole administrator plan completes,
// including an approval-service refresh on Windows.
func finishDesktopEngineUpdate() error {
	if err := os.Remove(desktopEngineUpdateMarker()); err != nil {
		return fmt.Errorf("clearing the protection update recovery marker: %w", err)
	}
	return nil
}
