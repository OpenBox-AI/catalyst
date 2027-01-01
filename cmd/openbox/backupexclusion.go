package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/storage"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// `openbox init` keeps managed local data out of Time Machine on
// every run, in cloud and standalone mode alike.
func init() { RegisterInitHook((*app).excludeFromBackups) }

// backupExclusionSupportedFn and backupRunner are the seams to Time Machine:
// tests replace both, so no test runs tmutil.
var (
	backupExclusionSupportedFn                   = activation.BackupExclusionSupported
	backupRunner               activation.Runner = activation.ExecRunner
)

// backupTimeout bounds every tmutil call one command makes.
const backupTimeout = 20 * time.Second

// backupFolder is one folder OpenBox keeps out of backups.
type backupFolder struct {
	name   string
	path   string
	manual bool
}

// Only individual managed leaves qualify. Never exclude the storage parent or scratch root.
func backupFolders() []backupFolder {
	var out []backupFolder
	if home, err := devconfig.Home(); err == nil {
		out = append(out, backupFolder{name: "store", path: devconfig.StoreDir(home)})
		userHome, homeErr := os.UserHomeDir()
		scratch := os.Getenv(storage.EnvScratchDir)
		for _, name := range []string{"trash", "cache"} {
			path := filepath.Join(home, "storage", name)
			overlaps := filepath.IsAbs(scratch) && (pathContains(path, scratch) || pathContains(scratch, path))
			out = append(out, backupFolder{
				name: name, path: path,
				manual: overlaps || homeErr != nil || home != filepath.Join(userHome, ".openbox"),
			})
		}
	}
	if dir := trace.Dir(); dir != "" {
		out = append(out, backupFolder{name: "trace", path: filepath.Clean(dir)})
	}
	return out
}

// excludeFromBackups is init's backup step. Off macOS it does nothing: there
// is no backup tool OpenBox can configure, and doctor and the docs name the
// folders to exclude by hand. A failure is reported, never fatal: the install
// works without it.
func (a *app) excludeFromBackups() {
	if !backupExclusionSupportedFn() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), backupTimeout)
	defer cancel()
	a.row("backups", "Setup will ask Time Machine to exclude managed history, trace, scratch trash and cache folders. Scratch trash contains actual files. Existing backups may retain them after local expiration.")
	for _, f := range backupFolders() {
		if f.manual {
			a.row("backups", "%s: custom location, backup settings unchanged. Review this folder before excluding it yourself", f.path)
			continue
		}
		if err := activation.CheckStorageBackupPath(f.path); err != nil {
			a.row("backups", "NOT excluded from Time Machine: %s (%v)", f.path, err)
			continue
		}
		if f.name == "trace" && a.getenv(trace.EnvDir) != "" {
			// A folder the developer named may hold their own files, and
			// excluding it would take those out of backups too.
			a.row("backups", "%s: left in Time Machine backups, because %s chose it and it may hold your own files; "+
				"exclude it yourself if it holds only OpenBox's trace", f.path, trace.EnvDir)
			continue
		}
		if err := os.MkdirAll(f.path, 0o700); err != nil {
			a.row("backups", "NOT excluded from Time Machine: %s (%v)", f.path, err)
			continue
		}
		entry, err := activation.ExcludeFromBackups(ctx, backupRunner, a.homeDir(), f.path)
		switch {
		case err != nil:
			a.row("backups", "NOT excluded from Time Machine: %s (%v); run `openbox init` again", f.path, err)
		case entry.PriorExcluded:
			a.row("backups", "%s: excluded from Time Machine (it already was, and uninstall leaves it so)", f.path)
		default:
			a.row("backups", "%s: excluded from Time Machine", f.path)
		}
	}
}

