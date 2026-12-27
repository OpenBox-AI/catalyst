package main

import (
	"bytes"
	"context"
	"crypto/sha1" // macOS indexes trust settings by SHA-1. Deletion uses SHA-256.
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"

	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

const retirementKeychain = "/Library/Keychains/System.keychain"
const retirementSecurity = "/usr/bin/security"
const retirementPrompt = `on run argv
display dialog (item 1 of argv) with title "OpenBox Relay" buttons {"Cancel", "Retire root"} default button "Cancel" cancel button "Cancel" with icon caution
do shell script "/usr/bin/true" with administrator privileges with prompt (item 1 of argv)
end run`

var errNoAdminTrust = errors.New("empty administrator trust domain")

type retirementRun func(string, ...string) ([]byte, error)

func retirementCommand(ctx context.Context) retirementRun {
	return func(bin string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = []string{relaySafePath, "LANG=C", "HOME=/var/root"}
		out, err := cmd.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) && args[0] == "trust-settings-export" && strings.HasSuffix(strings.TrimSpace(string(exit.Stderr)), ": No Trust Settings were found.") {
				return nil, errNoAdminTrust
			}
			return nil, fmt.Errorf("Relay retirement: %s %s failed: %w", bin, args[0], err)
		}
		return out, nil
	}
}

func relayCertificates(raw []byte) ([]*x509.Certificate, error) {
	var certs []*x509.Certificate
	for raw = bytes.TrimSpace(raw); len(raw) > 0; {
		block, rest := pem.Decode(raw)
		if block == nil || block.Type != "CERTIFICATE" || !bytes.HasPrefix(raw, []byte("-----BEGIN CERTIFICATE-----")) || bytes.Count(raw[:len(raw)-len(rest)], []byte("-----BEGIN")) != 1 {
			return nil, errors.New("invalid Relay certificate inventory")
		}
		c, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, err
		}
		certs = append(certs, c)
		raw = bytes.TrimSpace(rest)
	}
	return certs, nil
}

func relayRootProfile(c *x509.Certificate) bool {
	return c.Subject.CommonName == activation.CACommonName && slices.Equal(c.Subject.Organization, []string{"OpenBox"}) && c.IsCA && c.BasicConstraintsValid && c.KeyUsage&x509.KeyUsageCertSign != 0 && bytes.Equal(c.RawIssuer, c.RawSubject) && c.CheckSignatureFrom(c) == nil
}
func relayTrustID(c *x509.Certificate) string { return fmt.Sprintf("%X", sha1.Sum(c.Raw)) }
func relayRootID(c *x509.Certificate) string  { return fmt.Sprintf("%X", sha256.Sum256(c.Raw)) }
func relayKeyID(c *x509.Certificate) string {
	return fmt.Sprintf("%X", sha256.Sum256(c.RawSubjectPublicKeyInfo))
}

func retirementRoots(path string) ([]*x509.Certificate, error) {
	data, err := readRelayFile(path, false)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	roots, err := relayCertificates(data)
	if err != nil || len(roots) == 0 {
		return nil, errors.New("invalid Relay root record")
	}
	for _, c := range roots {
		if !relayRootProfile(c) {
			return nil, errors.New("unexpected Relay root record")
		}
	}
	return roots, nil
}

type retirementState struct {
	certs     map[string]*x509.Certificate
	trust     map[string][]byte
	trustHash [32]byte
}

func readRetirementState(run retirementRun, dir string) (retirementState, error) {
	s := retirementState{certs: make(map[string]*x509.Certificate)}
	raw, err := run(retirementSecurity, "find-certificate", "-a", "-p", retirementKeychain)
	if err != nil {
		return s, err
	}
	certs, err := relayCertificates(raw)
	if err != nil {
		return s, err
	}
	for _, c := range certs {
		id := relayTrustID(c)
		if s.certs[id] != nil {
			return s, fmt.Errorf("ambiguous System certificate %s", id)
		}
		s.certs[id] = c
	}
	path := filepath.Join(dir, "admin.plist")
	if err = os.Remove(path); err != nil && !os.IsNotExist(err) {
		return s, err
	}
	if _, err = run(retirementSecurity, "trust-settings-export", "-d", path); err != nil {
		if errors.Is(err, errNoAdminTrust) {
			return s, nil
		}
		return s, err
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		return s, err
	}
	s.trustHash = sha256.Sum256(raw)
	s.trust, err = activation.AdminTrustInventory(raw)
	return s, err
}

