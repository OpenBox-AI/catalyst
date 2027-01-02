package codex

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const testEndpoint = "http://127.0.0.1:4318/v1/logs"

func TestWriteOtelCreatesTheOwnedBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("WriteOtel: %v", err)
	}
	if !HasOwnedOtel(path) {
		t.Fatal("HasOwnedOtel = false right after WriteOtel wrote the block")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, want := range []string{
		otelEnvironmentMarker, testEndpoint, otelExporterProtocol, "otlp-http",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("config.toml does not contain %q:\n%s", want, body)
		}
	}
}

// TestWriteOtelIsByteIdempotent: re-running init produces a byte-identical
// config.toml.
func TestWriteOtelIsByteIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("first WriteOtel: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("second WriteOtel: %v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("re-running WriteOtel changed the file:\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
}

// TestWriteOtelLeavesForeignKeysAtAnyDepthUntouched is the ownership-aware
// merge's whole point: a substring scan could misidentify a foreign block and
// delete a developer's own configuration.
func TestWriteOtelLeavesForeignKeysAtAnyDepthUntouched(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	seed := `
model = "o3"

[history]
persistence = "save-all"

[projects."/some/repo"]
trust_level = "trusted"
`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("WriteOtel: %v", err)
	}
	doc, err := readTOMLDoc(path)
	if err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "o3" {
		t.Errorf("top-level foreign key model = %v, want o3", doc["model"])
	}
	history, _ := doc["history"].(map[string]any)
	if history["persistence"] != "save-all" {
		t.Errorf("foreign [history] table not preserved: %v", doc["history"])
	}
	projects, _ := doc["projects"].(map[string]any)
	repo, _ := projects["/some/repo"].(map[string]any)
	if repo["trust_level"] != "trusted" {
		t.Errorf("foreign nested [projects.\"/some/repo\"] table not preserved: %v", doc["projects"])
	}
	if !HasOwnedOtel(path) {
		t.Error("the owned [otel] block was not written alongside the foreign keys")
	}
}

// TestWriteOtelRefusesAForeignOtelBlock mirrors the hooks.json ownership
// model: an [otel] table that exists but carries no OpenBox marker is
// somebody else's, and this must refuse rather than guess.
func TestWriteOtelRefusesAForeignOtelBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	seed := `
[otel]
environment = "my-own-otel-setup"

[otel.exporter.otlp-http]
endpoint = "https://my-observability-vendor.example/v1/logs"
`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err == nil {
		t.Fatal("WriteOtel silently overwrote a foreign [otel] block")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "my-observability-vendor.example") {
		t.Error("the foreign [otel] block was modified despite the refusal")
	}
}

// TestRemoveOtelLeavesAForeignBlockIntact is the uninstall-side mirror: the
// unconditional sweep must never delete a block it does not own.
func TestRemoveOtelLeavesAForeignBlockIntact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	seed := `
[otel]
environment = "my-own-otel-setup"
`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveOtel(path)
	if err != nil {
		t.Fatalf("RemoveOtel: %v", err)
	}
	if removed {
		t.Fatal("RemoveOtel reported removing a foreign block")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "my-own-otel-setup") {
		t.Error("the foreign [otel] block was deleted")
	}
}

// TestRemoveOtelRemovesOnlyTheOwnedBlock pins the uninstall contract: remove
// what OpenBox wrote and nothing else in config.toml.
func TestRemoveOtelRemovesOnlyTheOwnedBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	seed := "model = \"o3\"\n"
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("WriteOtel: %v", err)
	}
	removed, err := RemoveOtel(path)
	if err != nil {
		t.Fatalf("RemoveOtel: %v", err)
	}
	if !removed {
		t.Fatal("RemoveOtel reported no removal for a block it owns")
	}
	if HasOwnedOtel(path) {
		t.Error("the owned [otel] block survived RemoveOtel")
	}
	doc, err := readTOMLDoc(path)
	if err != nil {
		t.Fatal(err)
	}
	if doc["model"] != "o3" {
		t.Errorf("the foreign top-level key was lost by removal: %v", doc)
	}
}

// TestRemoveOtelOnAnAbsentFileIsSuccess mirrors RemoveHooks: an absent file
// is success, because uninstall walks every surface unconditionally.
func TestRemoveOtelOnAnAbsentFileIsSuccess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "does-not-exist", "config.toml")
	removed, err := RemoveOtel(path)
	if err != nil {
		t.Fatalf("RemoveOtel on an absent file: %v", err)
	}
	if removed {
		t.Fatal("RemoveOtel reported removing something from a file that never existed")
	}
}

