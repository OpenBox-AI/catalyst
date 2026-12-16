package laneservice

import (
	"os"
	"testing"
)

func TestWindowsTaskImageReadsMappedGoBuildID(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	matches, err := windowsTaskImageMatches(uint32(os.Getpid()), path)
	if err != nil || !matches {
		t.Fatalf("the test executable did not match its mapped Go build: %t, %v", matches, err)
	}
}
