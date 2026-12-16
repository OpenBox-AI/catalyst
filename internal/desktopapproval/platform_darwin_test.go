package desktopapproval

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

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
