package safetyhook

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func blockListAt(version int) string {
	return `{"corpus_version":"v1","pattern_hashes":{},"rule_ids":[],"signed_at":"2026-11-01T00:00:00.000Z","version":` + strconv.Itoa(version) + `}`
}

// signedBundleAt is a signed bundle with a block list at version and, when
// signedAt is not empty, its own top-level signed time.
func signedBundleAt(key ed25519.PrivateKey, version int, signedAt string) []byte {
	list := "null"
	if version > 0 {
		list = blockListAt(version)
	}
	extra := ""
	if signedAt != "" {
		extra = `,"signed_at":"` + signedAt + `"`
	}
	body := `{"block_list":` + list + `,"corpus_diff":null,"locks":[],"mal_index":null,"organization_id":"demo","schema":1` + extra + `}`
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(body)))
	return []byte(body[:len(body)-1] + `,"signature":"` + signature + `","signing_key_id":"pin-1"}`)
}

func bundleCachePath(t *testing.T, pub ed25519.PublicKey) string {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	c, err := cacheFor(filepath.Join(store.Dir(home), "bundle"), base64.StdEncoding.EncodeToString(pub), "pin-1")
	if err != nil {
		t.Fatal(err)
	}
	return c.path
}

// age makes the cached bundle older than the refresh interval, so the next
// read fetches again.
func age(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-2 * refreshInterval)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

// Once version 3 of the team's block list is verified, an older bundle is
// refused, whether the server re-serves it or it is written into the cache.
func TestBundleRollbackIsRefused(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := newBundleServer(t, signedBundleAt(key, 3, ""), signedBundleAt(key, 2, ""))
	lockEnv(t, srv.url)
	pin(t, pub)
	logger := log.New(io.Discard, "", 0)

	b, err := teamBundle(context.Background(), logger)
	if err != nil || b == nil || b.blockList.Version != 3 {
		t.Fatalf("first bundle = %+v %v", b, err)
	}
	path := bundleCachePath(t, pub)

	// The server re-serves version 2: refused, version 3 kept.
	srv.phase.Store(1)
	age(t, path)
	var logs strings.Builder
	b, err = teamBundle(context.Background(), log.New(&logs, "", 0))
	if err != nil || b == nil || b.blockList.Version != 3 {
		t.Fatalf("after an older bundle was served = %+v %v", b, err)
	}
	if !strings.Contains(logs.String(), "refusing an older safety bundle") {
		t.Fatalf("log = %q; want the refusal named", logs.String())
	}

	// Version 2 written straight into the cache, server down: the cache is
	// not trusted.
	if err := os.WriteFile(path, signedBundleAt(key, 2, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	srv.phase.Store(2)
	age(t, path)
	if b, err := teamBundle(context.Background(), logger); err == nil || b != nil {
		t.Fatalf("a rolled-back cache was used: %+v %v", b, err)
	}
	// A bundle with no block list after one was seen is older too.
	if err := os.WriteFile(path, signedBundleAt(key, 0, ""), 0o600); err != nil {
		t.Fatal(err)
	}
	age(t, path)
	if b, err := teamBundle(context.Background(), logger); err == nil || b != nil {
		t.Fatalf("a bundle without its block list was used: %+v %v", b, err)
	}
}

// A bundle that carries its own signed time is as fresh as that time, not as
// the moment it was fetched.
func TestBundleFreshnessFollowsItsSignedTime(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-8 * 24 * time.Hour).UTC().Format(time.RFC3339)
	srv := newBundleServer(t, signedBundleAt(key, 1, old), nil)
	lockEnv(t, srv.url)
	pin(t, pub)
	b, err := teamBundle(context.Background(), log.New(io.Discard, "", 0))
	if err != nil || b == nil {
		t.Fatal(err)
	}
	if st := statusOf(true, b, time.Now()); st.State != BundleStale {
		t.Fatalf("a bundle signed 8 days ago = %+v; want stale", st)
	}
	st, err := CachedBundleStatus()
	if err != nil || st.State != BundleStale {
		t.Fatalf("cached status = %+v %v; want stale", st, err)
	}

	// Without a signed time, freshness is the fetch time, as before.
	srv2 := newBundleServer(t, signedBundleAt(key, 1, ""), nil)
	lockEnv(t, srv2.url)
	pin(t, pub)
	if b, err := teamBundle(context.Background(), log.New(io.Discard, "", 0)); err != nil || statusOf(true, b, time.Now()).State != BundleFresh {
		t.Fatalf("a bundle without a signed time: %+v %v", b, err)
	}
}