// TestConfigTOMLPathHonoursCodexHome mirrors defaultHooksPath's own test.
func TestConfigTOMLPathHonoursCodexHome(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CODEX_HOME", dir)
	want := filepath.Join(dir, "config.toml")
	if got := ConfigTOMLPath(); got != want {
		t.Errorf("ConfigTOMLPath() = %q, want %q", got, want)
	}
}

// TestWriteOtelRefusesUnparsableTOML mirrors writeHooks' refusal of
// unparsable JSON: never clobber a file this parser cannot understand.
func TestWriteOtelRefusesUnparsableTOML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("this is not [ valid toml"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err == nil {
		t.Fatal("WriteOtel silently modified unparsable TOML")
	}
}

// handFormattedConfig is a config.toml a developer actually annotated:
// comments, blank-line grouping and key ordering that a whole-document
// canonical re-encode would silently discard. It ends with a trailing
// newline, the shape every file this installer ever writes has.
const handFormattedConfig = `# my Codex config -- do not remove the comments below
model = "o3" # pinned; o4 regressed on our repo

# trust the repos I actually work in
[projects."/home/dev/work/repo-a"]
trust_level = "trusted"

[projects."/home/dev/work/repo-b"]
trust_level = "trusted"

[history]
persistence = "save-all"
`

// TestWriteOtelPreservesCommentsAndFormattingByteForByte is the Medium
// finding this fixes: go-toml/v2 has no comment or ordering model, so a
// whole-document decode/re-encode silently drops every comment and
// reorders every key. WriteOtel must splice its own block in and out of the
// raw bytes instead, leaving everything outside that block byte-for-byte
// untouched.
func TestWriteOtelPreservesCommentsAndFormattingByteForByte(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(handFormattedConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("WriteOtel: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.HasPrefix(body, handFormattedConfig) {
		t.Fatalf("WriteOtel did not leave the original bytes untouched at the head of the file:\n%s", body)
	}
	for _, want := range []string{
		"# my Codex config -- do not remove the comments below",
		"# pinned; o4 regressed on our repo",
		"# trust the repos I actually work in",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("a comment was dropped by WriteOtel: missing %q\n%s", want, body)
		}
	}
	if !HasOwnedOtel(path) {
		t.Error("the owned [otel] block was not written alongside the preserved formatting")
	}
}

// TestWriteOtelThenRemoveOtelRoundTripsToTheOriginalBytes is the round-trip
// half: writing then removing the block must restore the file to EXACTLY
// what it was before, not merely to something that reparses the same way.
func TestWriteOtelThenRemoveOtelRoundTripsToTheOriginalBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(handFormattedConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("WriteOtel: %v", err)
	}
	removed, err := RemoveOtel(path)
	if err != nil {
		t.Fatalf("RemoveOtel: %v", err)
	}
	if !removed {
		t.Fatal("RemoveOtel reported no removal for a block it just wrote")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != handFormattedConfig {
		t.Fatalf("write then remove did not round-trip to the original bytes:\n--- want ---\n%s\n--- got ---\n%s", handFormattedConfig, string(raw))
	}
}

