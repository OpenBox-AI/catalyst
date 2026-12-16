package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Decide once after the user starts installation. Never fetch to repair an
// existing protected directory, even if its contents are incomplete.
func setupJevModel(tools []string) (string, error) {
	if lms.JevScorerSHA256 == "" {
		return "", nil
	}
	dst := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), lms.JevBundleDir)
	if _, err := os.Lstat(dst); err == nil {
		return "", nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if !usesManagedEngine(tools) {
		ops, err := approvalKeyInstallOps(devconfig.AdminEnginePath())
		if err != nil || len(ops) == 0 {
			return "", err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	for _, it := range engineItems(exe) {
		if it.dst == dst {
			if err := lms.VerifyJevPackage(it.src); err != nil {
				return "", err
			}
			return lms.InitialJevWeight().Name, nil
		}
	}
	return "", errors.New("the OpenBox application is missing its Jev scorer")
}

// This worker never writes the journal. The transaction's operation lock
// stays available for migration, init, sign-in and configuration.
func (a *app) prepareSetupJev(dir string, s setuptransaction.State) error {
	w, err := lms.PinnedJevWeight(s.JevModel)
	if err != nil {
		return err
	}
	lock := flock.New(filepath.Join(dir, "jev.lock"))
	ok, err := lock.TryLock()
	if err != nil || !ok {
		return errors.New("could not acquire the Jev download lock")
	}
	defer lock.Unlock()
	active := func() bool {
		now, err := setuptransaction.Read(dir)
		return err == nil && now.Status == "active" && now.JevModel == s.JevModel && setupSameProcess(s.OwnerPID, s.OwnerIdentity)
	}
	if !active() {
		return errors.New("Jev download requires a live setup attempt")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !active() {
					cancel()
					return
				}
			}
		}
	}()
	writer := machine.NewWriter(a.stdout)
	progress := func(n int64) error {
		return writer.Event("jev_progress", map[string]any{"received": n, "total": w.Size, "transaction": s.ID})
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	path, err := setuptransaction.JevPath(home, s.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if validPreparedJev(path, w) {
		return progress(w.Size)
	}
	if err := checkJevSpace(filepath.Dir(path), w.Size); err != nil {
		return err
	}
	part := path + ".part"
	if err := os.Remove(part); err != nil && !os.IsNotExist(err) {
		return err
	}
	defer os.Remove(part)
	if err := progress(0); err != nil {
		return err
	}
	err = fetchJev(ctx, w, func(r io.Reader) error {
		return writeJevWeight(part, w, io.TeeReader(r, &jevProgress{report: progress}), 0600)
	})
	if err != nil {
		return fmt.Errorf("Jev download failed: %w", err)
	}
	if !active() {
		return errors.New("setup ended during Jev download")
	}
	if err := os.Rename(part, path); err != nil {
		return err
	}
	if !active() {
		_ = os.Remove(path)
		return errors.New("setup ended during Jev download")
	}
	return progress(w.Size)
}

type jevProgress struct {
	received int64
	last     time.Time
	report   func(int64) error
}

func (p *jevProgress) Write(b []byte) (int, error) {
	p.received += int64(len(b))
	if time.Since(p.last) >= 200*time.Millisecond {
		p.last = time.Now()
		if err := p.report(p.received); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func validPreparedJev(path string, w lms.JevWeight) bool {
	f, fi, err := openEngineFile(path)
	if err != nil {
		return false
	}
	defer f.Close()
	if fi.Size() != w.Size {
		return false
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, w.Size+1))
	return err == nil && n == w.Size && hex.EncodeToString(h.Sum(nil)) == w.SHA256
}

// Resolve the user from the authenticated administrator plan. Never accept a
// path, URL, checksum or length from the user-controlled setup journal.
func copyPreparedJev(ap activation.AdminPlan, dst string, w lms.JevWeight) error {
	if w.Name == "" || ap.Home == "" {
		return errors.New("setup did not prepare a Jev model")
	}
	path, err := setuptransaction.JevPath(ap.Home, ap.SetupID)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(ap.Home)
	if err != nil {
		return err
	}
	defer root.Close()
	rel, err := filepath.Rel(ap.Home, path)
	if err != nil {
		return err
	}
	for parent := filepath.Dir(rel); parent != "."; parent = filepath.Dir(parent) {
		fi, err := root.Lstat(parent)
		if err != nil || !fi.IsDir() || isLinkLike(filepath.Join(ap.Home, parent)) {
			return errors.New("invalid Jev staging directory")
		}
	}
	info, err := root.Lstat(rel)
	if err != nil || !info.Mode().IsRegular() || info.Size() != w.Size || isLinkLike(path) {
		return errors.New("missing or invalid prepared Jev model")
	}
	f, err := root.OpenFile(rel, jevReadFlags, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !os.SameFile(fi, info) {
		return errors.New("prepared Jev model changed")
	}
	if err := checkEngineSource(f, fi, ap); err != nil {
		return err
	}
	return saveJevWeight(dst, w, f)
}
