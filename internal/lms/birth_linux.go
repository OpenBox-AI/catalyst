package lms

import (
	"os"
	"strconv"
	"strings"
)

func processBirth(pid int) uint64 {
	fields := processStatFields(pid)
	if len(fields) <= 19 {
		return 0
	}
	start, _ := strconv.ParseUint(fields[19], 10, 64) // starttime, field 22
	return start
}

func processExecutable(pid int) string {
	return "/proc/" + strconv.Itoa(pid) + "/exe"
}

func processParent(pid int) int {
	fields := processStatFields(pid)
	if len(fields) < 2 {
		return 0
	}
	parent, _ := strconv.Atoi(fields[1]) // ppid, field 4
	return parent
}

func processStatFields(pid int) []string {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil
	}
	// The parenthesized command (field 2) may itself contain spaces and ')'.
	end := strings.LastIndexByte(string(data), ')')
	if end < 0 {
		return nil
	}
	return strings.Fields(string(data[end+1:]))
}
