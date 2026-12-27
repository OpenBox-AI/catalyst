package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

func retirementFixture(t *testing.T, key *ecdsa.PrivateKey, serial int64, name string) *x509.Certificate {
	t.Helper()
	if key == nil {
		var err error
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: name, Organization: []string{"OpenBox"}}, NotBefore: time.Unix(0, 0), NotAfter: time.Unix(10000, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRelayRetirement(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	old := retirementFixture(t, key, 1, activation.CACommonName)
	reissue := retirementFixture(t, key, 2, activation.CACommonName)
	other := retirementFixture(t, nil, 3, "Other")
	current := retirementFixture(t, nil, 4, activation.CACommonName)
	alias := retirementFixture(t, key, 5, "Other")
	for _, scenario := range []string{"retire", "cancel", "changed", "residual", "lost-ack", "orphan", "alias", "duplicate", "missing-export", "protected"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			history := filepath.Join(dir, "retired.pem")
			certs := []*x509.Certificate{old, reissue, other, current}
			trusted := slices.Clone(certs)
			switch scenario {
			case "orphan":
				certs = certs[1:]
			case "alias":
				certs = append(certs, alias)
			case "duplicate":
				certs = append(certs, old)
			}
			prompts, writes := 0, 0
			run := func(bin string, args ...string) ([]byte, error) {
				if bin == "/usr/bin/osascript" {
					prompts++
					if len(args) != 3 || args[1] != retirementPrompt || !strings.Contains(args[2], relayKeyID(old)) || (!strings.Contains(args[2], relayRootID(old)) && !strings.Contains(args[2], relayRootID(reissue))) {
						t.Fatalf("unexpected consent %q", args)
					}
					if scenario == "cancel" {
						return nil, errors.New("denied")
					}
					if scenario == "changed" {
						certs = append(certs, alias)
					}
					return nil, nil
				}
				if bin != retirementSecurity {
					t.Fatal(bin)
				}
				switch args[0] {
				case "find-certificate":
					var buf bytes.Buffer
					for _, c := range certs {
						if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}); err != nil {
							t.Fatal(err)
						}
					}
					return buf.Bytes(), nil
				case "trust-settings-export":
					if scenario == "missing-export" {
						return nil, nil
					}
					var entries strings.Builder
					for _, c := range trusted {
						fmt.Fprintf(&entries, "<key>%s</key><dict><key>issuerName</key><data>%s</data></dict>", relayTrustID(c), base64.StdEncoding.EncodeToString(c.RawIssuer))
					}
					return nil, os.WriteFile(args[2], []byte("<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict>"+entries.String()+"</dict></dict></plist>"), 0600)
				case "remove-trusted-cert":
					writes++
					data, err := os.ReadFile(args[2])
					if err != nil {
						t.Fatal(err)
					}
					parsed, err := relayCertificates(data)
					if err != nil || len(parsed) != 1 || args[1] != "-d" {
						t.Fatal("invalid trust removal")
					}
					if scenario != "residual" {
						trusted = slices.DeleteFunc(trusted, parsed[0].Equal)
					}
					if scenario == "lost-ack" && writes == 1 {
						return nil, errors.New("interrupted")
					}
					return nil, nil
				case "delete-certificate":
					writes++
					if args[1] != "-Z" || args[3] != retirementKeychain {
						t.Fatal(args)
					}
					certs = slices.DeleteFunc(certs, func(c *x509.Certificate) bool { return relayRootID(c) == args[2] })
					return nil, nil
				}
				t.Fatal(args)
				return nil, nil
			}
			apply := func(record []*x509.Certificate) error {
				save := func(data []byte) error { return os.WriteFile(history, data, 0600) }
				return applyRetirement(run, dir, save, current, record, nil, 501, scenario == "protected")
			}
			err := apply(nil)
			switch scenario {
			case "protected":
				if err != nil || prompts != 0 || !slices.Equal(certs, []*x509.Certificate{old, reissue, other}) || !slices.Equal(certs, trusted) {
					t.Fatalf("protected retirement: %v", err)
				}
				return
			case "lost-ack", "retire":
				if (err != nil) != (scenario == "lost-ack") {
					t.Fatal(err)
				}
				for range 2 {
					saved, err := os.ReadFile(history)
					if err != nil {
						t.Fatal(err)
					}
					roots, err := relayCertificates(saved)
					if err != nil {
						t.Fatal(err)
					}
					if err = apply(roots); err != nil {
						t.Fatal(err)
					}
				}
				if !slices.Equal(certs, []*x509.Certificate{other, current}) || !slices.Equal(certs, trusted) || writes != 4 || prompts != map[bool]int{true: 3, false: 2}[scenario == "lost-ack"] {
					t.Fatalf("unexpected retirement %d writes, %d prompts", writes, prompts)
				}
			case "residual":
				if err == nil || writes != 1 || len(certs) != 4 {
					t.Fatalf("failed to stop on residual trust: %v", err)
				}
			default:
				if err == nil || writes != 0 {
					t.Fatalf("unsafe retirement: %v, %d writes", err, writes)
				}
			}
		})
	}
}

// trustInventory is a synthetic System keychain and administrator trust domain.
// lose makes that many removals succeed without an acknowledgement.
type trustInventory struct {
	certs, trusted []*x509.Certificate
	writes, lose   int
}

