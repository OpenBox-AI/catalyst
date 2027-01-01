package hookflow

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/snapshot"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t",
		"GIT_COMMITTER_EMAIL=t@example.invalid", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// gitRepoWithEdit is a work tree with one commit and an uncommitted edit.
func gitRepoWithEdit(t *testing.T, repo string) {
	t.Helper()
	// The fixture is a plain checkout. Tests covering redirected Git settings
	// add those variables after creating it.
	for _, field := range os.Environ() {
		name, _, _ := strings.Cut(field, "=")
		if name == "GIT_CONFIG_COUNT" || strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_") {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "first")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("uncommitted work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func lockdown(t *testing.T, dir string) {
	t.Helper()
	if err := settings.Save(dir, settings.File{Version: settings.FileVersion, Preset: "lockdown"}); err != nil {
		t.Fatal(err)
	}
}

func TestSnapshotLetsALocalDiscardRunAndRecordsIt(t *testing.T) {
	home, dir, repo := safetyHome(t, devconfig.ModeCloud)
	lockdown(t, dir)
	gitRepoWithEdit(t, repo)

	denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git checkout -- .")))
	if denied || out != "" {
		t.Fatalf("a snapshotted discard was stopped: denied=%v out=%q", denied, out)
	}
	snaps, err := snapshot.List(home)
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots = %+v (%v)", snaps, err)
	}
	if snaps[0].ToolUseID != "toolu_1" || snaps[0].Session != "sess-safety" || len(snaps[0].Trigger) == 0 {
		t.Fatalf("snapshot = %+v", snaps[0])
	}
	for _, record := range findings(t, dir) {
		if record.Safety["rule_id"] == "dangerous_commands/git-checkout-discard" {
			t.Fatal("backup recognition generated a retired security finding")
		}
	}

	// The restore puts the edit back after the command ran.
	gitIn(t, repo, "checkout", "--", ".")
	plan, err := snapshot.PlanRestore(context.Background(), home, snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := snapshot.Apply(context.Background(), snapshot.Options{Home: home}, plan, false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "uncommitted work\n" {
		t.Fatalf("a.txt = %q", b)
	}
}

func TestSnapshotAlsoCoversResetHardAndCleanTogether(t *testing.T) {
	home, dir, repo := safetyHome(t, devconfig.ModeCloud)
	lockdown(t, dir)
	gitRepoWithEdit(t, repo)
	if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git reset --hard && git clean -fd"))); denied {
		t.Fatalf("stopped: %s", out)
	}
	if snaps, _ := snapshot.List(home); len(snaps) != 1 {
		t.Fatalf("one work tree is saved once, got %d snapshots", len(snaps))
	}
}

func TestSnapshotNeverCoversWhatItCannotUndo(t *testing.T) {
	cases := map[string]string{
		"a push in the same command":     "git reset --hard && git push origin main",
		"a delete outside the work tree": "git checkout -- . && rm -rf /var/openbox-never-there",
		"a remote command":               "git reset --hard && ssh host 'true'",
	}
	for name, cmd := range cases {
		t.Run(name, func(t *testing.T) {
			home, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			runSafety(t, toolCall(repo, "Bash", bashInput(cmd)))
			if snaps, _ := snapshot.List(home); len(snaps) != 0 {
				t.Fatalf("a snapshot was taken for actions the backup cannot represent: %+v", snaps)
			}
		})
	}
}

func TestSnapshotSkipsNonRepositoryWithoutChangingATRVerdict(t *testing.T) {
	home, dir, repo := safetyHome(t, devconfig.ModeCloud)
	lockdown(t, dir)
	denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git reset --hard HEAD~1")))
	if denied || out != "" {
		t.Fatalf("denied=%v out=%q", denied, out)
	}
	if snaps, _ := snapshot.List(home); len(snaps) != 0 {
		t.Fatalf("snapshots = %+v", snaps)
	}
}

func TestSnapshotFailureDoesNotChangeATRVerdict(t *testing.T) {
	for name, fail := range map[string]error{"over the cap": snapshot.ErrTooLarge, "too slow": snapshot.ErrTimeout, "git missing": snapshot.ErrNoGit} {
		t.Run(name, func(t *testing.T) {
			_, dir, repo := safetyHome(t, devconfig.ModeCloud)
			lockdown(t, dir)
			gitRepoWithEdit(t, repo)
			old := takeSnapshot
			takeSnapshot = func(context.Context, snapshot.Options, string) (snapshot.Snapshot, error) {
				return snapshot.Snapshot{}, fail
			}
			t.Cleanup(func() { takeSnapshot = old })
			if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git checkout -- ."))); denied || out != "" {
				t.Fatalf("the backup failure changed the ATR verdict: %v %q", denied, out)
			}
		})
	}
}

func TestSnapshotCanBeTurnedOff(t *testing.T) {
	home, dir, repo := safetyHome(t, devconfig.ModeCloud)
	lockdown(t, dir)
	gitRepoWithEdit(t, repo)
	t.Setenv(EnvSnapshots, "0")
	if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput("git checkout -- ."))); denied || out != "" {
		t.Fatalf("disabling snapshots changed the ATR verdict: %v %q", denied, out)
	}
	if snaps, _ := snapshot.List(home); len(snaps) != 0 {
		t.Fatalf("snapshots = %+v", snaps)
	}
}

func TestSnapshotDoesNotOverrideAnATRDeny(t *testing.T) {
	home, _, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	settingstest.LockAtBlock(t, threatChecks...)
	gitRepoWithEdit(t, repo)
	in := toolCall(repo, "Bash", bashInput("git checkout -- color-code-violet"))
	if denied, out := runSafety(t, in); !denied || !strings.Contains(out, runtimeDenyRule) {
		t.Fatalf("backup recognition overrode ATR: %v %q", denied, out)
	}
	if snaps, _ := snapshot.List(home); len(snaps) != 0 {
		t.Fatalf("snapshots = %+v, want no backup for a denied call", snaps)
	}
}

// A deletion that the checks allow is backed up, and a deletion beside a
// discard too.
func TestSnapshotBeforeADeletion(t *testing.T) {
	for _, command := range []string{"rm -f new.txt", "git checkout -- . && rm -f new.txt"} {
		home, _, repo := safetyHome(t, devconfig.ModeStandalone)
		gitRepoWithEdit(t, repo)
		if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("never added\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if denied, out := runSafety(t, toolCall(repo, "Bash", bashInput(command))); denied {
			t.Fatalf("%s: stopped: %s", command, out)
		}
		if snaps, err := snapshot.List(home); err != nil || len(snaps) != 1 {
			t.Errorf("%s: %d snapshots (%v), want 1", command, len(snaps), err)
		}
	}
}
