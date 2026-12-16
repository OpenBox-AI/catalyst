package sysinfo

// AppCaller reports whether pid is the OpenBox app. There is no OpenBox app on Linux, and a
// binary's name proves nothing there, so no caller is.
func AppCaller(procs map[int]*Proc, pid int) bool { return false }
