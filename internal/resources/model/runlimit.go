package model

import (
	"strconv"
	"strings"
)

// Where an agent's shell reads how many processes a command may add, below the lane's
// directory. The lane writes RunLimitFile while it runs; 0 or no file means no limit. A hook
// writes <session>.trial for one command that gets another number.
const (
	RunLimitDir  = "run-limits"
	RunLimitFile = "allowance"
)

// RunMarker is the marker of the command whose shell has this PID.
func RunMarker(session string, pid int) string { return session + "." + strconv.Itoa(pid) }

// MarkerSession is the session a marker names.
func MarkerSession(marker string) string {
	if i := strings.LastIndexByte(marker, '.'); i > 0 {
		return marker[:i]
	}
	return marker
}
