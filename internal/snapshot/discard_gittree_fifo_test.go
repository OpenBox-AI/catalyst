//go:build !windows

package snapshot

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO an earlier call planted where git keeps its config (the tree's
// config, a .git pointer file, a linked worktree's back-link, commondir,
// config.worktree or the common config) never blocks the check: it returns
// promptly, and a tree it cannot read is not a throwaway tree.
func TestDiscardTargetNeverBlocksOnAFIFO(t *testing.T) {
	root := t.TempDir()
	mkdir := func(p string) {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, body string) {
		mkdir(filepath.Dir(p))
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fifo := func(p string) {
		mkdir(filepath.Dir(p))
		if err := syscall.Mkfifo(p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// linked sets up a linked worktree at tree whose git dir has one FIFO.
	linked := func(tree, fifoName string) {
		gitdir := filepath.Join(root, filepath.Base(tree)+"-main", ".git", "worktrees", "w")
		files := map[string]string{
			"gitdir":    filepath.Join(tree, ".git") + "\n",
			"commondir": "../..\n",
		}
		for name, body := range files {
			if name == fifoName {
				fifo(filepath.Join(gitdir, name))
			} else {
				write(filepath.Join(gitdir, name), body)
			}
		}
		write(filepath.Join(tree, ".git"), "gitdir: "+gitdir+"\n")
		switch fifoName {
		case "config.worktree":
			fifo(filepath.Join(gitdir, "config.worktree"))
		case "common config":
			fifo(filepath.Join(gitdir, "..", "..", "config"))
		}
	}
	fifo(filepath.Join(root, "config", ".git", "config"))
	fifo(filepath.Join(root, "pointer", ".git"))
	linked(filepath.Join(root, "backlink"), "gitdir")
	linked(filepath.Join(root, "commondir"), "commondir")
	linked(filepath.Join(root, "worktreeconfig"), "config.worktree")
	linked(filepath.Join(root, "commonconfig"), "common config")
	for _, name := range []string{"config", "pointer", "backlink", "commondir", "worktreeconfig", "commonconfig"} {
		done := make(chan bool, 1)
		go func() {
			_, ok := DiscardTargets(discardTestInput(`git -C ` + filepath.Join(root, name) + ` checkout -- .`))
			done <- ok
		}()
		select {
		case ok := <-done:
			if ok {
				t.Errorf("%s: a tree whose git files cannot be read was covered", name)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: the check blocked on a FIFO", name)
		}
	}
}
