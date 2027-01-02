//go:build !windows

package devconfig

import (
	"os"
	"strconv"
)

// AccountID names the account running this process: its uid.
func AccountID() (string, error) { return strconv.Itoa(os.Getuid()), nil }
