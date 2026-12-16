package lmstest

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// JevBundleEnv names the directory that holds an installed native Jev scorer
// and its model. Tests that score with the real model run only when it is set.
const JevBundleEnv = "OPENBOX_TEST_JEV_BUNDLE"

// InstalledJevBundle places the native scorer and model from JevBundleEnv
// beside the managed engine path of this test, so lms.ResolveActionJudge
// selects the real model wherever the inference settings name no scorer
// endpoint. It reports false and changes nothing when JevBundleEnv is unset.
//
// managedRoot must be the directory the test passed to
// devconfig.SetManagedRootForTest. The bundle is never written outside it,
// and the administrator-owner check accepts the staged copy for the rest of
// the test.
func InstalledJevBundle(t testing.TB, managedRoot string) bool {
	t.Helper()
	assets := os.Getenv(JevBundleEnv)
	if assets == "" {
		return false
	}
	engine := devconfig.AdminEnginePath()
	root := filepath.Clean(managedRoot)
	if managedRoot == "" || !strings.HasPrefix(engine, root+string(filepath.Separator)) {
		t.Fatalf("the managed engine path %q is not inside the test's managed root %q", engine, managedRoot)
	}
	entries, err := os.ReadDir(assets)
	if err != nil {
		t.Fatalf("read %s: %v", JevBundleEnv, err)
	}
	bundle := filepath.Join(filepath.Dir(engine), lms.JevBundleDir)
	if err := os.MkdirAll(bundle, 0o700); err != nil {
		t.Fatal(err)
	}
	staged := 0
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		if err := stageFile(filepath.Join(assets, entry.Name()), filepath.Join(bundle, entry.Name())); err != nil {
			t.Fatalf("stage %s: %v", entry.Name(), err)
		}
		staged++
	}
	if staged == 0 {
		t.Fatalf("%s holds no scorer or model files", JevBundleEnv)
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	return true
}

// stageFile links the installed file, which costs no copy of the model, and
// copies it when a link is refused (another volume, or a protected source).
func stageFile(src, dst string) error {
	if os.Link(src, dst) == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm()|0o200)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		return errors.Join(err, out.Close())
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, info.Mode().Perm())
}