func (inv *trustInventory) run(bin string, args ...string) ([]byte, error) {
	if bin == "/usr/bin/osascript" {
		return nil, nil
	}
	switch args[0] {
	case "find-certificate":
		var buf bytes.Buffer
		for _, c := range inv.certs {
			if err := pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: c.Raw}); err != nil {
				return nil, err
			}
		}
		return buf.Bytes(), nil
	case "trust-settings-export":
		var entries strings.Builder
		for _, c := range inv.trusted {
			fmt.Fprintf(&entries, "<key>%s</key><dict><key>issuerName</key><data>%s</data></dict>", relayTrustID(c), base64.StdEncoding.EncodeToString(c.RawIssuer))
		}
		return nil, os.WriteFile(args[2], []byte("<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict>"+entries.String()+"</dict></dict></plist>"), 0600)
	case "remove-trusted-cert":
		inv.writes++
		raw, err := os.ReadFile(args[2])
		if err != nil {
			return nil, err
		}
		parsed, err := relayCertificates(raw)
		if err != nil {
			return nil, err
		}
		inv.trusted = slices.DeleteFunc(inv.trusted, parsed[0].Equal)
		if inv.lose > 0 {
			inv.lose--
			return nil, errors.New("interrupted")
		}
		return nil, nil
	case "delete-certificate":
		inv.writes++
		inv.certs = slices.DeleteFunc(inv.certs, func(c *x509.Certificate) bool { return relayRootID(c) == args[2] })
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected command %q", args)
}

func TestRelayTrustReviewNamesEveryEntry(t *testing.T) {
	recorded := retirementFixture(t, nil, 1, activation.CACommonName)
	hinted := retirementFixture(t, nil, 2, "Renamed")
	named := retirementFixture(t, nil, 3, activation.CACommonName)
	lookalike := retirementFixture(t, nil, 4, activation.CACommonName+" lookalike")
	unrelated := retirementFixture(t, nil, 5, "Corporate")
	inv := &trustInventory{certs: []*x509.Certificate{unrelated}, trusted: []*x509.Certificate{recorded, hinted, named, lookalike, unrelated}}
	state, err := readRetirementState(inv.run, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = state.candidates(nil, []*x509.Certificate{recorded}, []string{relayTrustID(hinted)})
	if err == nil {
		t.Fatal("orphaned trust passed the safety check")
	}
	for c, evidence := range map[*x509.Certificate]string{
		recorded:  "in the protected Relay history",
		hinted:    "listed in this account's OpenBox record, ownership not confirmed",
		named:     "only the issuer name matches, ownership not confirmed",
		lookalike: "only the issuer name matches, ownership not confirmed",
	} {
		if want := relayTrustID(c) + " (" + evidence + ")"; !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	if strings.Contains(err.Error(), relayTrustID(unrelated)) {
		t.Errorf("named an unrelated root: %v", err)
	}
	for range 10 {
		if _, again := state.candidates(nil, []*x509.Certificate{recorded}, []string{relayTrustID(hinted)}); again == nil || again.Error() != err.Error() {
			t.Fatalf("the list changes between runs: %v, then %v", err, again)
		}
	}
}

func TestRelayUserTrustReviewNamesEveryEntry(t *testing.T) {
	err := relayUserTrustReview(map[string][]byte{"AA": []byte(activation.CACommonName), "BB": []byte(activation.CACommonName), "CC": []byte("Corporate")})
	if err == nil || !strings.Contains(err.Error(), "AA") || !strings.Contains(err.Error(), "BB") || strings.Contains(err.Error(), "CC") {
		t.Fatalf("user trust review: %v", err)
	}
	if err = relayUserTrustReview(map[string][]byte{"CC": []byte("Corporate")}); err != nil {
		t.Fatalf("unrelated user trust blocked cleanup: %v", err)
	}
}

// The administrator resolves the entries one at a time. Nothing is changed
// until the last is gone, then an interrupted retirement still converges.
func TestRelayRetirementConvergesAfterAdministratorReview(t *testing.T) {
	first := retirementFixture(t, nil, 1, activation.CACommonName)
	second := retirementFixture(t, nil, 2, activation.CACommonName)
	old := retirementFixture(t, nil, 3, activation.CACommonName)
	unrelated := retirementFixture(t, nil, 4, "Corporate")
	inv := &trustInventory{certs: []*x509.Certificate{old, unrelated}, trusted: []*x509.Certificate{first, second, old, unrelated}, lose: 1}
	var history []*x509.Certificate
	save := func(data []byte) (err error) { history, err = relayCertificates(data); return err }
	apply := func() error {
		return applyRetirement(inv.run, t.TempDir(), save, nil, history, nil, 501, false)
	}
	for _, orphan := range []*x509.Certificate{first, second} {
		if err := apply(); err == nil || !strings.Contains(err.Error(), relayTrustID(orphan)) || inv.writes != 0 {
			t.Fatalf("unresolved trust: %v, %d writes", err, inv.writes)
		}
		inv.trusted = slices.DeleteFunc(inv.trusted, orphan.Equal)
	}
	if err := apply(); err == nil || len(history) != 1 {
		t.Fatalf("interrupted retirement kept %d record(s): %v", len(history), err)
	}
	for range 2 {
		if err := apply(); err != nil {
			t.Fatal(err)
		}
	}
	if want := []*x509.Certificate{unrelated}; !slices.Equal(inv.certs, want) || !slices.Equal(inv.trusted, want) {
		t.Fatalf("left %d certificates and %d trust entries", len(inv.certs), len(inv.trusted))
	}
}
