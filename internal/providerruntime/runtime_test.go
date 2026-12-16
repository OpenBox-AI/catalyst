package providerruntime

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func digest(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

func TestEmbeddedManifests(t *testing.T) {
	for _, target := range []string{Target("darwin", "arm64"), Target("darwin", "amd64"), Target("windows", "arm64"), Target("windows", "amd64")} {
		t.Run(target, func(t *testing.T) {
			path := "manifests/" + target + ".json"
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Load(target, digest(string(data))); err != nil {
				t.Fatalf("sidecar pin did not verify embedded %s: %v", path, err)
			}
			if _, err := Load(target, strings.Repeat("0", 64)); err == nil {
				t.Fatal("accepted an incorrect embedded manifest pin")
			}
		})
	}
}

func binaryManifest() Manifest {
	const body = "provider bytes"
	return Manifest{Target: Target("darwin", "arm64"), Providers: map[string]Record{
		"claude": {
			Version: "1.2.3", Entrypoint: "claude/claude", Files: map[string]string{"claude/claude": digest(body)},
			Source: Source{URL: "https://official.example/binary", AllowedHosts: []string{"official.example"},
				Size: int64(len(body)), Format: "binary", SHA256: digest(body)},
		},
	}}
}

func binaryResponse(body string, length int64) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
		ContentLength: length, Body: io.NopCloser(strings.NewReader(body))}
}

func TestRuntimeInstallFailureLeavesNoPayloadAndAllowsRetry(t *testing.T) {
	offline := errors.New("offline")
	const good = "provider bytes"
	cases := []struct {
		name, message string
		respond       roundTripFunc
		free          uint64
	}{
		{"offline", "couldn't reach", func(*http.Request) (*http.Response, error) { return nil, offline }, 1024},
		{"redirect", "outside its approved servers", func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "official.example" {
				t.Fatal("contacted an unapproved host")
			}
			res := binaryResponse("", 0)
			res.StatusCode = http.StatusFound
			res.Header.Set("Location", "https://unapproved.example/binary")
			return res, nil
		}, 1024},
		{"digest", "couldn't verify", func(*http.Request) (*http.Response, error) {
			return binaryResponse(strings.Repeat("x", len(good)), int64(len(good))), nil
		}, 1024},
		{"wrong_size", "unexpected size", func(*http.Request) (*http.Response, error) {
			return binaryResponse(good+"!", int64(len(good)+1)), nil
		}, 1024},
		{"oversize_stream", "exceeded its expected size", func(*http.Request) (*http.Response, error) {
			return binaryResponse(good+"!", -1), nil
		}, 1024},
		{"truncated", "ended before", func(*http.Request) (*http.Response, error) {
			return binaryResponse(good[:len(good)-1], int64(len(good))), nil
		}, 1024},
		{"low_space", "enough free space", func(*http.Request) (*http.Response, error) {
			t.Fatal("started a download without sufficient space")
			return nil, nil
		}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := binaryManifest()
			home := t.TempDir()
			space := func(string) (uint64, error) { return tc.free, nil }
			if err := m.install(t.Context(), home, "claude", nil, tc.respond, space, acceptArchitecture); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("failure = %v, want %q", err, tc.message)
			}
			if got := m.Status(home, "claude"); got.State != "missing" || got.Installed {
				t.Fatalf("published after failure: %+v", got)
			}
			entries, err := filepath.Glob(filepath.Join(home, Directory, m.Target, "claude", ".download-*"))
			if err != nil || len(entries) > 0 {
				t.Fatalf("left staging directories: %v, %v", entries, err)
			}
			if err := m.install(t.Context(), home, "claude", nil, binaryTransport(good), ampleSpace, acceptArchitecture); err != nil {
				t.Fatal(err)
			}
			if got := m.Status(home, "claude"); got.State != "ready" || !got.Installed {
				t.Fatalf("retry didn't publish a verified installation: %+v", got)
			}
		})
	}
}

