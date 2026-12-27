package providerruntime

import (
	"context"
	"crypto/x509"
	"debug/macho"
	"debug/pe"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Why VerifyExecutable refused an executable the developer installed.
var (
	ErrNotNativeExecutable = errors.New("not a native executable for this machine")
	ErrWrongSigner         = errors.New("not signed by the publisher OpenBox pins")
	ErrNoSignerPin         = errors.New("no publisher is pinned for this agent on this platform")
)

// SignerPin is who must have signed an install of this agent on target: the
// Apple Developer ID team on macOS, the Authenticode publisher on Windows.
func (r Record) SignerPin(target string) string {
	if windowsTarget(target) {
		return r.Source.WindowsPublisher
	}
	return r.Source.MacOSTeam
}

func windowsTarget(target string) bool { return strings.Contains(target, "-windows-") }

// VerifyExecutable checks an executable OpenBox did not download, without
// running it: it must be a native executable for target, signed by the
// record's pinned publisher. macOS accepts thin and universal binaries and
// asks codesign to check the pinned team; Windows requires a trusted
// Authenticode signature whose signer is the pinned publisher.
func VerifyExecutable(ctx context.Context, path, target string, rec Record) error {
	pin := rec.SignerPin(target)
	if pin == "" {
		return ErrNoSignerPin
	}
	if windowsTarget(target) {
		return verifyWindowsExecutable(path, target, pin)
	}
	if !machOFor(path, target) {
		return ErrNotNativeExecutable
	}
	if err := codesign(ctx, path, pin); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrWrongSigner
	}
	return nil
}

func machOFor(path, target string) bool {
	want := macho.CpuAmd64
	if strings.HasPrefix(target, "aarch64-") {
		want = macho.CpuArm64
	}
	if bin, err := macho.Open(path); err == nil {
		defer bin.Close()
		return bin.Cpu == want
	}
	fat, err := macho.OpenFat(path)
	if err != nil {
		return false
	}
	defer fat.Close()
	for _, arch := range fat.Arches {
		if arch.Cpu == want {
			return true
		}
	}
	return false
}

// ChatGPTCodexPath is the only app-bundle CLI eligible for installed discovery.
const ChatGPTCodexPath = "/Applications/ChatGPT.app/Contents/Resources/codex-cli/CodexCLI.app/Contents/MacOS/codex"

func signingRequirement(path, team string) string {
	requirement := fmt.Sprintf("anchor apple generic and certificate leaf[subject.OU] = %q", team)
	if path == ChatGPTCodexPath {
		requirement += ` and identifier "codex"`
	}
	return requirement
}

// codesign checks a strict signature by an Apple Developer ID team.
func codesign(ctx context.Context, path, team string) error {
	requirement := signingRequirement(path, team)
	return exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "-R="+requirement, path).Run()
}

func peMachineFor(machine uint16, target string) bool {
	if strings.HasPrefix(target, "aarch64-") {
		return machine == pe.IMAGE_FILE_MACHINE_ARM64
	}
	return machine == pe.IMAGE_FILE_MACHINE_AMD64
}

// winVerifyTrust asks Windows whether the file's Authenticode signature is
// intact and chains to a trusted root, and returns the certificate it verified.
// That certificate decides who the publisher is; authenticodeSigner's own read
// of the file only refuses another publisher's file early. Tests replace it off
// Windows.
var winVerifyTrust = verifyTrust

func verifyWindowsExecutable(path, target, publisher string) error {
	f, err := os.Open(path)
	if err != nil {
		return ErrNotNativeExecutable
	}
	defer f.Close()
	bin, err := pe.NewFile(f)
	if err != nil || !peMachineFor(bin.Machine, target) {
		return ErrNotNativeExecutable
	}
	signer, err := authenticodeSigner(f, bin)
	if err != nil || signer != publisher {
		return ErrWrongSigner
	}
	der, err := winVerifyTrust(path)
	if err != nil {
		return ErrWrongSigner
	}
	verified, err := x509.ParseCertificate(der)
	if err != nil || verified.Subject.CommonName != publisher {
		return ErrWrongSigner
	}
	return nil
}
