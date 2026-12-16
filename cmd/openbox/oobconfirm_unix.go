//go:build !windows

package main

import (
	"fmt"
	"os"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// checkAdminConfirmationHelper requires the confirmation helper at helper to
// be a regular file root owns and alone can write, in dir, a folder that
// with every folder above it only root can change: then no process of the
// developer's account can replace it between its signature check and its
// run.
func checkAdminConfirmationHelper(dir, helper string) error {
	if _, err := os.Lstat(dir); err != nil {
		return err
	}
	if err := checkAdminDirChain(dir, false); err != nil {
		return err
	}
	fi, err := os.Lstat(helper)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", helper)
	}
	return devconfig.CheckAdminFileInfo(helper, fi)
}
