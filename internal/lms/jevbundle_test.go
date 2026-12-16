package lms

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestJevPackageRequiresExactPinnedScorers(t *testing.T) {
	cpu, gpu := JevScorerSHA256, JevGPUScorerSHA256
	t.Cleanup(func() { JevScorerSHA256, JevGPUScorerSHA256 = cpu, gpu })
	dir := t.TempDir()
	write := func(name, contents string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0755); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", sha256.Sum256([]byte(contents)))
	}
	check := func(description string, valid bool) {
		t.Helper()
		if err := VerifyJevPackage(dir); (err == nil) != valid {
			t.Fatalf("%s: verification returned %v", description, err)
		}
	}
	JevScorerSHA256 = write(jevExecutableName(), "cpu")
	JevGPUScorerSHA256 = ""
	check("CPU only", true)
	pin := write(JevGPUExecutableName(), "gpu")
	check("unannounced GPU", false)
	JevGPUScorerSHA256 = pin
	check("matched pair", true)
	write(JevGPUExecutableName(), "cpu")
	check("substituted GPU", false)
	if err := os.Remove(filepath.Join(dir, JevGPUExecutableName())); err != nil {
		t.Fatal(err)
	}
	check("missing GPU", false)
	if err := os.Symlink(jevExecutableName(), filepath.Join(dir, JevGPUExecutableName())); err == nil {
		JevGPUScorerSHA256 = JevScorerSHA256
		check("linked GPU", false)
	}
}
