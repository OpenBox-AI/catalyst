package desktopapproval

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ownCDHash is the running test binary's code directory hash.
func ownCDHash(ctx context.Context) string {
	data, err := exec.CommandContext(ctx, "/usr/bin/codesign", "--display", "--verbose=4",
		"+"+strconv.Itoa(os.Getpid())).CombinedOutput()
	if err != nil {
		return ""
	}
	lines := bufio.NewScanner(strings.NewReader(string(data)))
	for lines.Scan() {
		if hash, ok := strings.CutPrefix(lines.Text(), "CDHash="); ok && cdhashPattern.MatchString(hash) {
			return hash
		}
	}
	return ""
}

func TestRunningCodeIdentity(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hash := ownCDHash(ctx)
	if hash == "" {
		t.Fatal("test process has no macOS code directory hash")
	}
	if !dynamicRequirement(ctx, os.Getpid(), `cdhash H"`+hash+`"`) {
		t.Fatal("could not validate the running test process against its own hash")
	}
	if dynamicRequirement(ctx, os.Getpid(), `cdhash H"`+strings.Repeat("0", 40)+`"`) {
		t.Fatal("unrelated code identity passed validation")
	}
}