// TestWriteOtelRerunIsByteIdempotentOnAHandFormattedFile is
// TestWriteOtelIsByteIdempotent against a file with comments and foreign
// formatting, so the splice path (not just the fresh-file path) is pinned.
func TestWriteOtelRerunIsByteIdempotentOnAHandFormattedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(handFormattedConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("first WriteOtel: %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteOtel(path, testEndpoint); err != nil {
		t.Fatalf("second WriteOtel: %v", err)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("re-running WriteOtel on a hand-formatted file changed it:\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
}

// Codex and its app rewrite config.toml. The markers can be gone, or end up
// around tables that are not OpenBox's. Neither may break the file or lose
// anything in it, and a second write changes nothing.
func TestOtelSurvivesAFileAnotherProgramRewrote(t *testing.T) {
	const old = "[otel]\nenvironment = 'openbox-shift-left'\nlog_user_prompt = false\n\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:1/v1/logs\"\nprotocol = \"binary\"\n"
	const project = "# trusted\n[projects.\"/home/dev/a\"]\ntrust_level = \"trusted\"\n"
	for name, seed := range map[string]string{
		"markers gone, at the end":    "model = \"o3\"\n\n" + old,
		"markers gone, in the middle": "model = \"o3\"\n\n" + old + "\n" + project,
		"no newline at the end":       "model = \"o3\"\n\n" + strings.TrimSuffix(old, "\n"),
		"end marker after a project":  "model = \"o3\"\n\n" + otelBeginMarker + "\n" + old + "\n" + project + otelEndMarker + "\n",
		"only the begin marker":       "model = \"o3\"\n\n" + otelBeginMarker + "\n" + old + "\n" + project,
		"tables apart":                "[otel]\nenvironment = \"openbox-shift-left\"\n\n" + project + "\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:1/v1/logs\"\n",
		"Windows line ends":           strings.ReplaceAll("model = \"o3\"\n\n"+old+"\n"+project, "\n", "\r\n"),
		"an array that looks like us": "notes = \"\"\"\n[otel]\n\"\"\"\n\n" + old,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := WriteOtel(path, testEndpoint); err != nil {
				t.Fatal(err)
			}
			first, _ := os.ReadFile(path)
			if !onlyOwnOtelChanged([]byte(seed), first, true, nil) || strings.Contains(string(first), "127.0.0.1:1/") {
				t.Fatalf("the settings were not replaced cleanly:\n%s", first)
			}
			if strings.Contains(seed, "# trusted") && !strings.Contains(string(first), "# trusted") {
				t.Fatalf("a comment was lost:\n%s", first)
			}
			if err := WriteOtel(path, testEndpoint); err != nil {
				t.Fatal(err)
			}
			if second, _ := os.ReadFile(path); string(second) != string(first) {
				t.Fatalf("a second write changed the file:\n%s", second)
			}
			// Uninstall handles the rewritten file as well.
			if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
				t.Fatal(err)
			}
			if removed, err := RemoveOtel(path); err != nil || !removed {
				t.Fatalf("RemoveOtel = %v, %v", removed, err)
			}
			if out, _ := os.ReadFile(path); !onlyOwnOtelChanged([]byte(seed), out, false, nil) {
				t.Fatalf("removal changed something else:\n%s", out)
			}
		})
	}
}

// A form that cannot be cut out on its own is refused and left as it was.
func TestOtelRefusesATableWithoutItsOwnHeader(t *testing.T) {
	for _, seed := range []string{
		"otel = { environment = \"openbox-shift-left\" }\nmodel = \"o3\"\n",
		"otel.environment = \"openbox-shift-left\"\nmodel = \"o3\"\n",
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteOtel(path, testEndpoint); err == nil {
			t.Errorf("WriteOtel accepted %q", seed)
		}
		if _, err := RemoveOtel(path); err == nil {
			t.Errorf("RemoveOtel accepted %q", seed)
		}
		if raw, _ := os.ReadFile(path); string(raw) != seed {
			t.Errorf("the refused file changed:\n%s", raw)
		}
	}
}

// The damage earlier versions left: our table twice, the first without its
// markers. Setting up Codex again repairs it, and repairs nothing else.
func TestWriteOtelRepairsItsOwnRepeatedTable(t *testing.T) {
	const ours = "[otel]\nenvironment = \"openbox-shift-left\"\n\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:1/v1/logs\"\n"
	const others = "model = \"o3\"\n\n[history]\npersistence = \"save-all\"\n"
	write := func(seed string) (string, error) {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		err := WriteOtel(path, testEndpoint)
		raw, _ := os.ReadFile(path)
		return string(raw), err
	}
	got, err := write(others + "\n" + ours + "\n" + otelBeginMarker + "\n" + ours + otelEndMarker + "\n")
	if err != nil || !onlyOwnOtelChanged([]byte(others), []byte(got), true, nil) || strings.Count(got, "[otel]\n") != 1 {
		t.Fatalf("not repaired (%v):\n%s", err, got)
	}
	for name, seed := range map[string]string{
		"a foreign table": others + "\n[otel]\nenvironment = \"mine\"\n\n" + ours,
		"another error":   "model = \n\n" + ours + "\n" + ours,
	} {
		if got, err := write(seed); err == nil || got != seed {
			t.Errorf("%s: changed or accepted (%v):\n%s", name, err, got)
		}
	}
}

