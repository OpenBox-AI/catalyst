//go:build windows

package main

import "errors"

// checkAdminConfirmationHelper: Windows has no confirmation helper; its
// consent window is the approval service's.
func checkAdminConfirmationHelper(string, string) error {
	return errors.New("the confirmation helper is a macOS program")
}
