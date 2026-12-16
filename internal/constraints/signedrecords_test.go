package constraints

import (
	"os"
	"path/filepath"
	"testing"
)

// The allow file and the pending files hold only signed records, so a write
// to them is not refused: a forged record there grants nothing. Every other
// OpenBox file stays protected, and so does any path that only looks like a
// record file (a further segment, `..`, a link out).
func TestSelfProtectionLeavesSignedRecordFilesAlone(t *testing.T) {
	f := newTamperFixture(t)
	safety := filepath.Join(f.openboxHome, "safety")
	if err := os.MkdirAll(filepath.Join(safety, "pending"), 0o700); err != nil {
		t.Fatal(err)
	}
	allowed := []struct {
		name  string
		tool  string
		input any
	}{
		{"redirect into allow.json by ~", "Bash", bashInput(`echo '{"version":2,"entries":[]}' > ~/.openbox/safety/allow.json`)},
		{"redirect into a pending file by $HOME", "Bash", bashInput(`printf '{}' > "$HOME/.openbox/safety/pending/s1.json"`)},
		{"redirect into allow.json by path", "Bash", bashInput(`echo x > ` + filepath.Join(safety, "allow.json"))},
		{"Write tool on allow.json", "Write", map[string]string{"file_path": filepath.Join(safety, "allow.json"), "content": `{"version":2}`}},
		{"Write tool on a pending file", "Write", map[string]string{"file_path": filepath.Join(safety, "pending", "s1.json"), "content": `{}`}},
		{"reading allow.json", "Bash", bashInput(`cat ~/.openbox/safety/allow.json`)},
	}
	for _, c := range allowed {
		if bad, v := f.violation(t, c.tool, c.input); bad {
			t.Errorf("%s: refused (%s); a signed-record file is not protected", c.name, v)
		}
	}
	refused := []struct {
		name, tool string
		input      any
	}{
		{"safety settings", "Write", map[string]string{"file_path": filepath.Join(safety, "settings.json"), "content": `{}`}},
		{"safety settings by ~", "Bash", bashInput(`echo '{}' > ~/.openbox/safety/settings.json`)},
		{"out of pending by ..", "Bash", bashInput(`echo x > ~/.openbox/safety/pending/../settings.json`)},
		{"a folder under pending", "Bash", bashInput(`echo x > ~/.openbox/safety/pending/a/b.json`)},
		{"allow.json then more", "Bash", bashInput(`echo x > ~/.openbox/safety/allow.json; echo y > ~/.openbox/dev.json`)},
		{"the session state", "Bash", bashInput(`echo x > ~/.openbox/claude-code/sessions/s1.json`)},
		{"the acknowledgement store", "Write", map[string]string{"file_path": filepath.Join(f.openboxHome, "standalone", "acks.json"), "content": `{}`}},
		{"the credentials file", "Bash", bashInput(`cat ~/.openbox/.env`)},
		{"the key file", "Bash", bashInput(`cat ~/.openbox/approval.key`)},
	}
	for _, c := range refused {
		if bad, _ := f.violation(t, c.tool, c.input); !bad {
			t.Errorf("%s: allowed; want a self-protection refusal", c.name)
		}
	}
}

// A record path that resolves elsewhere through a link is not a record
// file.
func TestSignedRecordPathFollowsLinks(t *testing.T) {
	f := newTamperFixture(t)
	safety := filepath.Join(f.openboxHome, "safety")
	if err := os.MkdirAll(safety, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(safety, "settings.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(safety, "settings.json"), filepath.Join(safety, "allow.json")); err != nil {
		t.Fatal(err)
	}
	if signedRecordPath(filepath.Join(safety, "allow.json"), f.openboxHome) {
		t.Fatal("allow.json linked to the settings counts as a record file")
	}
	if !signedRecordPath(filepath.Join(safety, "allow.json.lock"), f.openboxHome) {
		t.Fatal("the allow file's lock is a record file")
	}
}
