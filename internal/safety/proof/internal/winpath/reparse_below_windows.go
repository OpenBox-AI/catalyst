// Copyright 2026 Cisco Systems, Inc. and its affiliates
// SPDX-License-Identifier: Apache-2.0
// Modified by OpenBox AI in 2026: adapted for Catalyst.

//go:build windows

package winpath

import (
	"errors"

	"golang.org/x/sys/windows"
)

func finalPathByHandle(handle windows.Handle) (string, error) {
	size := uint32(windows.MAX_PATH)
	for {
		buf := make([]uint16, size)
		n, err := windows.GetFinalPathNameByHandle(handle, &buf[0], size, 0)
		if err != nil {
			return "", err
		}
		switch {
		case n == 0:
			return "", errors.New("final path is empty")
		case n < size:
			return windows.UTF16ToString(buf[:n]), nil
		case n > windows.MAX_LONG_PATH:
			return "", errors.New("final path exceeds the Windows path limit")
		}
		// n is the size the path needs, its terminating NUL included.
		size = n
	}
}
