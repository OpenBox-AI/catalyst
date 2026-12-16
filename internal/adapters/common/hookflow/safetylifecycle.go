package hookflow

import (
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/session"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// sessionRootsDir holds one file per hook session naming its project root:
// the transport lane files the MCP tool definitions it sees under it, so a
// trust given in one repository never covers another.
const sessionRootsDir = "session-roots"

// sessionStateMaxAge is how long the counters of a session that never sent
// SessionEnd are kept.
const sessionStateMaxAge = 7 * 24 * time.Hour

// safetyDirIfEnabled is the safety directory when the safety check is on.
func safetyDirIfEnabled() (string, bool) {
	home, err := devconfig.Home()
	if err != nil {
		return "", false
	}
	dir := store.Dir(home)
	on, _ := settings.Enabled(dir)
	return dir, on
}

// writeSessionRoot records a session's project root, rewriting the file only
// when it differs.
func writeSessionRoot(dir, sessionRef, projectRoot string) error {
	if !store.ValidSessionRef(sessionRef) || projectRoot == "" || strings.ContainsAny(projectRoot, "\n\r") {
		return nil
	}
	path := filepath.Join(dir, sessionRootsDir, sessionRef)
	if b, err := os.ReadFile(path); err == nil && string(b) == projectRoot {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicWriteFile(path, []byte(projectRoot), 0o600)
}

// SafetySessionStart records the session's project root for the transport
// lane and drops the privacy records of sessions that ended without SessionEnd.
func SafetySessionStart(logger *log.Logger, sessionRef, projectRoot string) {
	dir, on := safetyDirIfEnabled()
	if !on {
		return
	}
	if err := writeSessionRoot(dir, sessionRef, projectRoot); err != nil {
		logger.Printf("safety: session root: %v", err)
	}
	if err := session.GC(dir, sessionStateMaxAge, time.Now()); err != nil {
		logger.Printf("safety: session privacy records: %v", err)
	}
	gcSessionRoots(logger, dir, time.Now())
}

// gcSessionRoots removes project-root files older than the privacy records' age.
func gcSessionRoots(logger *log.Logger, dir string, now time.Time) {
	root := filepath.Join(dir, sessionRootsDir)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil || e.IsDir() || now.Sub(info.ModTime()) <= sessionStateMaxAge {
			continue
		}
		if err := os.Remove(filepath.Join(root, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			logger.Printf("safety: session root: %v", err)
		}
	}
}
