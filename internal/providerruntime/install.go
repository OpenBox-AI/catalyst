package providerruntime

import (
	"context"
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
)

type Status struct {
	Installed bool   `json:"installed"`
	Version   string `json:"version"`
	Size      int64  `json:"size"`
	State     string `json:"state"`
}

func (m Manifest) Status(home, name string) Status {
	rec := m.Providers[name]
	status := Status{Version: rec.Version, Size: rec.Source.Size, State: "missing"}
	_, err := Resolve(home, m.Target, name, rec, true)
	switch {
	case err == nil:
		status.Installed = true
		status.State = "ready"
	case !errors.Is(err, fs.ErrNotExist):
		status.State = "damaged"
	default:
		parent, err := directory(home, false, m.Target, name)
		if err != nil {
			return status
		}
		entries, err := os.ReadDir(parent)
		if err != nil {
			status.State = "damaged"
			return status
		}
		for _, entry := range entries {
			if !strings.HasPrefix(entry.Name(), ".") && entry.IsDir() && checkDirectory(filepath.Join(parent, entry.Name())) == nil {
				status.State = "update_required"
				break
			}
		}
	}
	return status
}

func (m Manifest) Install(ctx context.Context, home, name string, progress func(int64, int64) error) error {
	return m.install(ctx, home, name, progress, http.DefaultTransport, freeBytes, verifyArchitecture)
}

func (m Manifest) install(ctx context.Context, home, name string, progress func(int64, int64) error, transport http.RoundTripper, space func(string) (uint64, error), verifyBinary func(context.Context, string, string, string) error) error {
	rec, ok := m.Providers[name]
	if !ok {
		return errors.New("unknown agent")
	}
	parent, err := directory(home, true, m.Target, name)
	if err != nil {
		return err
	}
	operation, err := lock(ctx, parent, ".install.lock")
	if err != nil {
		return err
	}
	defer operation.Close()

	dest := filepath.Join(parent, rec.Version)
	// A crashed process releases its lock, so only this installer can access
	// private staging directories left by previous installations.
	entries, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".download-") {
			if err := os.RemoveAll(filepath.Join(parent, entry.Name())); err != nil {
				return err
			}
		}
	}
	if _, err := Verify(dest, rec, true); err == nil {
		removeOldVersions(parent, rec.Version, entries)
		return nil
	}
	available, err := space(parent)
	if err != nil {
		return fmt.Errorf("couldn't check space for the download: %w", err)
	}
	if available < uint64(rec.Source.Size)*2 {
		return errors.New("there isn't enough free space to download this agent")
	}

	stage, err := os.MkdirTemp(parent, ".download-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	ctx, finish, err := watchCancellation(ctx, parent, stage)
	if err != nil {
		return err
	}
	defer finish()
	if progress != nil {
		if err := progress(0, rec.Source.Size); err != nil {
			return err
		}
	}

	payload := filepath.Join(stage, "payload")
	if err := os.Mkdir(payload, 0o700); err != nil {
		return err
	}
	entry := filepath.Join(payload, filepath.FromSlash(rec.Entrypoint))
	archive := filepath.Join(stage, "archive.tar.gz")
	switch rec.Source.Format {
	case "binary":
		archive = entry
		if err := os.MkdirAll(filepath.Dir(entry), 0o700); err != nil {
			return err
		}
	case "tar.gz":
	default:
		return errors.New("unknown agent download format")
	}
	if err := download(ctx, transport, rec.Source, archive, progress); err != nil {
		return err
	}
	if rec.Source.Format == "tar.gz" {
		if err := unpack(ctx, archive, filepath.Join(payload, name)); err != nil {
			return fmt.Errorf("couldn't unpack the download: %w", err)
		}
	}
	if _, err := Verify(payload, rec, true); err != nil {
		return err
	}
	if err := verifyBinary(ctx, entry, m.Target, rec.Source.MacOSTeam); err != nil {
		return err
	}
	if err := commitInstall(ctx, parent, stage, dest, payload); err != nil {
		return err
	}
	removeOldVersions(parent, rec.Version, entries)
	return nil
}

