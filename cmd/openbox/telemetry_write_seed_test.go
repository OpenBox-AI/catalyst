package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Each run starts from the same closed SQLite database, ledger, session state,
// and trace journals. The digest covers file names, lengths and contents in
// lexical path order. File-system inode numbers belong to the disposable copy.
func telemetrySeedDigest(t *testing.T, root string) string {
	t.Helper()
	src := os.DirFS(root)
	digest := sha256.New()
	err := fs.WalkDir(src, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unexpected file type %s in seed", path)
		}
		fmt.Fprintf(digest, "%d:%s:%d:", len(path), path, info.Size())
		f, err := src.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(digest, f)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func writeTelemetrySeed(t *testing.T, home, dest string) {
	t.Helper()
	db, err := sql.Open("sqlite", readindex.Path(home))
	if err != nil {
		t.Fatal(err)
	}
	var busy, frames, done int
	if err = db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil || busy != 0 {
		t.Fatalf("seed checkpoint: %v, busy=%d", err, busy)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.CopyFS(dest, os.DirFS(home)); err != nil {
		t.Fatal(err)
	}
	digest := telemetrySeedDigest(t, dest)
	if digest != telemetrySeedDigest(t, home) {
		t.Fatal("exported fixture differs from the source")
	}
	t.Logf("SEED_SHA256 %s", digest)
}

func restoreTelemetrySeed(t *testing.T, source string, fixed time.Time) (*docCacheWorld, string) {
	t.Helper()
	isolateHome(t)
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv(devconfig.EnvConfigPath, filepath.Join(home, "dev.json"))
	if err := os.CopyFS(home, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	digest := telemetrySeedDigest(t, home)
	if want := os.Getenv("OPENBOX_WRITE_SEED_SHA256"); want == "" || digest != want {
		t.Fatalf("restored seed SHA-256 %s, expected %q", digest, want)
	}
	w := &docCacheWorld{home: home, traceDir: filepath.Join(home, "trace"), zone: "UTC", now: fixed.UTC()}
	t.Setenv("OPENBOX_TRACE_DIR", w.traceDir)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: w.traceDir}))
	oldNow, oldBudget := sessionNow, timelineDocBudget
	sessionNow = func() time.Time { return w.now }
	timelineDocBudget = 0
	t.Cleanup(func() { sessionNow, timelineDocBudget = oldNow, oldBudget })
	return w, digest
}
