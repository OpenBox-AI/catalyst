package main

import (
	"errors"

	"golang.org/x/sys/windows"
)

const jevReadFlags = 0

func checkJevSpace(dir string, size int64) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	var available uint64
	if err := windows.GetDiskFreeSpaceEx(p, &available, nil, nil); err != nil {
		return err
	}
	if available < uint64(size*2) {
		return errors.New("not enough disk space to download and install Jev")
	}
	return nil
}
