package inventory

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const boundedInventoryFixture = `{
  "v": 1,
  "pending": "pending-sentinel",
  "facts_cursor": "cursor-sentinel",
  "servers": {"server": {"provider": "codex", "project_root": "/repo", "name": "server",
    "identity": "identity-sentinel",
    "tools": {"tool": {"state": "drifted", "fields": {"description": "digest", "output_schema": "field-sentinel"},
    "def": {"name": "tool", "description": "current", "input_schema": {}},
    "trusted_def": {"description": "trusted-definition-sentinel"}}, "omitted": {"def": null}}}},
  "skills": {"skill": {"project_root": "/skills", "name": "skill", "path": "/skill-path-sentinel",
    "text": "skill-text-sentinel", "trusted_text": "trusted-skill-text-sentinel"}}
}`

type boundedLoadCase struct {
	id      string
	raw     string
	limit   int64
	setup   func(t *testing.T, path string)
	wantErr error
}

var boundedLoadCases = []boundedLoadCase{
	{id: "missing_file"},
	{id: "missing_directory"},
	{id: "valid_projection", raw: boundedInventoryFixture},
	{id: "exact_limit", raw: `{"v":1}`, limit: 7},
	{id: "oversize_unchanged", raw: `{"v":1}`, limit: 6, wantErr: devconfig.ErrTooLarge},
	{id: "malformed_unchanged", raw: `{"v":`, wantErr: ErrCorrupt},
	{id: "invalid_version", raw: `{"v":2}`, wantErr: ErrCorrupt},
	{id: "null_document", raw: `null`, wantErr: ErrCorrupt},
	{id: "null_server", raw: `{"v":1,"servers":{"server":null}}`, wantErr: ErrCorrupt},
	{id: "null_skill", raw: `{"v":1,"skills":{"skill":null}}`, wantErr: ErrCorrupt},
	{id: "null_tool", raw: `{"v":1,"servers":{"server":{"tools":{"tool":null}}}}`, wantErr: ErrCorrupt},
	{id: "directory", setup: func(t *testing.T, path string) {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}, wantErr: devconfig.ErrNotRegular},
	{id: "fifo_without_writer", setup: func(t *testing.T, path string) {
		if runtime.GOOS == "windows" {
			t.Skip("FIFO files are unavailable on Windows")
		}
		if out, err := exec.Command("mkfifo", path).CombinedOutput(); err != nil {
			t.Fatalf("mkfifo: %v: %s", err, out)
		}
	}, wantErr: devconfig.ErrNotRegular},
	{id: "file_symlink", setup: func(t *testing.T, path string) {
		target := filepath.Join(t.TempDir(), FileName)
		if err := os.WriteFile(target, []byte(`{"v":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
		createInventoryLink(t, target, path)
	}, wantErr: devconfig.ErrNotRegular},
	{id: "dangling_symlink", setup: func(t *testing.T, path string) {
		createInventoryLink(t, filepath.Join(t.TempDir(), "absent"), path)
	}, wantErr: devconfig.ErrNotRegular},
}

func createInventoryLink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("could not create symlink: %v", err)
		}
		t.Fatal(err)
	}
}

func TestLoadBoundedContractManifest(t *testing.T) {
	want := []string{
		"missing_file", "missing_directory", "valid_projection", "exact_limit", "oversize_unchanged",
		"malformed_unchanged", "invalid_version", "null_document", "null_server", "null_skill", "null_tool",
		"directory", "fifo_without_writer", "file_symlink", "dangling_symlink",
	}
	var got []string
	for _, tc := range boundedLoadCases {
		got = append(got, tc.id)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("bounded load cases = %v, want %v", got, want)
	}
}

func TestLoadBounded(t *testing.T) {
	for _, tc := range boundedLoadCases {
		t.Run(tc.id, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "safety")
			path := Path(dir)
			if tc.id != "missing_directory" {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != nil {
				tc.setup(t, path)
			}
			if tc.raw != "" {
				if err := os.WriteFile(path, []byte(tc.raw), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			limit := tc.limit
			if limit == 0 {
				limit = 16 << 20
			}

			before := inventorySnapshot(t, parent)
			type result struct {
				inv *Inventory
				err error
			}
			loaded := make(chan result, 1)
			go func() {
				inv, err := LoadBounded(dir, limit)
				loaded <- result{inv, err}
			}()
			var got result
			select {
			case got = <-loaded:
			case <-time.After(2 * time.Second):
				t.Fatal("loading inventory blocked")
			}
			if !reflect.DeepEqual(inventorySnapshot(t, parent), before) {
				t.Fatal("loading inventory changed state")
			}
			if !errors.Is(got.err, tc.wantErr) {
				t.Fatalf("LoadBounded error = %v, want %v", got.err, tc.wantErr)
			}
			if tc.wantErr != nil {
				if got.inv != nil {
					t.Fatal("failed load returned inventory")
				}
				return
			}
			if tc.id == "valid_projection" {
				assertBoundedProjection(t, got.inv)
			} else if !reflect.DeepEqual(got.inv, empty()) {
				t.Fatal("expected an empty inventory")
			}
		})
	}
}

func TestDecodeBounded(t *testing.T) {
	raw := []byte(boundedInventoryFixture)
	inv, err := DecodeBounded(raw, int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	assertBoundedProjection(t, inv)
	if _, err := DecodeBounded(raw, int64(len(raw)-1)); !errors.Is(err, devconfig.ErrTooLarge) {
		t.Fatalf("DecodeBounded error = %v, want ErrTooLarge", err)
	}
}

func assertBoundedProjection(t *testing.T, inv *Inventory) {
	t.Helper()
	want := empty()
	want.Servers["server"] = &Server{
		Provider: "codex", ProjectRoot: "/repo", Name: "server",
		Tools: map[string]*Tool{
			"tool": {
				Trust:  Trust{State: StateDrifted},
				Fields: map[string]string{"description": "digest"},
				Def:    []byte(`{"name": "tool", "description": "current", "input_schema": {}}`),
			},
			"omitted": {},
		},
	}
	want.Skills["skill"] = &Skill{ProjectRoot: "/skills"}
	if !reflect.DeepEqual(inv, want) {
		t.Fatalf("unexpected bounded inventory projection: %+v", inv)
	}
}

func inventorySnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snapshot := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			snapshot[path] = entry.Type().String()
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		snapshot[path] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}
