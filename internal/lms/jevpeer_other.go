//go:build !windows && !darwin && !linux

package lms

import "net"

func jevPeerPID(net.Conn) int { return 0 }
