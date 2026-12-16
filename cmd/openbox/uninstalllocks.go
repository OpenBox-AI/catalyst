package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

type uninstallLock struct {
	path    string
	release func()
}

func (a *app) trackUninstallLock(args []string, path string, release func()) func() {
	if runtime.GOOS != "windows" || len(args) == 0 || args[0] != "uninstall" {
		return release
	}
	once := sync.OnceFunc(release)
	a.uninstallLocks = append(a.uninstallLocks, uninstallLock{path, once})
	return once
}

// Windows refuses to unlink our own open locks. Remove the data under the
// locks first. After unlocking, remove only the named lock files and empty
// directories. A concurrent writer's new files cannot be swept up here.
func (a *app) removeLockedWindowsHome(st *uninstallState, home string, retained ...string) error {
	keep := append([]string(nil), retained...)
	for _, lock := range a.uninstallLocks {
		keep = append(keep, lock.path)
	}
	if st.finopsRelease != nil {
		keep = append(keep, st.finopsLeasePath)
	}
	if err := removeAllExcept(home, keep...); err != nil {
		return err
	}
	remove := func(path string) error {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if st.finopsRelease != nil {
		st.finopsRelease()
		st.finopsRelease = nil
		if err := remove(st.finopsLeasePath); err != nil {
			return err
		}
		if err := remove(filepath.Dir(st.finopsLeasePath)); err != nil {
			return err
		}
	}
	for i := len(a.uninstallLocks) - 1; i >= 0; i-- {
		lock := a.uninstallLocks[i]
		lock.release()
		if err := remove(lock.path); err != nil {
			return err
		}
	}
	if len(retained) > 0 {
		return nil
	}
	return remove(home)
}
