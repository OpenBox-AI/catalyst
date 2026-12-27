//go:build !windows

package providerruntime

import "errors"

// verifyTrust has no Authenticode trust store to ask outside Windows.
func verifyTrust(string) ([]byte, error) {
	return nil, errors.New("Authenticode trust is checked only on Windows")
}
