//go:build darwin || linux

package sysinfo

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

var t0Print = time.Unix(1700000000, 0)

func TestCodePrintChangesWithTheCode(t *testing.T) {
	for _, git := range []bool{true, false} {
		dir := t.TempDir()
		write := func(name, text string) {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write("shard.sh", "one")
		write("lib.go", "one")
		repo := ""
		if git {
			repo = dir
			for _, a := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--no-verify", "-m", "x"}} {
				cmd := exec.Command("git", append([]string{"-C", dir, "-c", "core.hooksPath=/dev/null"}, a...)...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v\n%s", a, err, out)
				}
			}
		}
		print := func() string { return CodePrint(repo, dir, []string{"shard.sh"}, 10*time.Second) }
		first := print()
		if first == "" || print() != first {
			t.Fatalf("git=%v: not stable: %q", git, first)
		}
		if err := os.Chtimes(filepath.Join(dir, "lib.go"), t0Print, t0Print); err != nil {
			t.Fatal(err)
		}
		if print() != first {
			t.Errorf("git=%v: a new time alone counts as a change", git)
		}
		write("lib.go", "two")
		second := print()
		if second == first {
			t.Errorf("git=%v: an edit is not seen", git)
		}
		write("lib.go", "ten")
		if third := print(); third == second {
			t.Errorf("git=%v: a second edit of the same size is not seen", git)
		}
		write("new.go", "x")
		if print() == second {
			t.Errorf("git=%v: a new file is not seen", git)
		}
	}
}

// project is a Git repository a test controls down to its configuration.
type project struct {
	t      *testing.T
	dir    string
	marker string // exists once a program the project names has run
}

func newProject(t *testing.T) project {
	t.Helper()
	p := project{t, t.TempDir(), filepath.Join(t.TempDir(), "ran")}
	p.git("init", "-q")
	return p
}

func (p project) git(args ...string) {
	p.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", p.dir, "-c", "core.hooksPath=/dev/null", "-c", "protocol.file.allow=always",
		"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		p.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func (p project) write(name, text string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, name), []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p project) print() string { return CodePrint(p.dir, p.dir, nil, 10*time.Second) }

func (p project) untouched(what string) {
	p.t.Helper()
	if _, err := os.Stat(p.marker); err == nil {
		p.t.Errorf("%s: a program the project names ran", what)
		_ = os.Remove(p.marker)
	}
}

// filtered is a project whose committed f.txt has the attribute filter=<driver>.
func filtered(t *testing.T, driver string) project {
	p := newProject(t)
	p.write("f.txt", "ab")
	p.git("add", ".")
	p.git("commit", "-q", "-m", "x")
	p.write(".gitattributes", "*.txt filter="+driver+"\n")
	return p
}

// A project's own configuration names the programs of a content filter, and git status starts them
// to compare a file. Reading the code for a runaway command must not.
func TestCodePrintStartsNoContentFilter(t *testing.T) {
	for _, key := range []string{"clean", "process"} {
		for _, driver := range []string{"x", "has space", "a.b", "a=b"} {
			p := filtered(t, driver)
			p.git("config", "filter."+driver+"."+key, "touch '"+p.marker+"'; cat")
			p.git("config", "filter."+driver+".required", "true")
			p.write("f.txt", "cd") // the same size, so Git has to compare the content
			first := p.print()
			p.untouched(key + " of " + driver)
			if first == "" || p.print() != first {
				t.Errorf("%s of %q: not stable: %q", key, driver, first)
			}
			p.write("f.txt", "ef")
			second := p.print()
			if second == first {
				t.Errorf("%s of %q: an edit is not seen", key, driver)
			}
			p.write("new.txt", "x")
			if p.print() == second {
				t.Errorf("%s of %q: a new file is not seen", key, driver)
			}
			p.untouched(key + " of " + driver)
		}
	}
}

func TestCodePrintStartsNoFilterFromOtherConfiguration(t *testing.T) {
	for _, from := range []string{"included", "global", "worktree"} {
		p := filtered(t, "x")
		section := "[filter \"x\"]\n\tclean = touch '" + p.marker + "'; cat\n"
		file := filepath.Join(t.TempDir(), "config")
		if err := os.WriteFile(file, []byte(section), 0o600); err != nil {
			t.Fatal(err)
		}
		switch from {
		case "included":
			p.git("config", "include.path", file)
		case "global":
			t.Setenv("GIT_CONFIG_GLOBAL", file)
		case "worktree":
			t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
			p.git("config", "extensions.worktreeConfig", "true")
			p.git("config", "--worktree", "filter.x.clean", "touch '"+p.marker+"'; cat")
		}
		p.write("f.txt", "cd")
		if p.print() == "" {
			t.Errorf("%s: the code was not read", from)
		}
		p.untouched(from)
	}
}

// Git checks a submodule with the submodule's own configuration.
func TestCodePrintReadsASubmoduleWithoutItsFilters(t *testing.T) {
	lib, p := filtered(t, "y"), newProject(t)
	lib.git("add", ".")
	lib.git("commit", "-q", "-m", "attributes")
	p.git("submodule", "--quiet", "add", lib.dir, "lib")
	p.git("commit", "-q", "-m", "lib")
	sub := project{t, filepath.Join(p.dir, "lib"), p.marker}
	sub.git("config", "filter.y.clean", "touch '"+p.marker+"'; cat")
	before := p.print()
	sub.write("f.txt", "cd")
	first := p.print()
	if before == "" || first == before || p.print() != first {
		t.Errorf("an edit in the submodule gave %q after %q", first, before)
	}
	sub.write("f.txt", "ef")
	if p.print() == first {
		t.Error("a second edit in the submodule is not seen")
	}
	p.untouched("submodule")
}

// A partial clone fetches an object it lacks, through a program its configuration names.
func TestCodePrintFetchesNothing(t *testing.T) {
	p := newProject(t)
	p.write("f.txt", "ab")
	p.git("add", ".")
	p.git("commit", "-q", "-m", "x")
	p.git("config", "remote.origin.url", "ssh://example.invalid/x")
	p.git("config", "remote.origin.promisor", "true")
	p.git("config", "extensions.partialClone", "origin")
	p.git("config", "core.repositoryFormatVersion", "1")
	p.git("config", "core.sshCommand", "touch '"+p.marker+"'; false")
	objects, err := filepath.Glob(filepath.Join(p.dir, ".git", "objects", "??"))
	if err != nil || len(objects) == 0 {
		t.Fatal("no objects", err)
	}
	head, err := exec.Command("git", "-C", p.dir, "rev-parse", "HEAD^{tree}").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(p.dir, ".git", "objects", string(head[:2]), string(head[2:40]))); err != nil {
		t.Fatal(err)
	}
	p.print()
	p.untouched("fetch")
}

