//go:build !darwin && !windows

package main

import (
	"errors"
	"net"
)

// The service exists only on macOS.
const checkServiceSocket = ""

func checkPeerUID(net.Conn) (int, error) {
	return 0, errors.New("the update service requires macOS")
}

func installCheckService() error { return nil }
func removeCheckService() error  { return nil }
