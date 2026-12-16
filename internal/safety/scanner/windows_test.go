//go:build windows

package scanner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsSocketPath(t *testing.T) {
	for _, path := range []string{`relative.sock`, `C:\` + strings.Repeat("x", 105), `C:\` + strings.Repeat("é", 53), "C:\\bad\x00.sock"} {
		if err := ValidateSocketPath(path); err == nil {
			t.Errorf("accepted invalid socket path %q", path)
		}
	}
	valid := filepath.Join(shortDir(t), "s")
	if len(valid) > 107 {
		t.Fatalf("test account temp path exceeds the Windows socket limit: %d bytes", len(valid))
	}
	valid += strings.Repeat("x", 107-len(valid))
	if err := ValidateSocketPath(valid); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), strings.Repeat("x", 108))
	if _, err := Listen(dir, filepath.Join(dir, "scanner.sock")); err == nil {
		t.Fatal("accepted oversized socket path")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("invalid address changed directory: %v", err)
	}
}

func TestWindowsForeignAccountRefused(t *testing.T) {
	other, err := windows.StringToSid("S-1-5-19") // Local Service, not this interactive user.
	if err != nil {
		t.Fatal(err)
	}
	if _, err := currentUserUID(other); err == nil {
		t.Fatal("accepted another Windows account")
	}
	if _, err := currentUserUID(nil); err == nil {
		t.Fatal("accepted missing identity")
	}
}

func TestWindowsScannerCrossProcess(t *testing.T) {
	if socket := os.Getenv("OPENBOX_TEST_SCANNER_SOCKET"); socket != "" {
		c := &Client{Socket: socket, Deadline: time.Second, AckWait: 5 * time.Second}
		if _, err := c.Status(context.Background()); err != nil {
			t.Fatal(err)
		}
		return
	}
	_, client := running(t, demoEngine(t), nil)
	cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsScannerCrossProcess$")
	cmd.Env = append(os.Environ(), "OPENBOX_TEST_SCANNER_SOCKET="+client.Socket)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("same-account child: %v\n%s", err, out)
	}
}
