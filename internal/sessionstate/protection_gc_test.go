package sessionstate

import (
	"bytes"
	"os"
	"testing"
	"time"
)

func TestGCPreservesUnreadableEnforcementEnvelope(t *testing.T) {
	for _, raw := range [][]byte{[]byte(`{"schema_version":999}`), []byte(`{"state":`)} {
		st := Store{Dir: t.TempDir()}
		scope := testScope(t, "future-protection")
		p := st.path(scope)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-GCMaxAge - time.Hour)
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		if err := st.GC(time.Now(), nil); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("unreadable state removed or changed: %s %v", got, err)
		}
		if _, err := st.Load(scope); err == nil {
			t.Fatal("unreadable state became an empty valid session")
		}
	}
}
