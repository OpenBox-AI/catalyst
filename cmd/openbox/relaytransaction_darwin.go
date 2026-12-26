package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/renameio/v2"
	"golang.org/x/sys/unix"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

func relayRootPath() string    { return filepath.Join(relayDirectory(), "root.pem") }
func relayReceiptPath() string { return filepath.Join(relayDirectory(), "transaction.json") }

// Never unlink the lock: existing and incoming callers must lock the same inode.
func withRelayLock(fn func() error) error {
	if err := ensureAdminEngineDir(relayDirectory()); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(relayDirectory(), "transaction.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || checkAdminCopy(f, fi) != nil || fi.Mode().Perm() != 0600 {
		return errRelayUnavailable
	}
	if err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock Relay migration: %w", err)
	}
	return fn()
}

type relayIdentity struct {
	DER, SPKI [32]byte
}

func relayFingerprint(raw []byte) (relayIdentity, error) {
	block, rest := pem.Decode(raw)
	if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" {
		return relayIdentity{}, errRelayUnavailable
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA || cert.CheckSignatureFrom(cert) != nil {
		return relayIdentity{}, errRelayUnavailable
	}
	return relayIdentity{sha256.Sum256(cert.Raw), sha256.Sum256(cert.RawSubjectPublicKeyInfo)}, nil
}

// Only public identities and recovery data belong here. The worker's wrapped
// reference lives exclusively in the separately protected grant.
type relayReceipt struct {
	UID       int
	Operation string
	Created   time.Time
	Request   [32]byte
	Scopes    []activation.ProxyScope
	Phase     string
	Root      relayIdentity
	Retired   []relayIdentity
}

func readRelayFile(path string, private bool) ([]byte, error) {
	f, fi, err := openEngineFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if checkAdminCopy(f, fi) != nil || private && fi.Mode().Perm() != 0600 || fi.Size() > 1<<20 {
		return nil, errRelayUnavailable
	}
	return io.ReadAll(io.LimitReader(f, fi.Size()))
}

func writeRelayFile(path string, data []byte, mode os.FileMode) error {
	if len(data) > 1<<20 {
		return errRelayUnavailable
	}
	if err := renameio.WriteFile(path, data, mode, renameio.WithTempDir(relayDirectory())); err != nil {
		return err
	}
	if err := syncRelayDirectory(); err != nil {
		return err
	}
	got, err := readRelayFile(path, mode == 0600)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, data) {
		return errRelayUnavailable
	}
	return nil
}

func syncRelayDirectory() error {
	d, err := os.Open(relayDirectory())
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func (r *relayReceipt) save(phase string) error {
	r.Phase = phase
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return writeRelayFile(relayReceiptPath(), b, 0600)
}

func loadRelayReceipt(uid int) (relayReceipt, error) {
	var r relayReceipt
	if uid <= 0 {
		return r, errRelayUnavailable
	}
	b, err := readRelayFile(relayReceiptPath(), true)
	if errors.Is(err, os.ErrNotExist) {
		for _, path := range []string{relayRootPath(), relayGrantPath()} {
			if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
				return r, errors.New("Relay has an unrecorded identity requiring administrator review")
			}
		}
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if json.Unmarshal(b, &r) != nil || r.UID <= 0 || r.Operation == "" || r.Created.IsZero() || !slices.Contains([]string{"preparing", "retiring", "provisioning", "staged", "applying", "active", "stopping", "stopped"}, r.Phase) {
		return r, errRelayUnavailable
	}
	if r.UID != uid && r.Phase != "stopped" {
		return r, errors.New("another account owns the machine-wide Relay")
	}
	return r, nil
}

func checkRelayRecoveryScopes(uid int, entry *activation.SystemEntry) error {
	r, err := loadRelayReceipt(uid)
	if err != nil {
		return err
	}
	if entry == nil || len(r.Scopes) > 0 && !slices.Equal(r.Scopes, entry.Scopes) {
		return errors.New("Relay recovery settings differ from the protected record")
	}
	return nil
}

// A fresh plan can supersede a previous operation only if its recovery
// settings still match live networking or a previously managed scope.
func (r *relayReceipt) checkScopes(entry *activation.SystemEntry, live []activation.ScopeState) error {
	if entry == nil || len(entry.Scopes) != len(live) {
		return errors.New("Relay network services changed")
	}
	seen := make(map[string]bool)
	for _, scope := range entry.Scopes {
		index := slices.IndexFunc(live, func(state activation.ScopeState) bool { return state.Service == scope.Service })
		if index < 0 || seen[scope.Service] {
			return errors.New("invalid Relay network service")
		}
		seen[scope.Service] = true
		current := live[index]
		if current.URL == systemPACURL(transport.DefaultAddr) {
			if len(r.Scopes) > 0 && !slices.Contains(r.Scopes, scope) {
				return errors.New("Relay recovery settings changed")
			}
		} else if current.Enabled != scope.PriorEnabled || current.URLPresent != scope.PriorURLPresent || current.URL != scope.PriorURL {
			return errors.New("proxy settings changed after Relay approval was requested")
		}
	}
	return nil
}

func (r *relayReceipt) begin(ap activation.AdminPlan, entry *activation.SystemEntry) error {
	if entry == nil || activation.ValidateManagedActivation(*entry, ap) != nil || entry.PACURL != systemPACURL(transport.DefaultAddr) || len(entry.Providers) == 0 || len(transport.ApprovedRules(entry.Providers)) != len(entry.Providers) {
		return errRelayUnavailable
	}
	if err := ap.CheckFresh(adminNow()); err != nil {
		return err
	}
	raw, err := json.Marshal([]any{ap, entry})
	if err != nil {
		return err
	}
	digest := sha256.Sum256(raw)
	if ap.ID == r.Operation {
		if digest != r.Request || r.Phase == "stopping" || r.Phase == "stopped" {
			return errors.New("Relay operation changed or was retired")
		}
		return nil
	}
	if !ap.CreatedAt.After(r.Created) {
		return errors.New("superseded Relay operation")
	}
	r.UID, r.Operation, r.Created, r.Request = ap.UID, ap.ID, ap.CreatedAt, digest
	r.Scopes = slices.Clone(entry.Scopes)
	return r.save("preparing")
}

func removeRelayFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errRelayUnavailable
	}
	return syncRelayDirectory()
}

