package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func relayTransactionFixture(t *testing.T) (activation.AdminPlan, *activation.SystemEntry) {
	t.Helper()
	isolateManaged(t)
	if err := ensureAdminEngineDir(relayDirectory()); err != nil {
		t.Fatal(err)
	}
	url := systemPACURL(transport.DefaultAddr)
	ap := activation.AdminPlan{ID: "aabbccdd000000000000000000000001", UID: 501, CreatedAt: time.Now().UTC(), Purpose: activation.AdminPurposeActivate, Ops: []activation.AdminOp{{Kind: activation.AdminOpTrustCA}, {Kind: activation.AdminOpSetScope, Args: map[string]string{"service": "Wi-Fi", "pac_url": url}}}}
	return ap, &activation.SystemEntry{ManagedRelay: true, Pending: true, AdminPlan: ap.ID, Providers: []string{"codex"}, Scopes: []activation.ProxyScope{{Service: "Wi-Fi", PriorEnabled: true, PriorURL: "https://example.invalid/old.pac", PriorURLPresent: true}}, PACURL: url}
}

func TestRelayTransactionOwnerReplayAndRecovery(t *testing.T) {
	ap, e := relayTransactionFixture(t)
	var r relayReceipt
	if err := r.begin(ap, e); err != nil {
		t.Fatal(err)
	}
	if err := checkRelayRecoveryScopes(502, e); err == nil {
		t.Fatal("accepted a different owner")
	}
	for _, phase := range []string{"preparing", "retiring", "provisioning", "staged", "applying", "active"} {
		if err := r.save(phase); err != nil {
			t.Fatal(err)
		}
		next, err := loadRelayReceipt(ap.UID)
		if err != nil {
			t.Fatal(err)
		}
		if err = next.begin(ap, e); err != nil || next.Phase != phase || next.Scopes[0] != e.Scopes[0] {
			t.Fatalf("resume %s: %v", phase, err)
		}
	}
	e.Providers = []string{"muse"}
	if err := r.begin(ap, e); err == nil {
		t.Fatal("accepted substituted providers")
	}
	e.Providers = []string{"codex"}
	if err := r.save("stopped"); err != nil {
		t.Fatal(err)
	}
	if err := r.begin(ap, e); err == nil {
		t.Fatal("replayed retired operation")
	}
	ap.CreatedAt = ap.CreatedAt.Add(-time.Second)
	ap.ID = "aabbccdd000000000000000000000002"
	e.AdminPlan = ap.ID
	if err := r.begin(ap, e); err == nil {
		t.Fatal("accepted superseded operation")
	}
}

func TestRelayTransactionLockAndUnrecordedFiles(t *testing.T) {
	ap, e := relayTransactionFixture(t)
	if err := withRelayLock(func() error {
		if err := withRelayLock(func() error { t.Fatal("concurrent migration"); return nil }); err == nil {
			t.Fatal("unexpected lock success")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runRelayTransaction(ctx, ap, e, func(activation.AdminCA) error { t.Fatal("applied after cancellation"); return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := os.WriteFile(relayGrantPath(), []byte("unrecorded"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkRelayRecoveryScopes(ap.UID, e); err == nil {
		t.Fatal("adopted orphaned grant")
	}
	if err := os.Symlink(relayGrantPath(), relayReceiptPath()); err != nil {
		t.Fatal(err)
	}
	if err := checkRelayRecoveryScopes(ap.UID, e); err == nil {
		t.Fatal("accepted linked receipt")
	}
}

func TestRelayTransactionWriteFailureKeepsLastReceipt(t *testing.T) {
	ap, e := relayTransactionFixture(t)
	var r relayReceipt
	if err := r.begin(ap, e); err != nil {
		t.Fatal(err)
	}
	if err := writeRelayFile(relayReceiptPath(), make([]byte, 1<<20+1), 0600); err == nil {
		t.Fatal("oversize write succeeded")
	}
	next, err := loadRelayReceipt(ap.UID)
	if err != nil || next.Phase != "preparing" {
		t.Fatalf("lost intent: %v", err)
	}
	if err = os.Chmod(relayReceiptPath(), 0644); err != nil {
		t.Fatal(err)
	}
	if err = checkRelayRecoveryScopes(ap.UID, e); err == nil {
		t.Fatal("accepted public receipt")
	}
	if err = writeRelayFile(filepath.Join(relayDirectory(), "missing", "intent"), []byte("intent"), 0600); err == nil {
		t.Fatal("ignored failed rename")
	}
}

func TestRelayTransactionReissuedRootIdentity(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	issue := func() relayIdentity {
		raw, err := transport.NewProtectedRoot(key, []string{"claude-code", "codex", "muse"})
		if err != nil {
			t.Fatal(err)
		}
		id, err := relayFingerprint(raw)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	a, b := issue(), issue()
	if a.DER == b.DER || a.SPKI != b.SPKI {
		t.Fatal("cannot distinguish reissue on the same key")
	}
}

func TestRelayTransactionRejectsChangedNetworkSettings(t *testing.T) {
	ap, e := relayTransactionFixture(t)
	var r relayReceipt
	if err := r.begin(ap, e); err != nil {
		t.Fatal(err)
	}
	live := []activation.ScopeState{{Service: "Wi-Fi", Enabled: true, URLPresent: true, URL: e.PACURL}}
	if err := r.checkScopes(e, live); err != nil {
		t.Fatal(err)
	}
	e.Scopes[0].PriorURL = "https://example.invalid/substitute"
	if err := checkRelayRecoveryScopes(ap.UID, e); err == nil {
		t.Fatal("accepted substituted recovery URL")
	}
	if err := r.checkScopes(e, live); err == nil {
		t.Fatal("accepted substituted prior URL")
	}
	live[0].URL = "https://example.invalid/vpn"
	if err := r.checkScopes(e, live); err == nil {
		t.Fatal("overrode changed live proxy")
	}
}

func TestRelayEngineCannotChangeWhileProvisioned(t *testing.T) {
	relayTransactionFixture(t)
	if err := requireRelayDetached(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{relayGrantPath(), relayRootPath()} {
		if err := os.WriteFile(p, []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
		if requireRelayDetached() == nil {
			t.Fatal("allowed engine replacement before relay retirement")
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := requireRelayDetached(); err != nil {
		t.Fatal(err)
	}
}

func TestRelayWorkerRefusesDirectInvocation(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires ordinary account")
	}
	for _, role := range []string{"relay-worker", "relay-create", "relay-supervisor", "relay-check-trust"} {
		if runRelayProcess(role) == exitOK {
			t.Fatalf("accepted manual %s", role)
		}
	}
}
