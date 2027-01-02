//go:build windows

package devconfig

import "golang.org/x/sys/windows"

// AccountID names the account running this process: its security identifier.
func AccountID() (string, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String(), nil
}
