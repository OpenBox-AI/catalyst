//go:build !darwin && !linux

package hookflow

// osProcess is unavailable here: the attended-session check uses the
// environment only (attended_session.go).
var osProcess func(pid int) (parent int, command string, ok bool)

// osExecutable is unavailable here too.
var osExecutable func(pid int) string

// osExecutableImage is unavailable here too.
var osExecutableImage func(pid int) string
