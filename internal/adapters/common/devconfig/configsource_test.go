package devconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveBoolAtWithSourceNamesTheLayer(t *testing.T) {
	t.Setenv(EnvManagedConfig, filepath.Join(t.TempDir(), "absent.json"))
	os.Unsetenv(EnvFindings)
	path := filepath.Join(t.TempDir(), "dev.json")

	if v, src, ok := ResolveBoolAtWithSource(path, "findings"); !ok || v || src != SourceDefault {
		t.Fatalf("default: %v %v %v", v, src, ok)
	}
	on := true
	if err := WriteConfig(path, Update{Findings: &on}); err != nil {
		t.Fatal(err)
	}
	if v, src, _ := ResolveBoolAtWithSource(path, "findings"); !v || src != SourceUser {
		t.Fatalf("file: %v %v", v, src)
	}
	t.Setenv(EnvFindings, "false")
	if v, src, _ := ResolveBoolAtWithSource(path, "findings"); v || src != SourceEnv {
		t.Fatalf("env: %v %v", v, src)
	}
	if _, _, ok := ResolveBoolAtWithSource(path, "no_such_key"); ok {
		t.Fatal("an unknown key resolved")
	}
}

func TestWriteConfigWritesTheAdvancedKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.json")
	off, hold := false, 9000
	if err := WriteConfig(path, Update{SecretDetection: &off, Finops: &off, RealtimeFlush: &off,
		OrgConstraints: &off, ApprovalHoldMS: &hold}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SecretDetection == nil || *cfg.SecretDetection || cfg.Finops == nil || cfg.RealtimeFlush == nil ||
		cfg.OrgConstraints == nil || *cfg.OrgConstraints || cfg.ApprovalHoldMS != 9000 {
		t.Fatalf("cfg = %+v", cfg)
	}
	// A later write that names none of them leaves them alone.
	if err := WriteConfig(path, Update{BaseURL: "https://core.example"}); err != nil {
		t.Fatal(err)
	}
	if cfg, _ = Load(path); cfg.ApprovalHoldMS != 9000 || cfg.OrgConstraints == nil {
		t.Fatalf("cfg after an unrelated write = %+v", cfg)
	}
}