// Home records can raise a conflict, never authorize a deletion. Retain the
// public certificates so a retry can recognize reissued keys and orphan trust.
func (s retirementState) candidates(current *x509.Certificate, history []*x509.Certificate, hints []string) ([]string, error) {
	keys, recorded := map[string]bool{}, map[string]bool{}
	for _, c := range history {
		keys[relayKeyID(c)] = true
		recorded[relayTrustID(c)] = true
	}
	var ids []string
	// Collected rather than returned one by one, so a single administrator
	// review can resolve them all.
	conflicts := map[string]string{}
	for id, c := range s.certs {
		if current != nil && current.Equal(c) {
			if keys[relayKeyID(c)] {
				return nil, errors.New("protected Relay root uses a retired key")
			}
			continue
		}
		if c.Subject.CommonName == activation.CACommonName || recorded[id] || slices.Contains(hints, id) {
			if !relayRootProfile(c) {
				conflicts[id] = "administrator must review conflicting Relay certificate " + relayRootID(c)
				continue
			}
			ids = append(ids, id)
			keys[relayKeyID(c)] = true
		}
	}
	if current != nil {
		keys[relayKeyID(current)] = true
	}
	for id, c := range s.certs {
		if keys[relayKeyID(c)] && !slices.Contains(ids, id) && (current == nil || !current.Equal(c)) {
			if conflicts[id] == "" {
				conflicts[id] = "administrator must review shared Relay public key on certificate " + relayRootID(c)
			}
		}
		if current != nil && !current.Equal(c) && relayKeyID(current) == relayKeyID(c) {
			return nil, errors.New("duplicate protected Relay key")
		}
	}
	for id, issuer := range s.trust {
		if s.certs[id] != nil {
			continue
		}
		// Without its certificate, only the protected history shows an entry
		// was Relay's: anyone can use the issuer name, and the developer's
		// account can write the home record.
		evidence := ""
		switch {
		case recorded[id]:
			evidence = "in the protected Relay history"
		case slices.Contains(hints, id):
			evidence = "listed in this account's OpenBox record, ownership not confirmed"
		case bytes.Contains(issuer, []byte(activation.CACommonName)):
			evidence = "only the issuer name matches, ownership not confirmed"
		default:
			continue
		}
		conflicts[id] = fmt.Sprintf("administrator must resolve orphaned Relay trust %s (%s)", id, evidence)
	}
	if len(conflicts) > 0 {
		review := &relayTrustError{}
		for _, id := range slices.Sorted(maps.Keys(conflicts)) {
			review.entries = append(review.entries, conflicts[id])
		}
		return nil, review
	}
	slices.Sort(ids)
	return ids, nil
}

func retireLegacyRelay(ctx context.Context, ap activation.AdminPlan, prior *activation.CATrustState) error {
	var hints []string
	if prior != nil {
		hints = append(hints, strings.ToUpper(prior.SHA1))
	}
	for _, op := range ap.Ops {
		if op.Kind == activation.AdminOpDeleteCA || op.Kind == activation.AdminOpUntrustCA {
			hints = append(hints, strings.ToUpper(op.Args["sha1"]))
		}
	}
	return retireRelayRoots(ctx, ap.UID, hints, nil)
}

func retireProtectedRelay(ctx context.Context, certPEM []byte) error {
	roots, err := relayCertificates(certPEM)
	if err != nil || len(roots) != 1 {
		return errors.New("missing protected Relay root")
	}
	return retireRelayRoots(ctx, 0, nil, roots[0])
}

