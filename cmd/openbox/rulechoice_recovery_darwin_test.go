//go:build darwin

package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// The installer children in this package must never query the login Keychain.
func init() {
	choiceRecoveryKeychain = func() genKeychain { return newMemKeychain() }
	runChoiceAnchorChild = func(_ activation.AdminPlan, raw []byte) ([]byte, error) {
		var out bytes.Buffer
		err := anchorRuleChoices(bytes.NewReader(raw), &out)
		return out.Bytes(), err
	}
}

type testChoiceRecovery struct {
	w   rulechoice.Witnesses
	err error
}

func (r testChoiceRecovery) ReadWitnesses() (rulechoice.Witnesses, error) { return r.w, r.err }
func (r testChoiceRecovery) LockChoiceWrite() (func(), error)             { return func() {}, nil }

func prepareRuleChoiceUpgrade(t *testing.T) func() {
	t.Helper()
	return prepareRuleChoiceUpgradeStore(t, newMemKeychain())
}

func prepareRuleChoiceUpgradeStore(t *testing.T, kc *memKeychain) func() {
	t.Helper()
	t.Cleanup(approvalsigtest.Use())
	approvalsigtest.Confirmed(t, false)
	t.Cleanup(weakening.SetStore(keychainGenerations{kc: kc}))
	var previous rulechoice.Witnesses
	pin := approvalsig.EncodePublicKey(approvalsigtest.PublicKey)
	return func() {
		sk := otherKey(t)
		t.Helper()
		backend := keychainGenerations{kc: kc}
		doc, err := backend.Read()
		if err != nil {
			t.Fatal(err)
		}
		transfer, err := previous.Export(pin, doc)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(approvalsig.SetSigner(approvalsig.NewEd25519(func() (ed25519.PrivateKey, error) { return sk, nil }, func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil })))
		w, err := transfer.Anchor(backend, randomHex)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(rulechoice.SetRecoveryStore(testChoiceRecovery{w: w}))
		previous = w
		pin = approvalsig.EncodePublicKey(sk.Public().(ed25519.PublicKey))
	}
}

func TestRecoveredEngineKeepsConfirmedFirstChangeReminder(t *testing.T) {
	kc := newMemKeychain()
	rotate := prepareRuleChoiceUpgradeStore(t, kc)
	home := t.TempDir()
	c := rulechoice.Choice{Source: "/repo/rules.yaml", Rule: "repo:scout", TextHash: strings.Repeat("a", 64), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}
	if err := rulechoice.Put(t.Context(), home, c); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		got := rulechoice.Load(home).Resolve(c.Source, c.Rule, c.TextHash, rulechoice.Setting{Mode: "enforcement", Scope: "all"})
		if got.From != "choice" || got.Moment != "first_change" || got.Reconfirm {
			t.Fatalf("scout mode = %+v", got)
		}
	}
	check()
	rotate()
	check()
	rotate()
	check()
	t.Run("missing or damaged handoff", func(t *testing.T) {
		for _, reading := range []testChoiceRecovery{{}, {err: errors.New("damaged manifest")}} {
			restore := rulechoice.SetRecoveryStore(reading)
			defer restore()
			proposal := rulechoice.Setting{Mode: "reminder", Moment: "every_prompt"}
			active := c
			active.Rule = "repo:active"
			if err := rulechoice.Put(t.Context(), home, active); err != nil {
				t.Fatal(err)
			}
			got := rulechoice.Load(home).Resolve(active.Source, active.Rule, active.TextHash, proposal)
			if got.From != "choice" || got.Reconfirm {
				t.Fatalf("active choice depended on old manifest: %+v", got)
			}
			if err := rulechoice.Reset(t.Context(), home, active.Source, active.Rule, active.TextHash, proposal); err != nil {
				t.Fatal(err)
			}
			s := rulechoice.Load(home)
			if got = s.Resolve(active.Source, active.Rule, active.TextHash, proposal); got.From != "proposal" || got.Reconfirm {
				t.Fatalf("active reset depended on old manifest: %+v", got)
			}
			if got = s.Resolve(c.Source, c.Rule, c.TextHash, proposal); got.Mode != "enforcement" || !got.Reconfirm {
				t.Fatalf("lost manifest trusted inherited reminder: %+v", got)
			}
			got = s.Resolve(c.Source, "repo:unknown", c.TextHash, proposal)
			if reading.err == nil && (got.From != "proposal" || got.Reconfirm) || reading.err != nil && (got.From != "conservative" || !got.Reconfirm) {
				t.Fatalf("unknown rule with unavailable manifest: %+v, %v", got, reading.err)
			}
		}
	})
	path := filepath.Join(home, rulechoice.FileName)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := rulechoice.Reset(t.Context(), home, c.Source, c.Rule, c.TextHash, rulechoice.Setting{Mode: "enforcement", Scope: "all"}); err != nil {
		t.Fatal(err)
	}
	if got := rulechoice.Load(home).Resolve(c.Source, c.Rule, c.TextHash, rulechoice.Setting{Mode: "enforcement", Scope: "all"}); got.From != "proposal" || got.Reconfirm {
		t.Fatal(got)
	}
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	failedClosed := func() {
		t.Helper()
		got := rulechoice.Load(home).Resolve(c.Source, c.Rule, c.TextHash, rulechoice.Setting{Mode: "reminder", Moment: "every_prompt"})
		if got.Mode != "enforcement" || !got.Reconfirm {
			t.Fatalf("superseded reminder returned: %+v", got)
		}
	}
	failedClosed()
	if err := removeGenerations(kc); err != nil {
		t.Fatal(err)
	}
	failedClosed()
}

