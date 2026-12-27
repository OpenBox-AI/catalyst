package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// changeCase is one row of testdata/changes: a tree to build, a tool call,
// and the per-file changes it must normalise to. {{root}} is the tree as
// given (also the hook's cwd), {{canon}} the same tree with symlinks
// resolved.
type changeCase struct {
	Tool         string            `json:"tool"`
	Files        map[string]string `json:"files"`
	Symlinks     map[string]string `json:"symlinks"`
	OversizeBody int               `json:"oversize_content_bytes"`
	Input        json.RawMessage   `json:"input"`
	Want         []wantChange      `json:"want"`
}

type wantChange struct {
	Path             string   `json:"path"`
	CanonicalPath    string   `json:"canonical_path"`
	OldPath          string   `json:"old_path"`
	OldCanonicalPath string   `json:"old_canonical_path"`
	Op               string   `json:"op"`
	Removed          []string `json:"removed"`
	Added            []string `json:"added"`
	Coverage         string   `json:"coverage"`
	ReasonContains   string   `json:"reason_contains"`
}

// buildTree creates files and symlinks under a fresh root and returns the
// root as given and as canonical.
func buildTree(t *testing.T, files, links map[string]string) (root, canon string) {
	t.Helper()
	root = t.TempDir()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range links {
		if err := os.Symlink(filepath.Join(root, filepath.FromSlash(target)), filepath.Join(root, filepath.FromSlash(link))); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	canon, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, canon
}

func runChangeCase(t *testing.T, file string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "changes", file))
	if err != nil {
		t.Fatal(err)
	}
	var probe changeCase
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	root, canon := buildTree(t, probe.Files, probe.Symlinks)
	text := strings.ReplaceAll(strings.ReplaceAll(string(raw), "{{root}}", filepath.ToSlash(root)), "{{canon}}", filepath.ToSlash(canon))
	var c changeCase
	if err := json.Unmarshal([]byte(text), &c); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	input := c.Input
	if c.OversizeBody > 0 {
		var m map[string]any
		if err := json.Unmarshal(input, &m); err != nil {
			t.Fatal(err)
		}
		m["content"] = strings.Repeat("a", c.OversizeBody)
		input, _ = json.Marshal(m)
	}
	got := Normalise(c.Tool, input, root, nil)
	if len(got) != len(c.Want) {
		t.Fatalf("%s: %d changes, want %d:\n%+v", file, len(got), len(c.Want), got)
	}
	for i, w := range c.Want {
		g := got[i]
		check := func(field, want, have string) {
			t.Helper()
			if filepath.ToSlash(have) != want {
				t.Errorf("%s change %d %s = %q, want %q", file, i, field, have, want)
			}
		}
		check("path", w.Path, g.Path)
		check("canonical_path", w.CanonicalPath, g.CanonicalPath)
		check("old_path", w.OldPath, g.OldPath)
		check("old_canonical_path", w.OldCanonicalPath, g.OldCanonicalPath)
		check("op", w.Op, g.Op)
		check("coverage", w.Coverage, g.Coverage)
		if !sameLines(w.Removed, g.Removed) {
			t.Errorf("%s change %d removed = %q, want %q", file, i, g.Removed, w.Removed)
		}
		if !sameLines(w.Added, g.Added) {
			t.Errorf("%s change %d added = %q, want %q", file, i, g.Added, w.Added)
		}
		if w.ReasonContains != "" && !strings.Contains(g.Reason, w.ReasonContains) {
			t.Errorf("%s change %d reason = %q, want it to mention %q", file, i, g.Reason, w.ReasonContains)
		}
		if g.Coverage != CoverageFull && g.Reason == "" {
			t.Errorf("%s change %d: coverage %s without a reason", file, i, g.Coverage)
		}
	}
}

func sameLines(want, got []string) bool {
	if len(want) == 0 && len(got) == 0 {
		return true
	}
	return reflect.DeepEqual(want, got)
}

func TestNormalise_ApplyPatchMultiFile(t *testing.T) { runChangeCase(t, "apply-patch-multi-file.json") }
func TestNormalise_Rename(t *testing.T)              { runChangeCase(t, "rename.json") }
func TestNormalise_Delete(t *testing.T)              { runChangeCase(t, "delete.json") }
func TestNormalise_SymlinkIntoBackend(t *testing.T)  { runChangeCase(t, "symlink-into-backend.json") }
func TestNormalise_OversizeWrite(t *testing.T)       { runChangeCase(t, "oversize-write.json") }
func TestNormalise_BashCdSed(t *testing.T)           { runChangeCase(t, "bash-cd-sed.json") }
func TestNormalise_BashRedirectVar(t *testing.T)     { runChangeCase(t, "bash-redirect-var.json") }
func TestNormalise_MCPWriteFile(t *testing.T)        { runChangeCase(t, "mcp-write-file.json") }
func TestNormalise_NotebookEdit(t *testing.T)        { runChangeCase(t, "notebook-edit.json") }