// Git LFS leaves a file whose time is new unlisted once any Git command has looked at it.
func TestCodePrintDoesNotChangeWhenGitRefreshesItsIndex(t *testing.T) {
	p := filtered(t, "lfs")
	p.git("config", "filter.lfs.clean", "sed s/work/stored/")
	p.write("f.txt", "work")
	p.git("add", ".")
	p.git("commit", "-q", "-m", "attributes")
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(p.dir, "f.txt"), later, later); err != nil {
		t.Fatal(err)
	}
	before := p.print()
	p.git("status")
	if after := p.print(); before == "" || after != before {
		t.Errorf("the print went from %q to %q, and no file changed", before, after)
	}
	if err := os.Chtimes(filepath.Join(p.dir, "f.txt"), later.Add(time.Hour), later.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if p.print() != before {
		t.Error("a new time alone counts as a change")
	}
	if err := os.Chmod(filepath.Join(p.dir, "f.txt"), 0o700); err != nil {
		t.Fatal(err)
	}
	if p.print() == before {
		t.Error("a file made executable is not seen")
	}
	before = p.print()
	p.write("f.txt", "krow")
	if p.print() == before {
		t.Error("an edit is not seen")
	}
}

func TestCodePrintReadsManySubmodulesInTime(t *testing.T) {
	lib, p := newProject(t), newProject(t)
	lib.write("f.txt", "ab")
	lib.git("add", ".")
	lib.git("commit", "-q", "-m", "x")
	for i := range 24 {
		p.git("submodule", "--quiet", "add", lib.dir, fmt.Sprintf("lib%d", i))
	}
	first := p.print()
	if first == "" || p.print() != first {
		t.Fatalf("the print is not steady: %q", first)
	}
	sub := project{t, filepath.Join(p.dir, "lib17"), p.marker}
	sub.write("f.txt", "cd")
	start := time.Now()
	if p.print() == first {
		t.Error("an edit in one of many submodules is not seen")
	}
	t.Logf("24 submodules: %v", time.Since(start))
}

// [filter ""] is a driver too, which "filter=" selects.
func TestCodePrintStartsNoFilterWithAnEmptyName(t *testing.T) {
	p := filtered(t, "")
	p.git("config", "filter..clean", "touch '"+p.marker+"'; cat")
	p.write("f.txt", "cd")
	if p.print() == "" {
		t.Error("no print")
	}
	p.untouched("empty name")
}
