package constraints

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// indexEnv points the OpenBox home at a temp dir and keeps the developer's
// git config (signing, hooks, templates) out of the test repos.
func indexEnv(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return home
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	full := append([]string{"-C", dir, "-c", "user.name=openbox-test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false"}, args...)
	out, err := exec.Command("git", full...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// fixtureRepo copies testdata/componentindex into a fresh repo with one
// commit and returns the repo dir.
func fixtureRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join("testdata", "componentindex")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(dir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	gitT(t, dir, "init", "-q", "-b", "main")
	gitT(t, dir, "add", "-A")
	gitT(t, dir, "commit", "-q", "-m", "fixture")
	return dir
}

func TestBuildIndex_Fixture(t *testing.T) {
	indexEnv(t)
	repo := fixtureRepo(t)
	// An untracked component is indexed too: the index describes the working
	// tree a session edits, not only what is committed.
	if err := os.WriteFile(filepath.Join(repo, "src", "components", "Draft.tsx"),
		[]byte("export const Draft = ({ note }: { note: string }) => <aside>{note}</aside>;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	idx, err := BuildIndex(repo)
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	head := gitT(t, repo, "rev-parse", "HEAD")
	if idx.Commit != head || idx.SchemaVersion != IndexSchemaVersion || idx.RetrieverVersion != RetrieverVersion || idx.Repo == "" {
		t.Errorf("header = %+v, want commit %s", idx, head)
	}

	want := []Component{
		{Name: "Card", Path: "src/components/Card.jsx", Props: []string{"children", "footer", "title"}, Tags: []string{"Footer", "h2", "section"}},
		{Name: "Draft", Path: "src/components/Draft.tsx", Props: []string{"note"}, Tags: []string{"aside"}},
		{Name: "LoginForm", Path: "src/components/LoginForm.tsx", Props: []string{"error", "onSubmit"}, Tags: []string{"Button", "div", "form", "p"}},
		{Name: "Button", Path: "src/components/ui/Button.tsx", Props: []string{"disabled", "label", "onClick", "variant"}, Tags: []string{"Spinner", "button"}},
		{Name: "IconButton", Path: "src/components/ui/IconButton.tsx", Props: []string{"aria-label", "icon", "onClick", "size"}, Tags: []string{"Icon.Svg", "button"}},
		{Name: "LoginPage", Path: "src/pages/Login.tsx", Props: []string{}, Tags: []string{"LoginForm"}},
	}
	if !reflect.DeepEqual(idx.Components, want) {
		t.Errorf("components:\n got  %+v\n want %+v", idx.Components, want)
	}

	// BuildIndex only parses; nothing is cached until RebuildIndex runs.
	if _, err := LoadIndex(repo); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadIndex before any rebuild = %v, want ErrNotExist", err)
	}
}

func TestIndexLock_SingleBuilder(t *testing.T) {
	home := indexEnv(t)
	repo := fixtureRepo(t)
	loc, err := locateIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(loc.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, want := loc.dir, filepath.Join(home, "index"); got != want {
		t.Errorf("index dir = %s, want %s", got, want)
	}
	if len(loc.key) != 8 {
		t.Errorf("repo key %q is not 8 hex characters", loc.key)
	}

	// Another builder holds the repo's lock: this one exits without writing.
	held := flock.New(loc.lockPath())
	if ok, err := held.TryLock(); err != nil || !ok {
		t.Fatalf("take lock: %v %v", ok, err)
	}
	if _, _, err := RebuildIndex(repo); !errors.Is(err, ErrIndexBusy) {
		t.Fatalf("RebuildIndex under a held lock = %v, want ErrIndexBusy", err)
	}
	if _, err := os.Stat(loc.indexPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a second builder wrote %s: %v", loc.indexPath(), err)
	}
	if err := held.Unlock(); err != nil {
		t.Fatal(err)
	}

	idx, path, err := RebuildIndex(repo)
	if err != nil || path != loc.indexPath() || len(idx.Components) == 0 {
		t.Fatalf("RebuildIndex after release = %d comps, %s, %v", len(idx.Components), path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 && os.PathSeparator == '/' {
		t.Errorf("index mode = %v, want 0600", perm)
	}
	got, err := LoadIndex(repo)
	if err != nil || !reflect.DeepEqual(got.Components, idx.Components) {
		t.Errorf("LoadIndex = %v, %v", got.Components, err)
	}
}

func TestIndexEviction_KeepsHeads(t *testing.T) {
	indexEnv(t)
	repo := fixtureRepo(t)
	var commits []string
	for i := range 5 {
		if err := os.WriteFile(filepath.Join(repo, "n.txt"), []byte{byte('a' + i)}, 0o644); err != nil {
			t.Fatal(err)
		}
		gitT(t, repo, "add", "n.txt")
		gitT(t, repo, "commit", "-q", "-m", "c")
		commits = append(commits, gitT(t, repo, "rev-parse", "HEAD"))
	}
	loc, err := locateIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(loc.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(name string, age time.Duration) string {
		p := filepath.Join(loc.dir, name)
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		mt := time.Now().Add(-age)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
		return name
	}
	file := func(commit string) string { return loc.key + "-" + commit + ".json" }

	// Case 1: two worktrees (main at commits[4], one at commits[1]); index
	// files for a commit no worktree has, and another repo's file.
	wt1 := filepath.Join(t.TempDir(), "wt1")
	gitT(t, repo, "worktree", "add", "-q", "--detach", wt1, commits[1])
	put(file(commits[1]), time.Hour)
	put(file(commits[0]), time.Minute)
	put(file(commits[2]), 2*time.Hour)
	other := put("deadbeef-"+commits[0]+".json", 3*time.Hour)

	if _, _, err := RebuildIndex(repo); err != nil {
		t.Fatal(err)
	}
	assertIndexFiles(t, loc.dir, []string{file(commits[1]), file(commits[4]), other})

	// Case 2: five worktree heads, all indexed: at most 3 are kept, the one
	// just built plus the two most recently written.
	for i, c := range []string{commits[0], commits[2], commits[3]} {
		gitT(t, repo, "worktree", "add", "-q", "--detach", filepath.Join(t.TempDir(), "wt"), c)
		put(file(c), time.Duration(10+i)*time.Minute)
	}
	put(file(commits[1]), 2*time.Hour)
	put(file(commits[0]), 5*time.Minute)
	put(file(commits[2]), 1*time.Minute)
	put(file(commits[3]), 3*time.Hour)
	if _, _, err := RebuildIndex(repo); err != nil {
		t.Fatal(err)
	}
	assertIndexFiles(t, loc.dir, []string{file(commits[0]), file(commits[2]), file(commits[4]), other})
}

func assertIndexFiles(t *testing.T, dir string, want []string) {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(matches))
	for _, m := range matches {
		got = append(got, filepath.Base(m))
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("index files:\n got  %v\n want %v", got, want)
	}
}

func TestComponentIndexRefreshReparsesChangedFiles(t *testing.T) {
	indexEnv(t)
	repo := fixtureRepo(t)
	if ok, err := RefreshIndex(repo, "src/components/NewButton.tsx"); ok || err != nil {
		t.Fatalf("refresh with no cached index = %v, %v; want a no-op", ok, err)
	}
	if _, _, err := RebuildIndex(repo); err != nil {
		t.Fatal(err)
	}
	loc, err := locateIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	held := flock.New(loc.lockPath())
	if ok, err := held.TryLock(); err != nil || !ok {
		t.Fatalf("take lock: %v %v", ok, err)
	}
	if _, err := RefreshIndex(repo, "src/components/Card.jsx"); !errors.Is(err, ErrIndexBusy) {
		t.Errorf("RefreshIndex while a builder holds the lock = %v, want ErrIndexBusy", err)
	}
	_ = held.Unlock()
	nb := filepath.Join(repo, "src", "components", "NewButton.tsx")
	if err := os.WriteFile(nb, []byte("export function NewButton({ label, onClick }) { return <button>{label}</button>; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Card loses its export; the absolute path form is accepted as well.
	if err := os.WriteFile(filepath.Join(repo, "src", "components", "Card.jsx"), []byte("function Card() { return null; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := RefreshIndex(repo, nb, "src/components/Card.jsx")
	if !ok || err != nil {
		t.Fatalf("RefreshIndex = %v, %v", ok, err)
	}
	idx, err := LoadIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range idx.Components {
		names = append(names, c.Name)
	}
	if want := []string{"LoginForm", "NewButton", "Button", "IconButton", "LoginPage"}; !reflect.DeepEqual(names, want) {
		t.Errorf("after refresh: %v, want %v", names, want)
	}
	if _, err := RefreshIndex(repo, filepath.Join(t.TempDir(), "Outside.tsx")); err == nil {
		t.Error("a file outside the repo was accepted")
	}
}

func TestComponentIndexStaleSchemaIsAMiss(t *testing.T) {
	indexEnv(t)
	repo := fixtureRepo(t)
	_, path, err := RebuildIndex(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"schema_version":0,"retriever_version":"lex-0"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIndex(repo); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("LoadIndex of an old schema = %v, want ErrNotExist", err)
	}
	if IndexCached(repo) {
		t.Error("IndexCached reports an old-schema file as cached")
	}
	if IndexCached(t.TempDir()) {
		t.Error("IndexCached reports a cache for a directory that is not a repo")
	}
}

func TestComponentIndexParserEdgeForms(t *testing.T) {
	src := `
export default class Legacy extends React.Component<LegacyProps> { render() { return <div/>; } }
interface LegacyProps { title: string; [key: string]: unknown }
export const Memo = memo(function Inner({ a }) { return <b/>; });
export const Typed: React.FC<TypedProps> = ({ x, y = "<Q>" }) => <i/>;
type TypedProps = Base & { x: number } & {
  y?: string;
};
export async function* Gen() {}
export const Styled = styled.div` + "`color: red;`" + `;
let s = 'it\'s <Fake';
`
	got := parseComponents("x.tsx", []byte(src))
	want := []Component{
		{Name: "Legacy", Path: "x.tsx", Props: []string{"title"}, Tags: []string{"b", "div", "i"}},
		{Name: "Memo", Path: "x.tsx", Props: []string{"a"}, Tags: []string{"b", "div", "i"}},
		{Name: "Styled", Path: "x.tsx", Props: []string{}, Tags: []string{"b", "div", "i"}},
		{Name: "Typed", Path: "x.tsx", Props: []string{"x", "y"}, Tags: []string{"b", "div", "i"}},
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Name < got[j].Name })
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parse:\n got  %+v\n want %+v", got, want)
	}
}