// reportBackupExclusion is doctor's row for each folder.
func (a *app) reportBackupExclusion() {
	folders := backupFolders()
	if len(folders) == 0 {
		return
	}
	if !backupExclusionSupportedFn() {
		paths := make([]string, len(folders))
		for i, f := range folders {
			paths[i] = f.path
		}
		a.row("backups", "OpenBox excludes nothing from backups on this system; review these folders before choosing exclusions in your backup tool: %s",
			strings.Join(paths, ", "))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), backupTimeout)
	defer cancel()
	for _, f := range folders {
		if f.manual || (f.name == "trace" && a.getenv(trace.EnvDir) != "") {
			a.row("backups", "%s: custom location, review backup settings manually", f.path)
			continue
		}
		if err := activation.CheckStorageBackupPath(f.path); err != nil {
			a.rowSeverity("warn")
			a.row("backups", "%s: %v", f.path, err)
			continue
		}
		if !dirExists(f.path) {
			a.row("backups", "%s: not created yet", f.path)
			continue
		}
		excluded, err := activation.BackupExcluded(ctx, backupRunner, f.path)
		switch {
		case err != nil:
			a.rowSeverity("warn")
			a.row("backups", "%s: could not check whether Time Machine backs it up (%v)", f.path, err)
		case excluded:
			a.row("backups", "%s: excluded from Time Machine", f.path)
		default:
			a.rowSeverity("warn")
			a.row("backups", "%s: NOT excluded from Time Machine, so backups copy it; run `openbox init` again to exclude it", f.path)
		}
	}
}

// desktopIdentifier is the OpenBox app's bundle identifier (its Tauri
// configuration's identifier), the name of every folder it owns. The CLI in
// the Rune package names that app instead (rune-identity.go).
var desktopIdentifier = "ai.openbox.desktop"

// desktopProcess is the OpenBox app's executable name (mainBinaryName).
var desktopProcess = "openbox-desktop"

// desktopDataDirs are the folders the OpenBox app and its web view write,
// each named by the app's identifier: Tauri's app data folder, and the cache
// and web storage folders the system web view keeps for the app.
func desktopDataDirs(home, goos string, getenv func(string) string) []string {
	abs := func(key, fallback string) string {
		if v := getenv(key); filepath.IsAbs(v) {
			return v
		}
		return fallback
	}
	switch goos {
	case "darwin":
		lib := filepath.Join(home, "Library")
		return []string{
			filepath.Join(lib, "Application Support", desktopIdentifier),
			filepath.Join(lib, "Caches", desktopIdentifier),
			filepath.Join(lib, "WebKit", desktopIdentifier),
		}
	case "windows":
		var out []string
		for _, key := range []string{"APPDATA", "LOCALAPPDATA"} {
			if dir := abs(key, ""); dir != "" {
				out = append(out, filepath.Join(dir, desktopIdentifier))
			}
		}
		return out
	default:
		return []string{
			filepath.Join(abs("XDG_DATA_HOME", filepath.Join(home, ".local", "share")), desktopIdentifier),
			filepath.Join(abs("XDG_CACHE_HOME", filepath.Join(home, ".cache")), desktopIdentifier),
		}
	}
}

// desktopAppRunningFn reports whether the OpenBox app is open; known is false
// when that could not be determined. A seam: tests never read the real
// process table.
var desktopAppRunningFn = desktopAppRunning

func desktopAppRunning(ctx context.Context) (running, known bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if runtime.GOOS == "windows" {
		out, err := exec.CommandContext(ctx, "tasklist", "/FI", "IMAGENAME eq "+desktopProcess+".exe", "/NH").Output()
		if err != nil {
			return false, false
		}
		return strings.Contains(strings.ToLower(string(out)), strings.ToLower(desktopProcess)+".exe"), true
	}
	args := []string{"-x", desktopProcess}
	if runtime.GOOS == "darwin" {
		// BSD pgrep excludes ancestors by default. The desktop can be the
		// parent of a CLI checking whether its WebKit storage is in use.
		args = append([]string{"-a"}, args...)
	}
	out, err := exec.CommandContext(ctx, "pgrep", args...).Output()
	if err == nil {
		return len(strings.TrimSpace(string(out))) > 0, true
	}
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, true // pgrep's "no match"
	}
	return false, false
}

// describeBackupRestore is one uninstall row's text for a restored folder.
func describeBackupRestore(path string, outcome activation.BackupRestore) string {
	switch outcome {
	case activation.BackupExclusionRemoved:
		return fmt.Sprintf("%s (back in Time Machine backups, as before `openbox init`)", path)
	case activation.BackupLeftExcluded:
		return fmt.Sprintf("%s (stays excluded from Time Machine, as it was before `openbox init`)", path)
	case activation.BackupAlreadyIncluded:
		return fmt.Sprintf("%s (already back in Time Machine backups)", path)
	}
	return ""
}
