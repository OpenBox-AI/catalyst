//go:build !windows

package providerruntime

import "errors"

// verifyTrust has no Authenticode trust store to ask outside Windows.
func verifyTrust(string) error { return errors.New("Authenticode trust is checked only on Windows") }
