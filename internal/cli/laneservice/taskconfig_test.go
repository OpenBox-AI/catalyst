package laneservice

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWindowsTaskDescriptorRoundTrip(t *testing.T) {
	home := t.TempDir()
	spec := Telemetry("127.0.0.1:8789", filepath.Join(home, "settings with space.json"), false).WithEnv(map[string]string{"OPENBOX_HOME": filepath.Join(home, "data")})
	path, err := spec.WriteUnit("windows", home, windowsStableExecutable(home))
	if err != nil {
		t.Fatal(err)
	}
	config, err := ReadWindowsTaskConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.Env["HOME"] != home || config.Env["USERPROFILE"] != home || config.Args[0] != "telemetry" {
		t.Fatalf("wrong descriptor: %+v", config)
	}
	if config.Env["OPENBOX_HOME"] != filepath.Join(home, "data") {
		t.Fatal("lost explicit OpenBox home")
	}
}

func TestWindowsTaskDescriptorRejectsUnsafeInputs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*WindowsTaskConfig, string)
	}{
		{"arbitrary binary", func(c *WindowsTaskConfig, h string) { c.Executable = filepath.Join(h, "other.exe") }},
		{"arbitrary command", func(c *WindowsTaskConfig, h string) { c.Args = []string{"exec", "arbitrary"} }},
		{"secret environment", func(c *WindowsTaskConfig, h string) { c.Env["ACCESS_TOKEN"] = "not-a-real-credential" }},
		{"relative coordinate", func(c *WindowsTaskConfig, h string) { c.Env["OPENBOX_HOME"] = "relative" }},
		{"home mismatch", func(c *WindowsTaskConfig, h string) { c.Env["USERPROFILE"] = filepath.Join(h, "different") }},
		{"unowned flag", func(c *WindowsTaskConfig, h string) { c.Args = append(c.Args, "--eval", "expression") }},
		{"external listener", func(c *WindowsTaskConfig, h string) { c.Args = []string{"telemetry", "--addr", "0.0.0.0:8789"} }},
		{"duplicate flag", func(c *WindowsTaskConfig, h string) {
			c.Args = []string{"telemetry", "--addr", "127.0.0.1:8789", "--addr", "127.0.0.1:9999"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := t.TempDir()
			c := WindowsTaskConfig{1, "ai.openbox.telemetry", h, windowsStableExecutable(h), []string{"telemetry"}, map[string]string{"HOME": h, "USERPROFILE": h}}
			tc.change(&c, h)
			if c.validate(WindowsTaskPath(h, c.Label)) == nil {
				t.Fatal("unsafe descriptor accepted")
			}
		})
	}
}

func TestWindowsTaskDescriptorRejectsUnknownAndTrailingJSON(t *testing.T) {
	h := t.TempDir()
	path, err := Telemetry("127.0.0.1:8789", "", false).WriteUnit("windows", h, windowsStableExecutable(h))
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	doc["unexpected"] = true
	bad, _ := json.Marshal(doc)
	for _, data := range [][]byte{bad, append(body, []byte(`{}`)...)} {
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = ReadWindowsTaskConfig(path); err == nil {
			t.Fatal("invalid JSON accepted")
		}
	}
}

func TestWindowsTaskIdentityScopesAccountAndHome(t *testing.T) {
	h := t.TempDir()
	a := windowsTaskName("S-1-5-21-100", h, ScannerLabel)
	if a == windowsTaskName("S-1-5-21-200", h, ScannerLabel) || a == windowsTaskName("S-1-5-21-100", filepath.Join(h, "other"), ScannerLabel) || a == windowsTaskName("S-1-5-21-100", h, GatewayLabel) {
		t.Fatal("task scope collision")
	}
	if a != windowsTaskName("S-1-5-21-100", strings.ToUpper(h), ScannerLabel) {
		t.Fatal("case-insensitive path changed identity")
	}
}

func TestWindowsTaskArgumentQuoting(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`C:\Users\a\config.json`, `C:\Users\a\config.json`},
		{`C:\Users\a b\config.json`, `"C:\Users\a b\config.json"`},
		{`C:\a b\`, `"C:\a b\\"`},
		{`a"b`, `"a\"b"`},
		{"", `""`},
	} {
		if got := windowsQuoteArg(tc.in); got != tc.want {
			t.Errorf("quote %q: got %q want %q", tc.in, got, tc.want)
		}
	}
}
