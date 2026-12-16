package hookflow

import (
	"os"
	"strconv"
	"strings"
)

// osProcess reads a process's parent and kernel command name (comm, the
// executable's base name cut to 15 bytes) from /proc/<pid>/stat.
var osProcess = readProcess

func readProcess(pid int) (parent int, command string, ok bool) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, "", false
	}
	// The command is in parentheses and may itself hold spaces and ')'.
	stat := string(data)
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return 0, "", false
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 2 {
		return 0, "", false
	}
	parent, err = strconv.Atoi(fields[1]) // ppid, field 4
	if err != nil {
		return 0, "", false
	}
	return parent, stat[open+1 : end], true
}

// osExecutable reads the path of a process's executable from
// /proc/<pid>/exe, or "" when it cannot, as for another account's process.
var osExecutable = readExecutable

func readExecutable(pid int) string {
	path, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
	if err != nil {
		return ""
	}
	return path
}

// osExecutableImage is a path that opens a process's executable:
// /proc/<pid>/exe, which reaches the file even when it was renamed or
// removed since, or "" when it cannot be read.
var osExecutableImage = func(pid int) string {
	path := "/proc/" + strconv.Itoa(pid) + "/exe"
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}
