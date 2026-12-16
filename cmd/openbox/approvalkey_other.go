//go:build !darwin && !windows

package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
)

func desktopApprovalUpdateOps(string) ([]activation.AdminOp, error) {
	return nil, errors.New("Desktop engine updates are unavailable on this system")
}

func checkDesktopApprovalIdentity(string) error {
	return errors.New("Desktop engine updates are unavailable on this system")
}

// On a system with no protected key store the private key is a 0600 file in
// the OpenBox home and its public key sits beside it. The agent runs as the
// same account, so only self-protection (which refuses a command that reads
// the OpenBox home) stands between it and the key: approvals here are no
// stronger than before they were signed. There is no system confirmation
// prompt either, so a lasting reply is recorded as typed (confirmWeakening's
// rule off macOS).

func platformKeyStore() secretStore {
	if approvalKeyStoreForTest != "" {
		return testFileStore()
	}
	return fileKeyStore{dir: filepath.Join(openboxHomeOrTemp(), "approval-keys")}
}

// platformLocalPin is the public key file beside the key.
func platformLocalPin() localPin {
	if approvalKeyStoreForTest != "" {
		return testLocalPin()
	}
	return localPin{path: filepath.Join(openboxHomeOrTemp(), "approval.pub")}
}

func platformApprovalSigner() approvalsig.Signer { return storeSigner(platformLocalPin().Read) }

func platformApprovalInstallOps(string) ([]activation.AdminOp, error) {
	if err := provisionLocal(keyStoreFn(), platformLocalPin()); err != nil {
		return nil, fmt.Errorf("cannot set up the approval key: %w", err)
	}
	return nil, nil
}

func platformApplyApprovalOp(op activation.AdminOp, _ activation.AdminPlan) (string, string, error) {
	err := fmt.Errorf("%s does not apply on this system", op.Kind)
	return "failed", err.Error(), err
}

func platformApprovalOpConfirmed(op activation.AdminOp) (bool, string) {
	return false, op.Kind + " does not apply on this system"
}

func platformApprovalRemoval() ([]activation.AdminOp, error) {
	return nil, removeLocal(keyStoreFn(), platformLocalPin())
}

func platformApprovalKeyCommand(string, io.Writer) error {
	return errors.New("the approval key is set up by `openbox init` on this system")
}

// approvalPublicKey is this machine's approval public key, as the Team Vault enrols it.
func approvalPublicKey() (ed25519.PublicKey, error) { return platformLocalPin().Read() }
