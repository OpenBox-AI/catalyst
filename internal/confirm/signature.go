// Package confirm verifies the signed protected-change helper before execution.
package confirm

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

const Binary = "openbox-confirm"

var TeamID, HelperCDHash string
var teamIDShape = regexp.MustCompile("^[A-Z0-9]{10}$")
var cdhashShape = regexp.MustCompile("^[0-9a-f]{40}$")

func TeamIDLinked() bool { return teamIDShape.MatchString(TeamID) }

// PinnedIdentityLinked reports whether this build can authenticate its
// confirmation helper by signing team or an exact development-build hash.
func PinnedIdentityLinked() bool {
	_, ok := pinnedRequirement(TeamID, HelperCDHash)
	return ok
}

var ErrHelperNotPinned = errors.New("this build has no signing team or pinned confirmation helper")

func pinnedRequirement(teamID, cdhash string) (req string, ok bool) {
	if teamIDShape.MatchString(teamID) {
		return teamRequirement("ai.openbox.confirm", teamID), true
	}
	if cdhashShape.MatchString(cdhash) {
		return cdhashRequirement(cdhash), true
	}
	return "", false
}

func VerifyPinned(ctx context.Context, path string) error {
	req, ok := pinnedRequirement(TeamID, HelperCDHash)
	if !ok {
		return ErrHelperNotPinned
	}
	if _, stderr, err := ExecCodesign(ctx, "--verify", "--strict", "-R="+req, path); err != nil {
		return fmt.Errorf("signature check of %s failed: %w%s", path, err, detail(stderr))
	}
	return nil
}

// codesignPath is absolute so a PATH entry cannot stand in for it.
const codesignPath = "/usr/bin/codesign"

// VaultBinary is the vault's native helper: the only program that reads or writes the vault's
// secrets in the Keychain, each time after the system's authentication prompt. The desktop
// bundle carries it in Contents/Resources.
const VaultBinary = "openbox-vault"

// VaultHelperCDHash pins a development build's vault helper, as HelperCDHash does the
// confirmation helper's; a release pins it by TeamID under VaultIdentifier.
var VaultHelperCDHash string

// VaultIdentifier is the vault helper's signing identifier.
const VaultIdentifier = "ai.openbox.vault"

// VaultHelperPinned reports whether this build can authenticate its vault helper.
func VaultHelperPinned() bool {
	_, ok := vaultRequirement(TeamID, VaultHelperCDHash)
	return ok
}

func vaultRequirement(teamID, cdhash string) (string, bool) {
	if teamIDShape.MatchString(teamID) {
		return teamRequirement(VaultIdentifier, teamID), true
	}
	if cdhashShape.MatchString(cdhash) {
		return cdhashRequirement(cdhash), true
	}
	return "", false
}

// VerifyVaultHelper proves the helper at path is the one this build links.
func VerifyVaultHelper(ctx context.Context, path string) error {
	req, ok := vaultRequirement(TeamID, VaultHelperCDHash)
	if !ok {
		return ErrHelperNotPinned
	}
	if _, stderr, err := ExecCodesign(ctx, "--verify", "--strict", "-R="+req, path); err != nil {
		return fmt.Errorf("signature check of %s failed: %w%s", path, err, detail(stderr))
	}
	return nil
}