func TestRuleChoiceRecoveryWriteFence(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	installedEngineForTest(t, versionedEngine(version, "development", "installed"))
	writePin(t, testPlan())
	pin, err := readApprovalPin()
	if err != nil {
		t.Fatal(err)
	}
	r := macChoiceRecovery{pin: pin}
	release, err := r.LockChoiceWrite()
	if err != nil {
		t.Fatal(err)
	}
	if unlock, err := lockChoiceDirectory(syscall.LOCK_EX); err == nil {
		unlock()
		t.Fatal("recovery raced an active rule choice")
	}
	release()
	unlock, err := lockChoiceDirectory(syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := r.LockChoiceWrite(); err == nil {
		release()
		t.Fatal("rule write raced active recovery")
	}
	unlock()
	if release, err := (macChoiceRecovery{pin: "stale"}).LockChoiceWrite(); err == nil {
		release()
		t.Fatal("writer with retired authority continued")
	}
}

func TestChoiceManifestBindsInstallerAccount(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	pin := approvalsig.EncodePublicKey(approvalsigtest.PublicKey)
	path, err := choiceManifestPath(pin)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(choiceManifest{Owner: os.Getuid() + 1, Entries: rulechoice.Witnesses{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeManagedFile(path, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := readChoiceManifest(pin, os.Getuid()); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong owner: %v", err)
	}
}

func TestRetiredChoiceRequiresReconfirmation(t *testing.T) {
	kc := newMemKeychain()
	prepareRuleChoiceUpgradeStore(t, kc)
	home := t.TempDir()
	c := rulechoice.Choice{Source: "/repo/rules.yaml", Rule: "repo:scout", TextHash: strings.Repeat("a", 64), Setting: rulechoice.Setting{Mode: "reminder", Moment: "first_change"}}
	if err := rulechoice.Put(t.Context(), home, c); err != nil {
		t.Fatal(err)
	}
	sk := otherKey(t)
	t.Cleanup(approvalsig.SetSigner(approvalsig.NewEd25519(nil, func() (ed25519.PublicKey, error) { return sk.Public().(ed25519.PublicKey), nil })))
	t.Cleanup(rulechoice.SetRecoveryStore(testChoiceRecovery{}))
	s := rulechoice.Load(home)
	proposal := rulechoice.Setting{Mode: "reminder", Moment: "every_prompt"}
	if got := s.Resolve(c.Source, c.Rule, c.TextHash, proposal); got.From != "conservative" || !got.Reconfirm || got.Mode != "enforcement" {
		t.Fatal(got)
	}
	if got := s.Resolve(c.Source, "repo:another", c.TextHash, proposal); got.From != "proposal" || got.Reconfirm {
		t.Fatal(got)
	}
}

func TestMalformedChoiceManifestIsRejected(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	r := macChoiceRecovery{pin: approvalsig.EncodePublicKey(approvalsigtest.PublicKey)}
	if w, err := r.ReadWitnesses(); err != nil || w != nil {
		t.Fatalf("clean install: %v, %v", w, err)
	}
	path, err := choiceManifestPath(r.pin)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeManagedFile(path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadWitnesses(); err == nil {
		t.Fatal("damaged manifest accepted")
	}
}
