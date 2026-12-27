package providerruntime

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"debug/pe"
	"encoding/binary"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// signedPE writes a minimal PE for machine whose certificate table holds sig
// (a PKCS #7 SignedData) the way Authenticode lays it out; nil sig leaves it
// unsigned.
func signedPE(t *testing.T, machine uint16, sig []byte) string {
	t.Helper()
	opt := pe.OptionalHeader64{Magic: 0x20b, NumberOfRvaAndSizes: 16}
	header := pe.FileHeader{Machine: machine, SizeOfOptionalHeader: uint16(binary.Size(opt))}
	var cert []byte
	if sig != nil {
		cert = append(make([]byte, 8), sig...)
		for len(cert)%8 != 0 {
			cert = append(cert, 0)
		}
		binary.LittleEndian.PutUint32(cert, uint32(len(cert)))
		binary.LittleEndian.PutUint16(cert[4:], 0x0200)
		binary.LittleEndian.PutUint16(cert[6:], 0x0002)
		at := 64 + 4 + binary.Size(header) + binary.Size(opt)
		opt.DataDirectory[pe.IMAGE_DIRECTORY_ENTRY_SECURITY] = pe.DataDirectory{VirtualAddress: uint32(at), Size: uint32(len(cert))}
	}
	var b bytes.Buffer
	dos := make([]byte, 64)
	copy(dos, "MZ")
	binary.LittleEndian.PutUint32(dos[0x3c:], 64)
	b.Write(dos)
	b.WriteString("PE\x00\x00")
	if err := binary.Write(&b, binary.LittleEndian, header); err != nil {
		t.Fatal(err)
	}
	if err := binary.Write(&b, binary.LittleEndian, opt); err != nil {
		t.Fatal(err)
	}
	b.Write(cert)
	path := filepath.Join(t.TempDir(), "agent.exe")
	if err := os.WriteFile(path, b.Bytes(), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func embeddedManifest(t *testing.T, target string) Manifest {
	t.Helper()
	data, err := os.ReadFile("manifests/" + target + ".json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := Load(target, digest(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "authenticode", name+".p7s"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// The fixtures are the certificate tables of the pinned Windows releases.
func TestSignedDataSignerReadsTheVendorsPublisher(t *testing.T) {
	for name, want := range map[string]string{"claude": "Anthropic, PBC", "codex": "OpenAI OpCo, LLC", "muse": "Meta Platforms, Inc."} {
		if got, err := signedDataSigner(fixture(t, name)); err != nil || got != want {
			t.Errorf("%s signer = %q, %v; want %q", name, got, err, want)
		}
	}
	if _, err := signedDataSigner([]byte("not a signature")); err == nil {
		t.Error("garbage parsed as a signature")
	}
}

// Every embedded manifest pins the publisher the release itself carries.
func TestWindowsManifestsPinEachReleasesPublisher(t *testing.T) {
	for _, target := range []string{"x86_64-pc-windows-msvc", "aarch64-pc-windows-msvc"} {
		m := embeddedManifest(t, target)
		for name, rec := range m.Providers {
			want, _ := signedDataSigner(fixture(t, name))
			if rec.SignerPin(target) != want || want == "" {
				t.Errorf("%s %s pins %q, release is signed by %q", target, name, rec.SignerPin(target), want)
			}
		}
	}
	for _, target := range []string{"x86_64-apple-darwin", "aarch64-apple-darwin"} {
		for name, rec := range embeddedManifest(t, target).Providers {
			if rec.Source.WindowsPublisher != "" || rec.SignerPin(target) != rec.Source.MacOSTeam {
				t.Errorf("%s %s pin = %q", target, name, rec.SignerPin(target))
			}
		}
	}
}

// certificateNamed is a self-signed certificate with this common name.
func certificateNamed(t *testing.T, name string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestVerifyExecutableOnWindowsNeedsTheMachineThePublisherAndTrust(t *testing.T) {
	old := winVerifyTrust
	t.Cleanup(func() { winVerifyTrust = old })
	var trusted error
	verified := certificateNamed(t, "Anthropic, PBC")
	calls := 0
	winVerifyTrust = func(string) ([]byte, error) { calls++; return verified, trusted }
	rec := Record{Source: Source{WindowsPublisher: "Anthropic, PBC"}}
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		target  string
		machine uint16
		sig     []byte
		trust   error
		want    error
	}{
		{"signed x64", "x86_64-pc-windows-msvc", pe.IMAGE_FILE_MACHINE_AMD64, fixture(t, "claude"), nil, nil},
		{"signed arm64", "aarch64-pc-windows-msvc", pe.IMAGE_FILE_MACHINE_ARM64, fixture(t, "claude"), nil, nil},
		{"other architecture", "aarch64-pc-windows-msvc", pe.IMAGE_FILE_MACHINE_AMD64, fixture(t, "claude"), nil, ErrNotNativeExecutable},
		{"other publisher", "x86_64-pc-windows-msvc", pe.IMAGE_FILE_MACHINE_AMD64, fixture(t, "codex"), nil, ErrWrongSigner},
		{"unsigned", "x86_64-pc-windows-msvc", pe.IMAGE_FILE_MACHINE_AMD64, nil, nil, ErrWrongSigner},
		{"untrusted or altered", "x86_64-pc-windows-msvc", pe.IMAGE_FILE_MACHINE_AMD64, fixture(t, "claude"), errors.New("TRUST_E_BAD_DIGEST"), ErrWrongSigner},
	} {
		trusted = c.trust
		if err := VerifyExecutable(ctx, signedPE(t, c.machine, c.sig), c.target, rec); !errors.Is(err, c.want) && err != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
	// The name in the file says one publisher; the certificate Windows checked is
	// another's, unnamed or unreadable. Windows' answer decides.
	good := signedPE(t, pe.IMAGE_FILE_MACHINE_AMD64, fixture(t, "claude"))
	trusted = nil
	for name, der := range map[string][]byte{
		"another publisher": certificateNamed(t, "Someone Else, Inc."),
		"no name":           certificateNamed(t, ""),
		"not a certificate": []byte("x"),
		"none":              nil,
	} {
		verified = der
		if err := VerifyExecutable(ctx, good, "x86_64-pc-windows-msvc", rec); err != ErrWrongSigner {
			t.Errorf("Windows verified %s: %v, want %v", name, err, ErrWrongSigner)
		}
	}
	script := filepath.Join(t.TempDir(), "claude.cmd")
	if err := os.WriteFile(script, []byte("@echo 9.9.9\r\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExecutable(ctx, script, "x86_64-pc-windows-msvc", rec); err != ErrNotNativeExecutable {
		t.Errorf("script = %v", err)
	}
	if err := VerifyExecutable(ctx, script, "x86_64-pc-windows-msvc", Record{}); err != ErrNoSignerPin {
		t.Errorf("no pin = %v", err)
	}
	// The pin is compared before Windows is asked, so a mismatch costs nothing.
	calls = 0
	_ = VerifyExecutable(ctx, signedPE(t, pe.IMAGE_FILE_MACHINE_AMD64, fixture(t, "muse")), "x86_64-pc-windows-msvc", rec)
	if calls != 0 {
		t.Error("asked Windows to trust a file signed by someone else")
	}
}

func TestVerifyExecutableOnMacRefusesScriptsAndOtherSigners(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS code signing")
	}
	target := Target(runtime.GOOS, runtime.GOARCH)
	rec := Record{Source: Source{MacOSTeam: "Q6L2SF6YDW"}}
	script := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 9.9.9\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := VerifyExecutable(context.Background(), script, target, rec); err != ErrNotNativeExecutable {
		t.Fatalf("script = %v", err)
	}
	// An Apple platform binary (universal) is native but carries no developer team.
	if err := VerifyExecutable(context.Background(), "/bin/ls", target, rec); err != ErrWrongSigner {
		t.Fatalf("/bin/ls = %v", err)
	}
	if err := VerifyExecutable(context.Background(), "/bin/ls", target, Record{}); err != ErrNoSignerPin {
		t.Fatalf("no pinned team = %v", err)
	}
}

func TestChatGPTCodexRequiresTeamAndIdentifier(t *testing.T) {
	const publisher = `anchor apple generic and certificate leaf[subject.OU] = "TESTTEAM"`
	if got := signingRequirement(ChatGPTCodexPath, "TESTTEAM"); got != publisher+` and identifier "codex"` {
		t.Fatalf("ChatGPT signing requirement = %q", got)
	}
	if got := signingRequirement("/usr/local/bin/codex", "TESTTEAM"); got != publisher {
		t.Fatalf("standalone signing requirement = %q", got)
	}
}