// Muse's own tool spellings: write_file {path, content}, edit_file {path,
// find, replace} and bash {command, description, workdir}. bash_input types
// into a shell that is already running and names no file, as Codex's
// write_stdin does, so it maps to no change.
func TestNormalise_MuseWriteFile(t *testing.T)      { runChangeCase(t, "muse-write-file.json") }
func TestNormalise_MuseEditFile(t *testing.T)       { runChangeCase(t, "muse-edit-file.json") }
func TestNormalise_MuseEditFileNoBody(t *testing.T) { runChangeCase(t, "muse-edit-file-no-body.json") }
func TestNormalise_MuseBashWorkdir(t *testing.T)    { runChangeCase(t, "muse-bash-workdir.json") }
func TestNormalise_MuseBashInput(t *testing.T)      { runChangeCase(t, "muse-bash-input.json") }

func TestRunDirsFollowsGitDashC(t *testing.T) {
	cwd := t.TempDir()
	for _, input := range []string{
		`{"command":"cd repo && git status"}`,
		`{"command":"git -C repo status"}`,
	} {
		dirs, ok := RunDirs("Bash", json.RawMessage(input), cwd)
		if !ok || !slices.Contains(dirs, filepath.Join(cwd, "repo")) {
			t.Errorf("RunDirs(%s) = %q, %v; want repo directory", input, dirs, ok)
		}
	}
}

