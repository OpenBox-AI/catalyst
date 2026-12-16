package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// runLMSIndex builds the component index for one repo's HEAD and caches it
// under <OpenBox home>/index/. SessionStart starts it detached on a cache
// miss; a developer may also run it by hand. Only one builder per repo runs:
// a second one finds the index lock held and exits 0 without building.
func (a *app) runLMSIndex(args []string) int {
	fs := a.newFlagSet("openbox lms index")
	repo := fs.String("repo", "", "the git repository to index")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	switch {
	case fs.NArg() > 0:
		return a.errorf("`openbox lms index` takes no arguments")
	case *repo == "":
		return a.errorf("--repo is required")
	}
	dir, err := filepath.Abs(*repo)
	if err != nil {
		return a.errorf("--repo: %v", err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return a.errorf("--repo %s is not a directory", dir)
	}
	start := time.Now()
	idx, path, err := constraints.RebuildIndex(dir)
	switch {
	case errors.Is(err, constraints.ErrIndexBusy):
		fmt.Fprintf(a.stderr, "openbox lms index: another build of %s is running; nothing to do\n", dir)
		return exitOK
	case err != nil:
		return a.errorf("component index: %v", err)
	}
	fmt.Fprintf(a.stdout, "indexed %d components at %s in %d ms: %s\n",
		len(idx.Components), shortSHA(idx.Commit), time.Since(start).Milliseconds(), path)
	return exitOK
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}
