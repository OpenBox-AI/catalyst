package scanner

import (
	"encoding/binary"
	"fmt"
)

// decodeWindowsPeerPID interprets the ULONG output of SIO_AF_UNIX_GETPEERPID.
func decodeWindowsPeerPID(output [4]byte, reported, expected uint32) (uint32, error) {
	// Some Windows versions fill the PID on success but leave the byte count
	// at zero. The caller zero-initializes the buffer before each ioctl.
	if reported != 0 && reported != uint32(len(output)) {
		return 0, fmt.Errorf("invalid scanner socket peer PID length: Windows reported %d bytes", reported)
	}
	pid := binary.LittleEndian.Uint32(output[:])
	if pid == 0 {
		return 0, fmt.Errorf("missing scanner socket peer PID (Windows reported %d bytes)", reported)
	}
	if expected != 0 && pid != expected {
		return 0, fmt.Errorf("scanner socket belongs to PID %d, expected %d", pid, expected)
	}
	return pid, nil
}
