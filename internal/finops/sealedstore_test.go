package finops

import (
	"bytes"
	"os"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/sealvfs"
)

// The whole package runs against an encrypted store when this is set.
func init() {
	if os.Getenv("OPENBOX_TEST_SEALED_STORE") != "" {
		sealvfs.Key = func() ([]byte, error) { return bytes.Repeat([]byte{7}, sealvfs.KeySize), nil }
	}
}

// storeURI starts the URI a test opens the store with, as the package does.
func storeURI(t testing.TB, path string) string {
	t.Helper()
	uri, err := sealvfs.FileURI(path)
	if err != nil {
		t.Fatal(err)
	}
	return uri
}

func TestFinOpsWritesAnEncryptedStoreWhereThereIsAKey(t *testing.T) {
	old := sealvfs.Key
	sealvfs.Key = func() ([]byte, error) { return bytes.Repeat([]byte{9}, sealvfs.KeySize), nil }
	t.Cleanup(func() { sealvfs.Key = old })

	s, status := enabledStore(t)
	zone := "UTC"
	if _, err := s.Configure(SettingsRequest{OperationID: "settings-1", Epoch: status.Epoch, ExpectedRevision: status.Revision, Timezone: &zone}); err != nil {
		t.Fatal(err)
	}
	if err := s.Compact(s.now()); err != nil {
		t.Fatal(err)
	}
	if state, err := sealvfs.StateOf(s.storePath); err != nil || state != sealvfs.Sealed {
		t.Fatalf("store state = %v, %v", state, err)
	}
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(s.storePath + suffix)
		if err != nil {
			continue
		}
		if bytes.Contains(b, []byte("SQLite format 3")) || bytes.Contains(b, []byte("finops_settings")) {
			t.Errorf("%s holds readable content", s.storePath+suffix)
		}
	}
	if err := s.withLock(func() error {
		_, err := s.loadState(0)
		return err
	}); err != nil {
		t.Fatalf("the encrypted store did not read back: %v", err)
	}
}
