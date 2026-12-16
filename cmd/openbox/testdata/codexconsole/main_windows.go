// This console executable reports whether a registered hook opened a window
// or, unless OPENBOX_CONSOLE_PROBE_SHARED_OK=1, inherited its shell's
// console, then echoes its input byte for byte.
package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"unsafe"

	"golang.org/x/sys/windows"
)

func main() {
	progress, err := os.Create(os.Getenv("OPENBOX_CONSOLE_PROBE_PROGRESS"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprintln(progress, "started")
	if !slices.Equal(os.Args[1:], []string{"hook", "codex", "--managed", "PreToolUse"}) {
		fmt.Fprintln(os.Stderr, "unexpected hook arguments")
		os.Exit(1)
	}
	kernel := windows.NewLazySystemDLL("kernel32.dll")
	window, _, _ := kernel.NewProc("GetConsoleWindow").Call()
	if window != 0 {
		visible, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("IsWindowVisible").Call(window)
		if visible != 0 {
			fmt.Fprintln(os.Stderr, "hook opened a visible console")
			os.Exit(1)
		}
	}
	// In Constrained Language mode the hook shares the shell's hidden console
	// by design; the test opts out of only this check for that case.
	var pids [64]uint32
	count, _, _ := kernel.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	if os.Getenv("OPENBOX_CONSOLE_PROBE_SHARED_OK") != "1" &&
		(count > uintptr(len(pids)) || slices.Contains(pids[:count], uint32(os.Getppid()))) {
		fmt.Fprintln(os.Stderr, "hook shared the parent console")
		os.Exit(1)
	}
	fmt.Fprintln(progress, "copying input")
	if _, err := io.Copy(os.Stdout, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Fprint(os.Stderr, "fixture block – giữ nguyên\n")
	fmt.Fprintln(progress, "finished")
	os.Exit(2)
}
