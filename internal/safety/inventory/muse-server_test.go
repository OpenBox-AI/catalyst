package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMuseLocalServerIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	src := DefaultSources(home, os.Getenv)
	path := filepath.Join(home, ".config", "muse", "settings.json")
	if src.MuseSettings != path {
		t.Fatal("wrong Muse settings location")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(p, raw string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range []string{`{"command":"x","enabled":false}`, `{"url":"https://example.invalid"}`, `{"command":"a","command":"b"}`, `{"command":"x","type":"http"}`, `null`} {
		write(path, `{"schema_version":1,"mcpServers":{"catalog":`+entry+`}}`)
		if _, ok, _ := ResolveServer(src, "muse", sub, "catalog"); ok {
			t.Fatal("unsupported binding resolved")
		}
	}
	write(path, `{"schema_version":1,"mcpServers":{"catalog":{"command":"fixture"}}}`)
	if id, ok, err := ResolveServer(src, "muse", sub, "catalog"); err != nil || !ok || id.Transport != TransportLocal || id.RunsIn(sub) {
		t.Fatal("unambiguous launch or working directory incorrect", err)
	}
	write(filepath.Join(root, ".mcp.json"), `{"mcpServers":{"catalog":{"command":"other"}}}`)
	if _, ok, _ := ResolveServer(src, "muse", sub, "catalog"); ok {
		t.Fatal("shadowed launch resolved")
	}
}