// The caller has already restored routing under the same lock. Keep the
// certificate until trust removal is verified and its retirement is durable.
func (r *relayReceipt) retire(ctx context.Context) error {
	if err := stopRelaySupervisor(); err != nil {
		return err
	}
	if r.Root != (relayIdentity{}) {
		cert, err := readRelayFile(relayRootPath(), false)
		if err != nil {
			return err
		}
		id, err := relayFingerprint(cert)
		if err != nil || id != r.Root {
			return errRelayUnavailable
		}
		if err = retireProtectedRelay(ctx, cert); err != nil {
			return err
		}
		r.Retired = append(r.Retired, r.Root)
		r.Root = relayIdentity{}
		if err = r.save(r.Phase); err != nil {
			return err
		}
	}
	if err := removeRelayFile(relayGrantPath()); err != nil {
		return err
	}
	return removeRelayFile(relayRootPath())
}

func stopManagedRelay(uid int) error {
	r, err := loadRelayReceipt(uid)
	if err != nil || r.Phase == "" || r.Phase == "stopped" {
		return err
	}
	if err = r.save("stopping"); err != nil {
		return err
	}
	if err = r.retire(context.Background()); err != nil {
		return err
	}
	r.Scopes = nil
	return r.save("stopped")
}

func (r *relayReceipt) stage(providers []string) ([]byte, error) {
	g, err := readRelayGrant()
	if errors.Is(err, os.ErrNotExist) && r.Phase == "provisioning" {
		created, createErr := provisionRelayGrant(r.UID, providers)
		clear(created.Wrapped)
		if createErr != nil {
			return nil, createErr
		}
		g, err = readRelayGrant()
	}
	if err != nil {
		return nil, err
	}
	defer clear(g.Wrapped)
	if g.UID != r.UID || !slices.Equal(g.Providers, providers) {
		return nil, errRelayUnavailable
	}
	id, err := relayFingerprint(g.Certificate)
	if err != nil {
		return nil, err
	}
	for _, old := range r.Retired {
		if old.DER == id.DER || old.SPKI == id.SPKI {
			return nil, errors.New("retired Relay identity")
		}
	}
	if r.Phase == "provisioning" {
		if err = writeRelayFile(relayRootPath(), g.Certificate, 0644); err != nil {
			return nil, err
		}
		r.Root = id
		if err = r.save("staged"); err != nil {
			return nil, err
		}
	}
	raw, err := readRelayFile(relayRootPath(), false)
	if err != nil || id != r.Root || !bytes.Equal(raw, g.Certificate) {
		return nil, errRelayUnavailable
	}
	return raw, nil
}

