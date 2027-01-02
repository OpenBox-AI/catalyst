package main

import "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"

// A development build is matched by its exact hash in the Keychain, so each
// rebuild would lose the credentials. It keeps them as they are.
func platformCredentialKey() func() ([]byte, error) {
	if approvalKeyStoreForTest != "" || !devconfig.ReleaseBuild() {
		return nil
	}
	return credentialKeyFrom(readApprovalPinKey, platformKeyStore)
}

// A development build keeps the local store plain for the same reason.
func platformStoreKey() func() ([]byte, error) {
	if approvalKeyStoreForTest != "" || !devconfig.ReleaseBuild() {
		return nil
	}
	return storeKeyFrom(readApprovalPinKey, platformKeyStore)
}