func TestRuntimeConcurrentInstallAndRepair(t *testing.T) {
	m := binaryManifest()
	home := t.TempDir()
	const good = "provider bytes"
	var downloads atomic.Int32
	transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
		downloads.Add(1)
		return binaryResponse(good, int64(len(good))), nil
	})
	install := func() error {
		return m.install(t.Context(), home, "claude", nil, transport, ampleSpace, acceptArchitecture)
	}
	var concurrent sync.WaitGroup
	for range 2 {
		concurrent.Go(func() {
			if err := install(); err != nil {
				t.Error(err)
			}
		})
	}
	concurrent.Wait()
	if downloads.Load() != 1 {
		t.Fatalf("downloads = %d", downloads.Load())
	}
	exe, err := Resolve(home, m.Target, "claude", m.Providers["claude"], true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(good+"!"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := m.Status(home, "claude"); got.State != "damaged" || got.Installed {
		t.Fatalf("tampered runtime was not damaged: %+v", got)
	}
	if err := install(); err != nil {
		t.Fatal(err)
	}
	if got := m.Status(home, "claude"); got.State != "ready" || downloads.Load() != 2 {
		t.Fatalf("repair didn't redownload: %+v, %d downloads", got, downloads.Load())
	}
}

func binaryTransport(body string) roundTripFunc {
	return func(*http.Request) (*http.Response, error) { return binaryResponse(body, int64(len(body))), nil }
}

func ampleSpace(string) (uint64, error) { return 1024, nil }

func acceptArchitecture(context.Context, string, string, string) error { return nil }

func TestUnpackRejectsUnsupportedArchiveEntries(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []tar.Header
	}{
		{"outside", []tar.Header{{Name: "../outside", Typeflag: tar.TypeReg}}},
		{"absolute", []tar.Header{{Name: "/outside", Typeflag: tar.TypeReg}}},
		{"link", []tar.Header{{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "inside"}}},
		{"duplicate", []tar.Header{{Name: "inside", Typeflag: tar.TypeReg}, {Name: "INSIDE", Typeflag: tar.TypeReg}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "source.tar.gz")
			archive, err := os.Create(file)
			if err != nil {
				t.Fatal(err)
			}
			compression := gzip.NewWriter(archive)
			writer := tar.NewWriter(compression)
			for _, header := range tc.entries {
				header.Mode = 0600
				if err := writer.WriteHeader(&header); err != nil {
					t.Fatal(err)
				}
			}
			if err := errors.Join(writer.Close(), compression.Close(), archive.Close()); err != nil {
				t.Fatal(err)
			}
			if err := unpack(t.Context(), file, filepath.Join(root, "payload")); err == nil {
				t.Fatal("accepted an invalid archive")
			}
		})
	}
}

func TestRuntimeUpgradeKeepsPreviousVersionUntilVerified(t *testing.T) {
	m := binaryManifest()
	home := t.TempDir()
	previous := filepath.Join(home, Directory, m.Target, "claude", "1.2.2")
	if err := os.MkdirAll(previous, 0700); err != nil {
		t.Fatal(err)
	}
	oldPayload := filepath.Join(previous, "previous")
	if err := os.WriteFile(oldPayload, []byte("previous payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if status := m.Status(home, "claude"); status.State != "update_required" {
		t.Fatalf("previous version: %+v", status)
	}
	if err := m.install(t.Context(), home, "claude", nil, binaryTransport("invalid"), ampleSpace, acceptArchitecture); err == nil {
		t.Fatal("installed an unverified update")
	}
	if _, err := os.Stat(oldPayload); err != nil {
		t.Fatalf("failed update removed previous version: %v", err)
	}
	if err := m.install(t.Context(), home, "claude", nil, binaryTransport("provider bytes"), ampleSpace, acceptArchitecture); err != nil {
		t.Fatal(err)
	}
	if status := m.Status(home, "claude"); status.State != "ready" || status.Version != "1.2.3" {
		t.Fatalf("installed update: %+v", status)
	}
	if _, err := os.Stat(previous); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous version remained after verified update: %v", err)
	}
}
