package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// A hook returns before the detached workers it started: the goal memory, rule
// and judge helpers, the FinOps worker, the snapshot prune and the realtime
// flusher. A worker that has started but has not reached its first trace
// record or its shared home lease leaves nothing on disk to wait for, and its
// first trace record creates the trace folder again. So a fixture folder may
// be removed only once the operating system reports that the commands it ran,
// and every process they started, have exited. hookChildren holds that report:
// an inherited pipe where descriptors pass down the process tree, a job object
// on Windows.

// hookChildrenWait only turns a worker that never exits into a failure instead
// of a hung test.
const hookChildrenWait = 2 * time.Minute

var hookChildrenByHome sync.Map // OpenBox home -> *hookChildren

// awaitHookChildren makes the test wait, before it removes any folder it has
// already created, for every process started by the commands it tracks.
func awaitHookChildren(t *testing.T) *hookChildren {
	t.Helper()
	children, err := newHookChildren()
	if err != nil {
		t.Fatalf("track hook processes: %v", err)
	}
	t.Cleanup(func() { children.wait(t) })
	return children
}

// awaitHookChildrenOf is awaitHookChildren for a fixture whose commands name
// home in their environment, where trackHookChildren finds it.
func awaitHookChildrenOf(t *testing.T, home string) {
	t.Helper()
	children := awaitHookChildren(t)
	hookChildrenByHome.Store(home, children)
	t.Cleanup(func() { hookChildrenByHome.Delete(home) })
}

// trackHookChildren must be called on a fixture command after its environment
// and input are set and before it starts.
func trackHookChildren(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	hookChildrenOf(t, cmd.Env).track(cmd)
}

func hookChildrenOf(t *testing.T, env []string) *hookChildren {
	t.Helper()
	home := ""
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, devconfig.EnvHome+"="); ok {
			home = value
		}
	}
	children, ok := hookChildrenByHome.Load(home)
	if !ok {
		t.Fatalf("no fixture waits for the processes of a command with OpenBox home %q", home)
	}
	return children.(*hookChildren)
}

const (
	hookChildrenRole = "OPENBOX_TEST_HOOK_CHILDREN_ROLE"
	hookChildrenFile = "OPENBOX_TEST_HOOK_CHILDREN_FILE"
)

// TestHookChildrenWaitsForADetachedWorker runs a command that starts a
// detached worker and returns at once. The worker writes only later, so its
// file exists after the wait only if the wait covered it.
func TestHookChildrenWaitsForADetachedWorker(t *testing.T) {
	path := os.Getenv(hookChildrenFile)
	switch os.Getenv(hookChildrenRole) {
	case "hook":
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		worker := exec.Command(os.Args[0], "-test.run=^TestHookChildrenWaitsForADetachedWorker$")
		worker.Env = append(os.Environ(), hookChildrenRole+"=worker")
		detachFinopsWorker(worker)
		if err := worker.Start(); err != nil {
			t.Fatal(err)
		}
		return
	case "worker":
		time.Sleep(time.Second)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	path = filepath.Join(t.TempDir(), "written-late")
	children := awaitHookChildren(t)
	hook := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHookChildrenWaitsForADetachedWorker$")
	hook.Env = append(os.Environ(), hookChildrenRole+"=hook", hookChildrenFile+"="+path)
	hook.Stdin = strings.NewReader("payload")
	children.track(hook)
	if out, err := hook.CombinedOutput(); err != nil {
		t.Fatalf("hook: %v\n%s", err, out)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("the worker did not outlive its hook: %v", err)
	}
	children.wait(t)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the wait ended before the detached worker: %v", err)
	}
}
