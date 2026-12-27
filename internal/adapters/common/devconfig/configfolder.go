package devconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
)

// configFolderRecord is the file in the OpenBox home that names the per-user
// config folder this account's CLI, commit hook and lanes use, where it is
// not the standard one. XDG_CONFIG_HOME decides it for them, but a managed
// hook cannot take it from there: a project can set that variable too.
const configFolderRecord = "config-dir"

// ConfigFolderRecordPath is that file; `uninstall` removes it by name.
func ConfigFolderRecordPath() (string, error) {
	home, err := Home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, configFolderRecord), nil
}

// RecordConfigFolder writes the record at enrollment, or removes one that no
// longer applies. Only Linux has a variable for the folder.
func RecordConfigFolder() error {
	if runtime.GOOS != "linux" {
		return nil
	}
	account, err := AccountHome()
	if err != nil {
		return nil // no standard folder to differ from; a hook is not pinned here
	}
	return recordConfigFolder(userConfigDir(), accountConfigBase(account))
}

func recordConfigFolder(base, standard string) error {
	path, err := ConfigFolderRecordPath()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) == filepath.Clean(standard) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if _, err := ensureHome(); err != nil {
		return err
	}
	return atomicfile.Write(path, []byte(filepath.Clean(base)+"\n"), 0o600)
}

// recordedConfigFolder is the folder home's record names, "" when there is
// none or it is not this account's own folder.
func recordedConfigFolder(home string) string {
	raw, err := ReadRegular(filepath.Join(home, configFolderRecord), 4096)
	if err != nil {
		return ""
	}
	base := strings.TrimSpace(string(raw))
	if !filepath.IsAbs(base) || !ownFolder(base) {
		return ""
	}
	return base
}

// SuppliedConfigDir is OpenBox's folder under the config folder a pinned hook
// was started with, when that is another one than the hook uses and no record
// says which is right; "" otherwise. A machine upgraded without enrolling
// again can hold a halted session there. It can only add a halt: a project
// can point it anywhere.
func SuppliedConfigDir() string { return accountPin.suppliedConfigDir }

// OwnSuppliedConfigDir is SuppliedConfigDir when that folder already exists
// and belongs to this account, so a halt may be written there as well.
func OwnSuppliedConfigDir() string {
	if dir := SuppliedConfigDir(); dir != "" && ownFolder(dir) {
		return dir
	}
	return ""
}
