package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The release job links the Windows signer pin through
// desktop/scripts/sidecar.sh with -X main.windowsSignerThumbprint. The linker
// silently ignores -X for a name that does not exist and drops a variable
// nothing reads, so a renamed or unread variable would ship a CLI that can
// never raise itself to administrator. This builds the Windows CLI with the
// flags sidecar.sh passes and checks that the pin reached the binary: the
// linker keeps it only because verifySelfForElevation and verifyEngineCopy
// hand it to evaluateSignature.
func TestWindowsSignerPinLinksIntoTheWindowsCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the Windows CLI")
	}
	script, err := os.ReadFile(filepath.Join("..", "..", "desktop", "scripts", "sidecar.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"-X main.windowsSignerThumbprint=", "-X main.windowsSelfSignedSHA256=", "-X main.windowsAllowTestRoot=1"} {
		if !strings.Contains(string(script), flag) {
			t.Fatalf("sidecar.sh no longer links %q", flag)
		}
	}

	const pin = "0F1E2D3C4B5A69788796A5B4C3D2E1F00F1E2D3C"
	hash := strings.Repeat("BEEF", 16)
	for _, tc := range []struct{ name, flag string }{
		{"internal", "-X main.windowsAllowTestRoot=1"},
		{"self-signed release", "-X main.windowsSelfSignedSHA256=" + hash},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "openbox.exe")
			build := exec.Command("go", "build", "-trimpath",
				"-ldflags", "-s -w -X main.windowsSignerThumbprint="+pin+" "+tc.flag,
				"-o", bin, ".")
			build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=windows", "GOARCH=amd64", "GOFLAGS=")
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("go build for windows: %v\n%s", err, out)
			}
			data, err := os.ReadFile(bin)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains(data, []byte(pin)) || bytes.Contains(data, []byte(hash)) != strings.Contains(tc.flag, hash) {
				t.Fatal("the Windows CLI carries the wrong signer pins")
			}
		})
	}
}
