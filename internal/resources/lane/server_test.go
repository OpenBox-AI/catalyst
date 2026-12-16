//go:build darwin || linux

package lane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/discover"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
)

// shortDir is a temp directory short enough for a unix socket path on macOS.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "obres")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func fakeStatus() *StatusHandler {
	return &StatusHandler{
		Version: "test",
		Read:    func() sysinfo.MemStats { return sysinfo.MemStats{TotalMB: 16384, AvailableMB: 4096} },
		Discover: func(model.Config) discover.Result {
			return discover.Result{
				Resources: []*model.Resource{{ID: "srv:4242", Kind: model.RKServer, MemMB: 300}},
				Failed:    map[string]error{discover.SrcDocker: errors.New("docker is not running")},
			}
		},
	}
}

func serve(t *testing.T, dir string, h Handler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, dir, h) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	sock := SocketPath(dir)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", sock)
}

func TestStatusOverTheSocket(t *testing.T) {
	dir := shortDir(t)
	h := fakeStatus()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx)
	serve(t, dir, h)

	api.SocketPath = SocketPath(dir)
	var st api.Status
	if err := api.Call("/status", api.Req{}, &st); err != nil {
		t.Fatal(err)
	}
	if st.Mem.TotalMB != 16384 || st.Mem.AvailableMB != 4096 {
		t.Fatalf("mem = %+v", st.Mem)
	}
	if r := st.Resources["srv:4242"]; r == nil || r.MemMB != 300 {
		t.Fatalf("resources = %v", st.Resources)
	}
	if st.Sources[discover.SrcDocker] == "" || st.Sources[discover.SrcProcs] != "" {
		t.Fatalf("sources = %v", st.Sources)
	}
	if err := api.Call("/acquire", api.Req{}, &st); err == nil {
		t.Fatal("a path the status lane does not serve was answered")
	}
}

func TestSocketIsPrivate(t *testing.T) {
	dir := shortDir(t)
	serve(t, dir, fakeStatus())
	for path, want := range map[string]os.FileMode{dir: 0o700, SocketPath(dir): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s mode = %o, want %o", filepath.Base(path), got, want)
		}
	}
}

func TestSecondLaneRefused(t *testing.T) {
	dir := shortDir(t)
	serve(t, dir, fakeStatus())
	err := Serve(context.Background(), dir, fakeStatus())
	if !errors.Is(err, ErrRunning) {
		t.Fatalf("second Serve = %v, want ErrRunning", err)
	}
	if _, statErr := os.Stat(SocketPath(dir)); statErr != nil {
		t.Fatalf("the first lane's socket was removed: %v", statErr)
	}
}