func waitRelayTLS(ctx context.Context, cert []byte, providers []string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	for {
		err := verifyRelayTLS(ctx, transport.DefaultAddr, cert, providers, false)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// errRelayStillRouted is live routing at the Relay, as opposed to a proxy state
// that could not be read: an administrator step can clear the first.
var errRelayStillRouted = errors.New("Relay still owns active routing. Restore proxy settings before stopping it")

func relayRoutingClear(ctx context.Context) error {
	states, err := activation.LiveSystemPAC(ctx, systemPACRunner)
	if err != nil {
		return err
	}
	for _, state := range states {
		if state.Enabled && state.URL == systemPACURL(transport.DefaultAddr) {
			return errRelayStillRouted
		}
	}
	return nil
}

func runRelayTransaction(ctx context.Context, ap activation.AdminPlan, entry *activation.SystemEntry, apply func(activation.AdminCA) error) error {
	return withRelayLock(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		r, err := loadRelayReceipt(ap.UID)
		if err != nil {
			return err
		}
		live, err := activation.LiveSystemPAC(ctx, systemPACRunner)
		if err != nil {
			return err
		}
		if err = r.checkScopes(entry, live); err != nil {
			return err
		}
		if err = r.begin(ap, entry); err != nil {
			return err
		}
		if r.Phase == "active" || r.Phase == "applying" {
			cert, err := r.stage(entry.Providers)
			if err != nil {
				return err
			}
			err = confirmActiveRelay(ctx, cert, entry)
			if r.Phase == "active" {
				return err
			}
			if err == nil {
				return r.save("active")
			}
		}
		if err = prepareRelayMigration(ctx, ap, entry); err != nil {
			return err
		}
		live, err = activation.LiveSystemPAC(ctx, systemPACRunner)
		if err != nil {
			return err
		}
		if err = r.checkScopes(entry, live); err != nil {
			return err
		}
		for _, state := range live {
			if state.Enabled && state.URL == entry.PACURL {
				return errors.New("Relay routing is still active")
			}
		}
		if r.Phase == "preparing" || r.Phase == "retiring" {
			if err = r.save("retiring"); err != nil {
				return err
			}
			if err = r.retire(ctx); err != nil {
				return err
			}
			if err = r.save("provisioning"); err != nil {
				return err
			}
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		cert, err := r.stage(entry.Providers)
		if err != nil {
			return err
		}
		sha, err := activation.SHA1Fingerprint(cert)
		if err != nil {
			return err
		}
		ca := activation.AdminCA{PEM: cert, Path: relayRootPath(), SHA1: sha, VerifyTLS: func() error {
			return verifyRelayTLS(ctx, transport.DefaultAddr, cert, entry.Providers, true)
		}}
		if err = startRelaySupervisor(); err == nil {
			err = waitRelayTLS(ctx, cert, entry.Providers)
		}
		if err == nil {
			err = r.save("applying")
		}
		if err == nil {
			live, err = activation.LiveSystemPAC(ctx, systemPACRunner)
			if err == nil {
				err = r.checkScopes(entry, live)
			}
		}
		if err == nil {
			err = apply(ca)
		}
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			if routingErr := relayRoutingClear(cleanup); routingErr != nil {
				return errors.Join(err, routingErr)
			}
			if saveErr := r.save("retiring"); saveErr != nil {
				return errors.Join(err, saveErr, stopRelaySupervisor())
			}
			return errors.Join(err, r.retire(cleanup))
		}
		return r.save("active")
	})
}

// A lost commit acknowledgement must not trigger a second trust installation.
func confirmActiveRelay(ctx context.Context, cert []byte, entry *activation.SystemEntry) error {
	sha, err := activation.SHA1Fingerprint(cert)
	if err != nil {
		return err
	}
	ok, err := activation.CATrustVerified(ctx, systemPACRunner, activation.CATrustState{SHA1: sha, CAPath: relayRootPath()})
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("Relay SSL trust changed")
	}
	states, err := activation.LiveSystemPAC(ctx, systemPACRunner)
	if err != nil {
		return err
	}
	for _, scope := range entry.Scopes {
		if !slices.ContainsFunc(states, func(state activation.ScopeState) bool {
			return state.Service == scope.Service && state.Enabled && state.URL == entry.PACURL
		}) {
			return errors.New("Relay proxy settings changed")
		}
	}
	return verifyRelayTLS(ctx, transport.DefaultAddr, cert, entry.Providers, true)
}
