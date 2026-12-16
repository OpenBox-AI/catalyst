package store

import (
	"fmt"
	"os"
	"testing"
)

// childDrainEnv makes the test binary act as a separate draining process: it
// drains one session file and appends each emitted dedupe key to a file, so a
// test can count emissions across processes.
const childDrainEnv = "OPENBOX_STORE_TEST_CHILD_DRAIN"

func TestMain(m *testing.M) {
	if spec := os.Getenv(childDrainEnv); spec != "" {
		os.Exit(childDrain(spec))
	}
	os.Exit(m.Run())
}

// childDrain runs "dir|sessionRef|outFile" until the file is fully drained.
func childDrain(spec string) int {
	var dir, ref, out string
	parts := splitN(spec, '|', 3)
	if len(parts) != 3 {
		fmt.Fprintln(os.Stderr, "bad child spec")
		return 2
	}
	dir, ref, out = parts[0], parts[1], parts[2]
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer f.Close()
	for i := 0; i < 200; i++ {
		_, _, err := Drain(dir, ref, func(r Record) error {
			_, werr := f.WriteString(r.DedupeKey + "\n")
			return werr
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	return 0
}

func splitN(s string, sep byte, n int) []string {
	var out []string
	for len(out) < n-1 {
		i := -1
		for j := 0; j < len(s); j++ {
			if s[j] == sep {
				i = j
				break
			}
		}
		if i < 0 {
			break
		}
		out = append(out, s[:i])
		s = s[i+1:]
	}
	return append(out, s)
}
