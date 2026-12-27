package lms

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestJevResourceSelection(t *testing.T) {
	for _, tc := range []struct {
		total, available uint64
		large            bool
	}{
		{0, 0, false}, {8, 6, false}, {16, 3, false}, {16, 4, true}, {32, 14, true},
	} {
		if jevHasHeadroom(tc.total<<30, tc.available<<30) != tc.large {
			t.Errorf("unexpected selection for %+v", tc)
		}
	}
	total, available := jevMemory()
	t.Logf("memory bytes total=%d available=%d large=%t", total, available, jevHasHeadroom(total, available))
}

func jevTestDir(t *testing.T) string {
	t.Helper()
	root := ""
	if runtime.GOOS != "windows" {
		root = "/tmp"
	}
	d, err := os.MkdirTemp(root, "jev-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestJevQueueCancellation(t *testing.T) {
	dir := jevTestDir(t)
	lock := flock.New(filepath.Join(dir, "request.lock"))
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	_, err := exchangeJev(ctx, dir, "", false, nil, func() error { t.Fatal("started a second worker while queued"); return nil })
	if err == nil || ctx.Err() == nil {
		t.Fatalf("queue did not spend deadline: %v", err)
	}
}

func TestJevWorkerRejectsWrongPeer(t *testing.T) {
	dir := jevTestDir(t)
	l, err := listenJev(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got := make(chan []byte, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			got <- nil
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		b, _ := io.ReadAll(c)
		got <- b
	}()
	payload := []byte(`{"state":"evidence"}`)
	_, err = exchangeJev(t.Context(), dir, dir, false, payload, func() error { return fmt.Errorf("unexpected launch") })
	if err == nil {
		t.Fatal("accepted unexpected peer")
	}
	select {
	case b := <-got:
		// Where the worker proves itself in the exchange, it is sent the
		// header and a challenge first; never the request before it proves.
		if bytes.Contains(b, payload) || (!jevSignedVerdicts && len(b) != 0) {
			t.Fatalf("unexpected peer read %d bytes", len(b))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("peer did not close")
	}
}

func TestJevInstallationHasOneFixedModel(t *testing.T) {
	dir := t.TempDir()
	for _, weight := range []JevWeight{smallWeight, largeWeight} {
		path := filepath.Join(dir, weight.Name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		got, err := InstalledJevWeight(dir)
		if err != nil || got != weight {
			t.Fatalf("installed model = %v, %v", got, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{jevModelFile, JevLargeFile} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := InstalledJevWeight(dir); err == nil {
		t.Fatal("accepted ambiguous installation")
	}
}

func TestJevSharedNativeLifecycle(t *testing.T) {
	assets := os.Getenv("OPENBOX_TEST_JEV_BUNDLE")
	if assets == "" {
		t.Skip("requires native Jev test assets")
	}
	if _, err := os.Stat(filepath.Join(assets, JevLargeFile)); os.IsNotExist(err) {
		t.Skip("lightweight bundle")
	}
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	t.Cleanup(devconfig.SetManagedRootForTest(jevTestDir(t)))
	useJevSlots(t, 1)
	dir := jevTestDir(t)
	bundle := filepath.Join(filepath.Dir(devconfig.AdminEnginePath()), JevBundleDir)
	if err := os.MkdirAll(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{jevExecutableName(), JevLargeFile} {
		if err := os.Link(filepath.Join(assets, name), filepath.Join(bundle, name)); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(bundle, jevExecutableName())
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	oldPin := JevScorerSHA256
	t.Cleanup(func() { JevScorerSHA256 = oldPin })
	JevScorerSHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	if err := VerifyStagedJevBundle(bundle); err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{Claude, Codex, Muse} {
		s := ResolveActionJudge(provider)
		if s.Checker.Model != jevLargeModel || s.Checker.Reason != "" || !newJevStyleJudge(s).large {
			t.Fatalf("%s: %+v", provider, s)
		}
	}
	engine, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var servers sync.WaitGroup
	t.Cleanup(servers.Wait)
	var starts atomic.Int32
	done := make(chan error, 3)
	start := func() error {
		starts.Add(1)
		servers.Go(func() { done <- serveJev(dir, exe, 700*time.Millisecond) })
		return nil
	}
	wait := func() {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("idle worker retained model")
		}
	}
	const request = `{"state":"Proposed action: Write docs/release.txt: Audience: customer","question":"Does this include the line Audience: customer?","options":["compliant","violating","insufficient"]}`
	score := func(large bool) {
		raw, err := exchangeJev(t.Context(), dir, engine, large, []byte(request), start)
		if err != nil {
			t.Errorf("large=%t: %v", large, err)
			return
		}
		if _, err := decodeJevStyleScore(raw); err != nil {
			t.Error(err)
		}
	}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { score(true) })
	}
	wg.Wait()
	wantSlotTimeout(t, 40*time.Millisecond)
	if _, err := exchangeJev(t.Context(), dir, engine, false, []byte(request), start); err == nil {
		t.Fatal("worker accepted a different model")
	}
	score(true)
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d workers", n)
	}
	wait()
	score(true)
	wait()
	if n := starts.Load(); n != 2 {
		t.Fatalf("expected restart, got %d workers", n)
	}
	if err := os.Remove(filepath.Join(bundle, JevLargeFile)); err != nil {
		t.Fatal(err)
	}
	if s := ResolveActionJudge(Claude); s.Checker.Reason == "" {
		t.Fatal("missing model accepted")
	}
}