// Settings somebody else put in the same table, such as an exporter for
// traces, are kept by an install, a repair, a removal and a resume.
func TestOtelKeepsWhatSomebodyElseSetInItsTable(t *testing.T) {
	const ours = "[otel]\nenvironment = \"openbox-shift-left\"\nlog_user_prompt = false\n\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:1/v1/logs\"\nprotocol = \"binary\"\n"
	const trace = "\n[otel.trace_exporter.otlp-http]\nendpoint = \"https://traces.example/v1\"\n"
	extra := map[string]any{"trace_exporter": map[string]any{"otlp-http": map[string]any{"endpoint": "https://traces.example/v1"}}}
	const others = "model = \"o3\"\n"
	for name, seed := range map[string]string{
		"marked":   others + "\n" + otelBeginMarker + "\n" + ours + trace + otelEndMarker + "\n",
		"unmarked": others + "\n" + ours + trace,
		"repeated": others + "\n" + ours + trace + "\n" + otelBeginMarker + "\n" + ours + otelEndMarker + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			put := func() {
				if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			put()
			if err := WriteOtel(path, testEndpoint); err != nil {
				t.Fatal(err)
			}
			installed, _ := os.ReadFile(path)
			if !onlyOwnOtelChanged([]byte(others), installed, true, extra) {
				t.Fatalf("install lost something:\n%s", installed)
			}
			if removed, err := RemoveOtel(path); err != nil || !removed {
				t.Fatalf("RemoveOtel = %v, %v", removed, err)
			}
			paused, _ := os.ReadFile(path)
			if !onlyOwnOtelChanged([]byte(others), paused, false, extra) {
				t.Fatalf("removal lost something:\n%s", paused)
			}
			resumed, conflict, _, ok := MergeOtel(installed, paused, paused)
			if !ok || conflict || !onlyOwnOtelChanged([]byte(others), resumed, true, extra) {
				t.Fatalf("resume: conflict=%v ok=%v\n%s", conflict, ok, resumed)
			}
			put()
			if removed, err := RemoveOtel(path); err != nil || !removed {
				t.Fatalf("RemoveOtel on the seed = %v, %v", removed, err)
			}
		})
	}
}

// An app update repairs the damage without a step from the developer, keeps
// the address, and touches no other file.
func TestRepairOtelOnlyUndoesItsOwnDamage(t *testing.T) {
	table := func(port string) string {
		return "[otel]\nenvironment = \"openbox-shift-left\"\n\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:" + port + "/v1/logs\"\n"
	}
	const others = "model = \"o3\"\n\n"
	for _, tc := range []struct {
		name, seed string
		repaired   bool
	}{
		{"repeated", others + table("1") + "\n" + otelBeginMarker + "\n" + table("2") + otelEndMarker + "\n", true},
		{"healthy", others + table("1"), false},
		{"another error", "model = \n" + table("1") + "\n" + table("2"), false},
		{"absent", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if tc.seed != "" {
				if err := os.WriteFile(path, []byte(tc.seed), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := NeedsOtelRepair(path); got != tc.repaired {
				t.Fatalf("NeedsOtelRepair = %v", got)
			}
			if got, err := RepairOtel(path); err != nil || got != tc.repaired {
				t.Fatalf("RepairOtel = %v, %v", got, err)
			}
			raw, _ := os.ReadFile(path)
			if !tc.repaired && string(raw) != tc.seed {
				t.Fatalf("changed:\n%s", raw)
			}
			if tc.repaired && (!strings.Contains(string(raw), "127.0.0.1:2/") || !onlyOwnOtelChanged([]byte(others), raw, true, nil) || !HasOwnedOtel(path)) {
				t.Fatalf("not repaired:\n%s", raw)
			}
		})
	}
}

// Uninstall sees and cleans a damaged file too.
func TestRemoveOtelCleansItsOwnRepeatedTable(t *testing.T) {
	const ours = "[otel]\nenvironment = \"openbox-shift-left\"\n"
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"o3\"\n\n"+ours+"\n"+ours), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasOwnedOtel(path) {
		t.Fatal("the damaged file is not seen as ours")
	}
	if removed, err := RemoveOtel(path); err != nil || !removed {
		t.Fatalf("RemoveOtel = %v, %v", removed, err)
	}
	if raw, _ := os.ReadFile(path); !onlyOwnOtelChanged([]byte("model = \"o3\"\n"), raw, false, nil) {
		t.Fatalf("not clean:\n%s", raw)
	}
}

