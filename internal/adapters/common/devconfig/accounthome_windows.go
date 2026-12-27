//go:build windows

package devconfig

import (
	"os"
	"os/user"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// recordedHome is the profile folder of the account in this process's token,
// never %USERPROFILE%.
func recordedHome() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// accountConfigBase is the account's roaming application data folder, from
// Windows' known folders and never from %APPDATA%.
func accountConfigBase(account string) string {
	standard := filepath.Join(account, "AppData", "Roaming")
	if accountHome != "" || managedRoot != "" {
		return standard
	}
	return knownFolder(windows.FOLDERID_RoamingAppData, standard)
}

// ownFolder reports an existing folder. Windows' file modes name no owner, and
// a folder that is not this account's refuses the write that follows.
func ownFolder(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}
