package assemble

import (
	"strings"
	"testing"
	"time"
)

// Following variables stays bounded when each one holds copies of the last,
// and in a long script.
func TestChangedPathsIsBounded(t *testing.T) {
	for name, script := range map[string]string{
		"doubling variable": `$a = "xy"; ` + strings.Repeat(`$a = "$a$a"; `, 200) + `Remove-Item $a`,
		"many statements":   strings.Repeat(`Remove-Item $unknown; `, 1000),
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			ChangedPaths(Call{Tool: "PowerShell", Command: script, CWD: "/repo", Home: "/home/dev"})
			if d := time.Since(start); d > 2*time.Second {
				t.Fatalf("took %s", d)
			}
		})
	}
}

// Finding the calls of a program stays bounded in a long script, and deep
// nesting does not hide one.
func TestProgramCallsIsBounded(t *testing.T) {
	for name, script := range map[string]string{
		"comments":          strings.Repeat("# it's\n", 20000) + "openbox a",
		"doubling variable": `$a = "openbox"; ` + strings.Repeat(`$a = "$a$a"; `, 100) + `openbox a`,
		"repeated calls":    strings.Repeat("openbox a; ", 5000),
		"deep blocks":       strings.Repeat("& { ", 40) + "openbox a" + strings.Repeat(" }", 40),
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			calls := ProgramCalls(script, "openbox")
			if d := time.Since(start); d > time.Second {
				t.Fatalf("took %s", d)
			}
			if len(calls) != 1 || !strings.HasPrefix(calls[0], "openbox a") {
				t.Fatalf("calls = %q", calls)
			}
		})
	}
}