// A pause that 0.3.4 or 0.4.0-rc.1 began took out the whole marked region.
// It still resumes when config.toml changed meanwhile, and brings back what
// others had put between the markers.
func TestResumeOfAPauseAnEarlierVersionBegan(t *testing.T) {
	const ours = "[otel]\nenvironment = \"openbox-shift-left\"\nlog_user_prompt = false\n\n[otel.exporter.otlp-http]\nendpoint = \"http://127.0.0.1:1/v1/logs\"\n"
	const head = "model = \"o3\"\n"
	const current = "model = \"o4\"\n"
	for name, other := range map[string]string{
		"a project":      "\n[projects.\"/home/dev/a\"]\ntrust_level = \"trusted\"\n",
		"an own setting": "\n[otel.trace_exporter.otlp-http]\nendpoint = \"https://traces.example/v1\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			before := head + "\n" + otelBeginMarker + "\n" + ours + other + otelEndMarker + "\n"
			got, conflict, _, ok := MergeOtel([]byte(before), []byte(head), []byte(current))
			if !ok || conflict {
				t.Fatalf("conflict=%v ok=%v", conflict, ok)
			}
			want, err := decodeTOMLDoc([]byte(current+"\n"+ours+other), "")
			if err != nil {
				t.Fatal(err)
			}
			if doc, err := decodeTOMLDoc(got, ""); err != nil || !reflect.DeepEqual(doc, want) {
				t.Fatalf("resume lost something (%v):\n%s", err, got)
			}
			if again, conflict, _, ok := MergeOtel([]byte(before), []byte(head), got); !ok || conflict || string(again) != string(got) {
				t.Fatalf("a second resume: conflict=%v ok=%v\n%s", conflict, ok, again)
			}
		})
	}
	// The same project was trusted again during the pause: refused, not broken.
	project := "\n[projects.\"/home/dev/a\"]\ntrust_level = \"trusted\"\n"
	before := head + "\n" + otelBeginMarker + "\n" + ours + project + otelEndMarker + "\n"
	if got, _, _, ok := MergeOtel([]byte(before), []byte(head), []byte(head+project)); ok {
		t.Fatalf("wrote a table twice:\n%s", got)
	}
}

// Setup that failed takes its table out again, also after Codex rewrote the
// file without the markers, and puts an older table back.
func TestUndoOfASetupKeepsLaterEdits(t *testing.T) {
	written := func(seed, endpoint string) string {
		path := filepath.Join(t.TempDir(), "config.toml")
		if err := os.WriteFile(path, []byte(seed), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := WriteOtel(path, endpoint); err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const plain, edit = "model = \"o3\"\n", "\n[projects.\"/home/dev/a\"]\ntrust_level = \"trusted\"\n"
	const foreign = "[otel]\nenvironment = \"mine\"\n"
	first := written(plain, testEndpoint)
	second := written(first, "http://127.0.0.1:2/v1/logs")
	bare := strings.NewReplacer(otelBeginMarker+"\n", "", otelEndMarker+"\n", "").Replace
	for name, c := range map[string]struct {
		before, after, current, want string
		conflict, removable          bool
	}{
		"a new table":               {plain, first, first + edit, plain + edit, false, true},
		"without its markers":       {plain, first, bare(first) + edit, plain + edit, false, true},
		"already gone":              {plain, first, plain + edit, plain + edit, false, true},
		"now somebody else's":       {plain, first, plain + foreign, plain + foreign, true, true},
		"changed since":             {plain, first, second, second, true, true},
		"an older table":            {first, second, second + edit, first + edit, false, false},
		"an older table, gone":      {first, second, plain + edit, plain + edit, true, false},
		"an older table, back":      {first, second, first + edit, first + edit, false, false},
		"no table before nor after": {plain, plain, foreign, foreign, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			got, conflict, removable, ok := MergeOtel([]byte(c.before), []byte(c.after), []byte(c.current))
			if !ok || conflict != c.conflict || removable != c.removable {
				t.Fatalf("conflict=%v removable=%v ok=%v", conflict, removable, ok)
			}
			doc, err := decodeTOMLDoc(got, "")
			want, wantErr := decodeTOMLDoc([]byte(c.want), "")
			if err != nil || wantErr != nil || !reflect.DeepEqual(doc, want) {
				t.Fatalf("%v %v\n%s\nwant\n%s", err, wantErr, got, c.want)
			}
		})
	}
	if _, _, _, ok := MergeOtel([]byte(plain), []byte(first), []byte("model = ")); ok {
		t.Fatal("merged into a file that does not parse")
	}
}
