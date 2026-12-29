package main

import (
	"bytes"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestCheckServiceDefinition(t *testing.T) {
	definition := checkServiceDefinition()
	cmd := exec.Command("/usr/bin/plutil", "-lint", "-")
	cmd.Stdin = bytes.NewReader(definition)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("invalid launch daemon: %s", out)
	}
	if !bytes.Contains(definition, []byte("<array><string>"+devconfig.AdminEnginePath()+"</string><string>"+checkServiceCommand+"</string></array>")) {
		t.Fatal("the service runs another program")
	}
}

func TestCheckPeerUIDComesFromTheKernel(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "openbox-cs-") // A socket path has to be short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("unix", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if uid, err := checkPeerUID(conn); err != nil || uid != os.Getuid() {
		t.Fatalf("uid %d, %v", uid, err)
	}
}

func TestEngineRemovalStopsWhenTheServiceCannotBeChecked(t *testing.T) {
	isolateHome(t)
	isolateManaged(t)
	engine := writeAdminEngineForTest(t)
	path := devconfig.AdminCheckServicePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", path); err != nil {
		t.Fatal(err)
	}
	if !adminEngineRemovalPending(engine) {
		t.Error("removal does not cover the update service")
	}
	if _, _, err := removeAdminEngine(); err == nil {
		t.Error("the engine was removed while its service remains")
	}
	if !exists(engine) || !exists(path) {
		t.Error("a refused removal changed files")
	}
}
