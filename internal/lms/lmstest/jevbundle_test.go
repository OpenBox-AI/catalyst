package lmstest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestInstalledJevBundleUnsetChangesNothing(t *testing.T) {
	t.Setenv(JevBundleEnv, "")
	root := t.TempDir()
	t.Cleanup(devconfig.SetManagedRootForTest(root))
	if InstalledJevBundle(t, root) {
		t.Fatal("an unset bundle variable selected the installed model")
	}
	bundle := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), lms.JevBundleDir)
	if _, err := os.Stat(bundle); !os.IsNotExist(err) {
		t.Fatalf("an unset bundle variable staged files: %v", err)
	}
}

func TestInstalledJevBundleStagesInsideManagedRoot(t *testing.T) {
	assets := t.TempDir()
	files := map[string]string{"openbox-jev": "#!/bin/sh\n", "model.gguf": "weights"}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(assets, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(assets, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(JevBundleEnv, assets)
	root := t.TempDir()
	t.Cleanup(devconfig.SetManagedRootForTest(root))

	if !InstalledJevBundle(t, root) {
		t.Fatal("a set bundle variable did not select the installed model")
	}
	bundle := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), lms.JevBundleDir)
	if !strings.HasPrefix(bundle, root+string(filepath.Separator)) {
		t.Fatalf("staged bundle %s is outside the managed root %s", bundle, root)
	}
	for name, body := range files {
		got, err := os.ReadFile(filepath.Join(bundle, name))
		if err != nil || string(got) != body {
			t.Fatalf("staged %s = %q, %v", name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(bundle, "nested")); !os.IsNotExist(err) {
		t.Fatalf("a directory was staged: %v", err)
	}
	if err := devconfig.CheckAdminOwned(filepath.Join(bundle, "openbox-jev")); err != nil {
		t.Fatalf("the staged scorer is not accepted as administrator-owned: %v", err)
	}
}

func TestInstalledJevBundleRefusesOutsideManagedRoot(t *testing.T) {
	assets := t.TempDir()
	if err := os.WriteFile(filepath.Join(assets, "openbox-jev"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(JevBundleEnv, assets)
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))

	other := t.TempDir()
	fatal := runFatal(func(tb testing.TB) { InstalledJevBundle(tb, other) })
	if !strings.Contains(fatal, "is not inside the test's managed root") {
		t.Fatalf("staging outside the managed root was not refused: %q", fatal)
	}
	entries, err := os.ReadDir(other)
	if err != nil || len(entries) != 0 {
		t.Fatalf("files were written outside the managed root: %v, %v", entries, err)
	}
}

func TestInstalledJevBundleRequiresFiles(t *testing.T) {
	t.Setenv(JevBundleEnv, t.TempDir())
	root := t.TempDir()
	t.Cleanup(devconfig.SetManagedRootForTest(root))
	fatal := runFatal(func(tb testing.TB) { InstalledJevBundle(tb, root) })
	if !strings.Contains(fatal, "holds no scorer or model files") {
		t.Fatalf("an empty bundle was accepted: %q", fatal)
	}
}

// fatalTB records the first fatal message. Only the methods the seam calls
// are implemented; the embedded nil interface makes any other call panic.
type fatalTB struct {
	testing.TB
	msg      string
	cleanups []func()
}

func (f *fatalTB) Helper()           {}
func (f *fatalTB) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }
func (f *fatalTB) Fatal(args ...any) {
	f.msg = fmt.Sprint(args...)
	runtime.Goexit()
}
func (f *fatalTB) Fatalf(format string, args ...any) {
	f.msg = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// runFatal runs fn on its own goroutine, as testing does, so a fatal call
// ends only that goroutine.
func runFatal(fn func(testing.TB)) string {
	tb := &fatalTB{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(tb)
	}()
	<-done
	for i := len(tb.cleanups) - 1; i >= 0; i-- {
		tb.cleanups[i]()
	}
	return tb.msg
}
