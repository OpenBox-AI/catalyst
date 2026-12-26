package shellcmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExportedDirectory(t *testing.T) {
	origin, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(origin, "dest")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.ToSlash(dir)
	prefix := "export S='" + path + "'; "
	suffix := `cd "$S"; cat > marker.txt`
	e := Effect(Parse(prefix+suffix, origin, testHome))
	if len(e.Changes) != 2 || e.Changes[0].Path != filepath.Join(dir, "marker.txt") || e.Changes[1].Path != filepath.Join(origin, "marker.txt") {
		t.Fatalf("unconditional cd: %+v", e)
	}
	for _, pipeline := range []string{"echo test | cat", "echo test | sort | wc", "printf abc | wc -c", "printf z | sort"} {
		parsed := Parse(prefix+`cd "$S" && `+pipeline+" > marker.txt", origin, testHome)
		writes, ok := Writes(parsed)
		if !ok || len(writes) != 1 || writes[0].Path != filepath.Join(dir, "marker.txt") {
			t.Errorf("guarded pipeline %q: %+v, %v", pipeline, writes, ok)
		}
	}
	for _, script := range []string{
		prefix + suffix + "; read S",
		prefix + "printf -v S /tmp; " + suffix,
		prefix + "printf 'abc%n' S; " + suffix,
		prefix + `cd "$S"; echo test | sh > marker.txt`,
		"export PATH=$(pwd):$PATH S='" + path + "'; " + suffix,
		prefix + "S=$(pwd); " + suffix,
		prefix + "read S; " + suffix,
		prefix + "if true; then S=/tmp; fi; " + suffix,
		prefix + "(S=/tmp); " + suffix,
		prefix + `cd "${!S}"; cat > marker.txt`,
		"export S=$(pwd); " + suffix,
		"export S='" + path + "/missing'; " + suffix,
		"export -n S='" + path + "'; " + suffix,
		"declare -n S=X; " + prefix + suffix,
		"export S='" + path + "' X=$(pwd); " + suffix,
		"export PWD='" + path + `'; cd "$PWD"; cat > marker.txt`,
		prefix + "rm -rf dest; " + suffix,
	} {
		if e := Effect(Parse(script, origin, testHome)); !e.Unreadable() {
			t.Errorf("resolved uncertain destination in %q: %+v", script, e)
		}
	}
	link := filepath.Join(origin, "symlink")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip(err)
	}
	if e := Effect(Parse("export S='"+filepath.ToSlash(link)+"'; "+suffix, origin, testHome)); !e.Unreadable() {
		t.Errorf("followed mutable symlink: %+v", e)
	}
}