func TestRunDirsAreWhereTheActionRuns(t *testing.T) {
	cwd := t.TempDir()
	sub := filepath.Join(cwd, "pkg")
	for _, tc := range []struct {
		name, tool, input string
		want              []string
		ok                bool
	}{
		{"file tool", "Write", `{"file_path":"x","content":"y"}`, []string{cwd}, true},
		{"plain command", "Bash", `{"command":"echo hi > \"$OUT\""}`, []string{cwd}, true},
		{"cd into a directory", "Bash", `{"command":"cd pkg && git apply < /dev/stdin"}`, []string{cwd, sub}, true},
		{"workdir", "bash", `{"command":"echo hi > \"$OUT\"","workdir":"pkg"}`, []string{sub}, true},
		{"cd to a variable", "Bash", `{"command":"cd \"$DIR\" && echo hi > \"$OUT\""}`, nil, false},
		{"unparseable command", "Bash", `{"command":"for f in *(N); do echo $f; done > out"}`, []string{cwd}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := RunDirs(tc.tool, json.RawMessage(tc.input), cwd)
			if ok != tc.ok || !slices.Equal(got, tc.want) {
				t.Fatalf("RunDirs = %q, %v; want %q, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
	if _, ok := RunDirs("Bash", json.RawMessage(`{"command":"pwd"}`), "relative"); ok {
		t.Fatal("a relative working directory was accepted")
	}
}

func TestExportedDirectoryRedirect(t *testing.T) {
	origin := Canonical(t.TempDir())
	scratch := filepath.Join(origin, "scratch space")
	if err := os.Mkdir(scratch, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"Bash", "exec_command"} {
		for _, join := range []string{"\n", " && "} {
			script := `export PATH="$HOME/.nvm/bin:$PATH" S='` + filepath.ToSlash(scratch) + `'
lsof -nP -iTCP:1430 -sTCP:LISTEN
cd "$S"` + join + "cat > start.mjs <<'EOF'\nhello\nEOF\nnode --input-type=module <<'EOF'\nhello\nEOF"
			key := "command"
			if tool == "exec_command" {
				key = "cmd"
			}
			input, _ := json.Marshal(map[string]string{key: script})
			dirs, ok := RunDirs(tool, input, origin)
			if !ok || !slices.Equal(dirs, []string{origin, scratch}) {
				t.Fatalf("%s directories: %v, %v", tool, dirs, ok)
			}
			got := Normalise(tool, input, origin, nil)
			want := []string{filepath.Join(scratch, "start.mjs")}
			if join == "\n" {
				want = append(want, filepath.Join(origin, "start.mjs"))
			}
			if len(got) != len(want) {
				t.Fatalf("%s changes: %+v", tool, got)
			}
			for i, path := range want {
				if got[i].CanonicalPath != path || !slices.Contains(got[i].Added, "hello") {
					t.Fatalf("%s change: %+v, want %q", tool, got[i], path)
				}
			}
		}
	}
}

// Codex reads a file header with the white space around it trimmed, except
// inside an Update section: there an indented line is text of the file, and
// so is an indented End Patch that is not the last line. The cases are what
// the Codex client did with the same patches.
func TestNormalise_PatchHeadersCodexAccepts(t *testing.T) {
	const update = "*** Update File: a.ts\n@@\n-one\n+two\n"
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"space after Add", "*** Add File: new.md\n+hi\n *** Delete File: gone.sql\n", []string{"write new.md", "delete gone.sql"}},
		{"tab after Add", "*** Add File: new.md\n+hi\n\t*** Delete File: gone.sql\n", []string{"write new.md", "delete gone.sql"}},
		{"no-break space after Add", "*** Add File: new.md\n+hi\n\u00a0*** Delete File: gone.sql\n", []string{"write new.md", "delete gone.sql"}},
		{"Update after Add", "*** Add File: new.md\n+hi\n  " + update, []string{"write new.md", "edit a.ts"}},
		{"Add after Delete", "*** Delete File: gone.sql\n  *** Add File: new.md\n+hi\n", []string{"delete gone.sql", "write new.md"}},
		{"Update after Delete", "*** Delete File: gone.sql\n\t" + update, []string{"delete gone.sql", "edit a.ts"}},
		{"first header", "  *** Delete File: gone.sql\n", []string{"delete gone.sql"}},
		{"CRLF line ends", "*** Add File: new.md\r\n+hi\r\n *** Delete File: gone.sql\r\n", []string{"write new.md", "delete gone.sql"}},
		{"context after Update", update + " *** Delete File: gone.sql\n", []string{"edit a.ts"}},
		{"context instead of a move", "*** Update File: a.ts\n *** Move to: b.ts\n@@\n-one\n+two\n", []string{"edit a.ts"}},
		{"header at the line start after Update", update + "*** Delete File: gone.sql\n", []string{"edit a.ts", "delete gone.sql"}},
		{"End Patch as context", update + " *** End Patch\n*** Delete File: gone.sql\n", []string{"edit a.ts", "delete gone.sql"}},
		{"header text in added lines", "*** Add File: new.md\n+*** Delete File: gone.sql\n+ *** Delete File: gone.sql\n", []string{"write new.md"}},
	} {
		for _, end := range []string{"*** End Patch", " *** End Patch\n\n"} {
			t.Run(c.name+strings.TrimRight(end, "\n"), func(t *testing.T) {
				root, _ := buildTree(t, map[string]string{"a.ts": "one\n", "gone.sql": "x\n"}, nil)
				input, err := json.Marshal(map[string]string{"command": "*** Begin Patch\n" + c.body + end})
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, fc := range Normalise("apply_patch", input, root, nil) {
					got = append(got, string(fc.Op)+" "+filepath.Base(fc.Path))
					if fc.Coverage != CoverageFull {
						t.Errorf("%s: coverage %s: %s", fc.Path, fc.Coverage, fc.Reason)
					}
				}
				if !slices.Equal(got, c.want) {
					t.Fatalf("changes = %q, want %q", got, c.want)
				}
			})
		}
	}
}

// A patch that is not read in full still names every file it may change, and
// reports none as read.
func TestNormalise_UnreadPatchNamesIndentedHeaders(t *testing.T) {
	const update = "*** Update File: a.ts\n@@\n-one\n+two\n"
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"over the size limit", "*** Add File: new.md\n+" + strings.Repeat("x", 600<<10) + "\n *** Delete File: gone.sql\n", []string{"new.md", "gone.sql"}},
		{"over the size limit with context", "*** Update File: a.ts\n@@\n+" + strings.Repeat("x", 600<<10) + "\n *** Delete File: other.sql\n", []string{"a.ts"}},
		{"unknown directive", "*** Add File: new.md\n+hi\n *** Delete File: gone.sql\n*** Other: x\n", []string{"new.md", "gone.sql"}},
		{"tab after Update, which Codex refuses", update + "\t*** Delete File: gone.sql\n", []string{"a.ts"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root, _ := buildTree(t, map[string]string{"a.ts": "one\n", "gone.sql": "x\n"}, nil)
			input, err := json.Marshal(map[string]string{"command": "*** Begin Patch\n" + c.body + "*** End Patch"})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, fc := range Normalise("apply_patch", input, root, nil) {
				got = append(got, filepath.Base(fc.Path))
				if fc.Coverage != CoveragePathOnly || fc.Reason == "" {
					t.Errorf("%s: coverage %s, reason %q", fc.Path, fc.Coverage, fc.Reason)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("paths = %q, want %q", got, c.want)
			}
		})
	}
}
