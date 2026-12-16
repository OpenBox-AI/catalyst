package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
	safetystore "github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

type backupSaveRequest struct {
	output, destination string
}

func validDesktopTransferPath(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return false
	}
	return runtime.GOOS != "windows" || !strings.Contains(strings.TrimPrefix(path, filepath.VolumeName(path)), ":")
}

func (a *app) checkBackupSavePaths(home, desktop string, r backupSaveRequest) string {
	parent, err := filepath.EvalSymlinks(filepath.Dir(r.destination))
	if err != nil {
		return "transfer_failed"
	}
	dest := filepath.Join(parent, filepath.Base(r.destination))
	for _, root := range []string{
		home, desktop, devconfig.ConfigDir(), resolveTraceDir(a.getenv), safetystore.LaneDir(a.getenv, home),
		os.Getenv(devconfig.EnvSpoolRoot), os.Getenv(devconfig.EnvSpoolDir),
	} {
		if root != "" && isProtectedExportParent(parent, root) {
			return "protected_destination"
		}
	}
	fi, err := os.Lstat(dest)
	if err == nil {
		if !fi.Mode().IsRegular() || exportFileLinked(dest, fi) {
			return "protected_destination"
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "transfer_failed"
	}
	config := os.Getenv(devconfig.EnvConfigPath)
	if config != "" && isProtectedExportFile(dest, config, fi) {
		return "protected_destination"
	}

	stage := filepath.Dir(r.output)
	if err := datatransfer.CheckPrivateDir(stage); err != nil {
		return "invalid_request"
	}
	actualStage, err := filepath.EvalSymlinks(stage)
	if err != nil || filepath.Dir(actualStage) != parent {
		return "invalid_request"
	}
	if _, err := os.Lstat(r.output); !errors.Is(err, os.ErrNotExist) {
		return "invalid_request"
	}
	return ""
}

func isProtectedExportParent(parent, root string) bool {
	root, err := filepath.Abs(root)
	if err != nil {
		return true
	}
	if within(parent, root) || within(parent, canonicalDir(root)) {
		return true
	}
	rootInfo, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	// Directory identity catches aliases on case-insensitive volumes.
	for p := parent; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil || os.SameFile(rootInfo, info) {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

func isProtectedExportFile(dest, protected string, destInfo os.FileInfo) bool {
	protected, err := filepath.Abs(protected)
	if err != nil {
		return true
	}
	if dest == protected || dest == canonicalDir(protected) {
		return true
	}
	info, err := os.Stat(protected)
	return err == nil && destInfo != nil && os.SameFile(info, destInfo)
}