func retireRelayRoots(ctx context.Context, uid int, hints []string, target *x509.Certificate) error {
	if os.Geteuid() != 0 || checkAdminEngineDir(relayDirectory()) != nil {
		return errRelayUnavailable
	}
	roots, err := retirementRoots(relayRootPath())
	if err != nil || len(roots) > 1 {
		return errRelayUnavailable
	}
	var current *x509.Certificate
	if len(roots) == 1 {
		current = roots[0]
	}
	if target != nil && (current == nil || !current.Equal(target)) {
		return errRelayUnavailable
	}
	historyPath := filepath.Join(relayDirectory(), "retired.pem")
	history, err := retirementRoots(historyPath)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(relayDirectory(), ".retire-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	save := func(data []byte) error { return writeRelayFile(historyPath, data, 0600) }
	return applyRetirement(retirementCommand(ctx), dir, save, current, history, hints, uid, target != nil)
}

func applyRetirement(run retirementRun, dir string, save func([]byte) error, current *x509.Certificate, history []*x509.Certificate, hints []string, uid int, protected bool) error {
	state, err := readRetirementState(run, dir)
	if err != nil {
		return err
	}
	var ids []string
	if protected {
		id := relayTrustID(current)
		if c := state.certs[id]; c != nil && !current.Equal(c) {
			return errors.New("conflicting protected certificate")
		}
		ids = []string{id}
	} else {
		ids, err = state.candidates(current, history, hints)
		if err != nil {
			return err
		}
	}
	for i, id := range ids {
		if !protected {
			left, err := state.candidates(current, history, hints)
			if err != nil {
				return err
			}
			if !slices.Equal(ids[i:], left) {
				return errors.New("Relay inventory changed during retirement")
			}
		}
		c := state.certs[id]
		if protected {
			c = current
		} else {
			msg := fmt.Sprintf("Remove this legacy OpenBox Relay root and its administrator trust for all users? Relay may be interrupted. Confirm only after independently checking the fingerprint. Requesting UID %d.\nCertificate SHA-256\n%s\nPublic key SHA-256\n%s", uid, relayRootID(c), relayKeyID(c))
			if _, err = run("/usr/bin/osascript", "-e", retirementPrompt, msg); err != nil {
				return err
			}
		}
		now, err := readRetirementState(run, dir)
		if err != nil {
			return err
		}

		_, trusted := now.trust[id]
		if state.trustHash != now.trustHash || !maps.EqualFunc(state.certs, now.certs, (*x509.Certificate).Equal) {
			return errors.New("Relay inventory changed during approval")
		}
		certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
		if !protected && !slices.ContainsFunc(history, c.Equal) {
			history = append(history, c)
			var saved bytes.Buffer
			for _, old := range history {
				if err = pem.Encode(&saved, &pem.Block{Type: "CERTIFICATE", Bytes: old.Raw}); err != nil {
					return err
				}
			}
			if err = save(saved.Bytes()); err != nil {
				return err
			}
		}
		if trusted {
			path := filepath.Join(dir, "root.pem")
			if err = os.WriteFile(path, certPEM, 0600); err != nil {
				return err
			}
			if _, err = run(retirementSecurity, "remove-trusted-cert", "-d", path); err != nil {
				return err
			}
			now, err = readRetirementState(run, dir)
			if err != nil {
				return err
			}
			if _, ok := now.trust[id]; ok {
				return fmt.Errorf("Relay trust remains for %s", id)
			}
		}
		if now.certs[id] != nil {
			if !c.Equal(now.certs[id]) {
				return errors.New("Relay certificate changed")
			}
			if _, err = run(retirementSecurity, "delete-certificate", "-Z", relayRootID(c), retirementKeychain); err != nil {
				return err
			}
		}
		state, err = readRetirementState(run, dir)
		if err != nil {
			return err
		}
		if _, ok := state.trust[id]; ok || state.certs[id] != nil {
			return fmt.Errorf("Relay retirement incomplete for %s", id)
		}
	}
	if !protected {
		remaining, err := state.candidates(current, history, hints)
		if err != nil {
			return err
		}
		if len(remaining) != 0 {
			return errors.New("Relay inventory changed, retry administrator approval")
		}
	}
	return nil
}