func removeOldVersions(parent, version string, entries []os.DirEntry) {
	// A running provider can hold an old executable open on Windows. Keep
	// the current install usable and retry cleanup on a later install call.
	for _, previous := range entries {
		if previous.IsDir() && (previous.Name() == ".previous" ||
			(!strings.HasPrefix(previous.Name(), ".") && previous.Name() != version)) {
			_ = os.RemoveAll(filepath.Join(parent, previous.Name()))
		}
	}
}

// Publish the fully verified directory under the cancellation lock. If a
// previous directory must move aside, restore it if the second rename fails.
func commitInstall(ctx context.Context, parent, stage, dest, payload string) error {
	control, err := lock(ctx, parent, ".cancel.lock")
	if err != nil {
		return err
	}
	defer control.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(stage, "cancel")); !errors.Is(err, fs.ErrNotExist) {
		return context.Canceled
	}
	backup := filepath.Join(parent, ".previous")
	if _, err := os.Lstat(dest); err == nil {
		if err := os.RemoveAll(backup); err != nil {
			return err
		}
		if err := os.Rename(dest, backup); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Rename(payload, dest); err != nil {
		if _, statErr := os.Lstat(backup); statErr == nil {
			err = errors.Join(err, os.Rename(backup, dest))
		}
		return err
	}
	_ = os.RemoveAll(backup)
	_ = os.Remove(filepath.Join(parent, ".active"))
	return nil
}

func lock(ctx context.Context, parent, name string) (*flock.Flock, error) {
	path := filepath.Join(parent, name)
	if fi, err := os.Lstat(path); err == nil {
		if !fi.Mode().IsRegular() || reparsePoint(fi) {
			return nil, errors.New("invalid agent download lock")
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	l := flock.New(path, flock.SetPermissions(0o600))
	ok, err := l.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("couldn't lock the agent download")
	}
	return l, nil
}

func watchCancellation(ctx context.Context, parent, stage string) (context.Context, func(), error) {
	active := filepath.Join(parent, ".active")
	control, err := lock(ctx, parent, ".cancel.lock")
	if err != nil {
		return nil, nil, err
	}
	if err := os.Remove(active); err != nil && !errors.Is(err, fs.ErrNotExist) {
		_ = control.Close()
		return nil, nil, err
	}
	f, err := os.OpenFile(active, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = f.WriteString(filepath.Base(stage))
		err = errors.Join(err, f.Close())
	}
	_ = control.Close()
	if err != nil {
		_ = os.Remove(active)
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := os.Lstat(filepath.Join(stage, "cancel")); err == nil {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, func() {
		cancel()
		<-done
		// The operation lock still bars a new installer. Any concurrent
		// cancel can only address this staging directory.
		_ = os.Remove(active)
	}, nil
}

func (m Manifest) Cancel(ctx context.Context, home, name string) error {
	parent, err := directory(home, false, m.Target, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	control, err := lock(ctx, parent, ".cancel.lock")
	if err != nil {
		return err
	}
	defer control.Close()
	active := filepath.Join(parent, ".active")
	info, err := os.Lstat(active)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || reparsePoint(info) || info.Size() > 64 {
		return errors.New("invalid active download")
	}
	raw, err := os.ReadFile(active)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	id := string(raw)
	if !safeComponent(id) || !strings.HasPrefix(id, ".download-") {
		return errors.New("invalid active download")
	}
	stage := filepath.Join(parent, id)
	if err := checkDirectory(stage); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(stage, "cancel"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, fs.ErrExist) || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return file.Close()
}

func verifyArchitecture(ctx context.Context, entry, target, team string) error {
	arm := strings.HasPrefix(target, "aarch64-")
	if strings.Contains(target, "-windows-") {
		bin, err := pe.Open(entry)
		if err != nil {
			return errors.New("the download isn't a Windows executable")
		}
		defer bin.Close()
		if peMachineFor(bin.Machine, target) {
			return nil
		}
	} else {
		bin, err := macho.Open(entry)
		if err != nil {
			return errors.New("the download isn't a macOS executable")
		}
		defer bin.Close()
		if (arm && bin.Cpu == macho.CpuArm64) || (!arm && bin.Cpu == macho.CpuAmd64) {
			if team == "" {
				return nil
			}
			if err := codesign(ctx, entry, team); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return errors.New("OpenBox couldn't verify the agent's macOS signature")
			}
			return nil
		}
	}
	return errors.New("the download isn't built for this machine")
}
