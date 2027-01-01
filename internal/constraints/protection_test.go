package constraints

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func protectionScope(t *testing.T) Scope {
	t.Helper()
	isolate(t)
	return scopeIn(Canonical(t.TempDir()), "protected")
}
func TestProtectionSetCASAndIndependentSession(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{".github/workflows/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	if s.Protection.Revision != 1 || len(s.Protection.Presets) != 1 {
		t.Fatalf("state: %+v", s.Protection)
	}
	if _, err := SetProtection(context.Background(), scope, 0, []string{"other/**"}, ProtectionUntilSessionEnd); !errors.Is(err, ErrProtectionRevision) {
		t.Fatalf("stale: %v", err)
	}
	changes := []FileChange{{Path: filepath.Join(scope.Checkout, ".github/workflows/test.yml"), Coverage: CoverageFull}}
	if len(CheckProtection(s, changes)) != 1 {
		t.Fatal("covered write passed")
	}
	other, _ := Load(scopeIn(scope.Checkout, "other"))
	if len(CheckProtection(other, changes)) != 0 {
		t.Fatal("leaked to other session")
	}
	var wg sync.WaitGroup
	winners := make(chan bool, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := SetProtection(context.Background(), scope, 1, []string{"src/**"}, ProtectionUntilSessionEnd)
			winners <- err == nil
		}()
	}
	wg.Wait()
	close(winners)
	n := 0
	for ok := range winners {
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("CAS winners %d", n)
	}
}
func TestProtectionPathsAndWaivers(t *testing.T) {
	scope := protectionScope(t)
	if err := os.MkdirAll(filepath.Join(scope.Checkout, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private", filepath.Join(scope.Checkout, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absent", filepath.Join(scope.Checkout, "broken")); err != nil {
		t.Fatal(err)
	}
	s, err := SetProtection(context.Background(), scope, 0, []string{"private/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	s.OnTimeout = OnTimeoutAllow
	for _, fc := range []FileChange{
		{Path: filepath.Join(scope.Checkout, "alias/new"), Coverage: CoverageFull},
		{Path: filepath.Join(scope.Checkout, "safe"), OldPath: filepath.Join(scope.Checkout, "private/old"), Op: OpRename, Coverage: CoverageFull},
		{Path: filepath.Join(scope.Checkout, "PRIVATE/new"), Coverage: CoverageFull},
		{Path: filepath.Join(scope.Checkout, "broken/new"), Coverage: CoverageFull},
		{Coverage: CoverageUnavailable},
	} {
		if len(CheckProtection(s, []FileChange{fc})) == 0 {
			t.Errorf("bypass: %+v", fc)
		}
	}
	for _, p := range []string{"../outside", "/absolute", "src/../../out", "", "a\\b", "a/**b", "a\nfile"} {
		if _, err := SetProtection(context.Background(), scope, 1, []string{p}, ProtectionUntilSessionEnd); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
}
func TestProtectionLifecycleAndGC(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{"src/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	GC(scope.Provider, time.Now().Add(30*24*time.Hour))
	s, err = Load(scope)
	if err != nil || s.Protection == nil {
		t.Fatalf("GC lost active protection: %v", err)
	}
	if err := StartProtection(scope, false); err != nil {
		t.Fatal(err)
	}
	if own, err := Load(scope); err != nil || len(CheckProtection(own, []FileChange{{Coverage: CoverageUnavailable}})) == 0 {
		t.Fatal("reconnect lost protection")
	}
	if err := Seal(scope, SealReasonClear); err != nil {
		t.Fatal(err)
	}
	s, _ = Load(scope)
	if s.Protection.Revision != 2 || s.Protection.Presets[0].Status != "expired" {
		t.Fatalf("end: %+v", s.Protection)
	}
	own, ok := Adopt(scope, time.Now())
	if ok || len(CheckProtection(own, []FileChange{{Coverage: CoverageUnavailable}})) != 0 {
		t.Fatal("same-id clear revived protection")
	}
}
func TestProtectionUnsupportedStateNeverReset(t *testing.T) {
	scope := protectionScope(t)
	st, _ := sessionstate.StoreFor(scope.Provider)
	for _, raw := range []string{`{"protection":{"schema_version":999,"revision":1,"presets":[]}}`, `{"protection":"broken"}`} {
		_, err := st.Update(context.Background(), scope, func(json.RawMessage, string) (json.RawMessage, error) { return json.RawMessage(raw), nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Load(scope); err == nil {
			t.Fatal("unsupported state loaded")
		}
		if _, err := Update(scope, func(s *State) error { s.Protection = nil; return nil }); err == nil {
			t.Fatal("unsupported state overwritten")
		}
		got, _ := st.Load(scope)
		if string(got) != raw {
			t.Fatal("state changed")
		}
	}
}
func TestProtectionHistoryAndStorageReserve(t *testing.T) {
	scope := protectionScope(t)
	revision := 0
	for range 80 {
		s, err := SetProtection(context.Background(), scope, revision, []string{"src/**"}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
		s, err = RemoveProtection(context.Background(), scope, s.Protection.Revision, s.Protection.Presets[len(s.Protection.Presets)-1].ID)
		if err != nil {
			t.Fatal(err)
		}
		revision = s.Protection.Revision
	}
	s, _ := Load(scope)
	if len(s.Protection.Presets) > ProtectionHistoryLimit {
		t.Fatal("history unbounded")
	}
	_, err := Update(scope, func(s *State) error { s.HistoryGap = strings.Repeat("x", sessionstate.MaxFileBytes); return nil })
	if err == nil {
		t.Fatal("oversize state accepted")
	}
}

func TestProtectionAncestorsAndPolicyInvalidation(t *testing.T) {
	scope := protectionScope(t)
	_, err := Update(scope, func(s *State) error {
		s.DesktopTurnNonce = "before"
		s.Verdicts = []CachedVerdict{{}}
		AddConstraint(s, "do not edit policy", SourceCLI)
		s.Accepted.Constraints[0].Check = &Check{Kind: KindPathScope, Status: CheckConfirmed, Root: scope.Checkout, Deny: []string{filepath.Join(scope.Checkout, "policy/**")}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := SetProtection(context.Background(), scope, 0, []string{"private/deep/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	if s.DesktopTurnNonce == "before" || len(s.Verdicts) != 0 {
		t.Fatal("cached authority survived mutation")
	}
	for _, op := range []string{OpRename, OpDelete} {
		fc := FileChange{Path: filepath.Join(scope.Checkout, "elsewhere"), OldPath: filepath.Join(scope.Checkout, "private"), Op: op, Coverage: CoverageFull}
		if len(CheckProtection(s, []FileChange{fc})) == 0 {
			t.Fatalf("ancestor %s passed", op)
		}
	}
	d := Decide(s, []FileChange{{Coverage: CoverageUnavailable}}, Attempt{})
	d.NotifyExtracted()
	if !d.Deny || !strings.Contains(d.Reason, "Session file protection") {
		t.Fatal("notify weakened protection")
	}
	s, err = RemoveProtection(context.Background(), scope, 1, s.Protection.Presets[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !Decide(s, []FileChange{{Path: filepath.Join(scope.Checkout, "policy/file"), Coverage: CoverageFull}}, Attempt{}).Deny {
		t.Fatal("removal weakened inherited constraint")
	}
}
func TestProtectionMalformedContainingStateRetained(t *testing.T) {
	scope := protectionScope(t)
	_, err := SetProtection(context.Background(), scope, 0, []string{"src/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := sessionstate.StoreFor(scope.Provider)
	raw, _ := st.Load(scope)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	fields["prompt_revision"] = json.RawMessage(`"invalid"`)
	bad, _ := json.Marshal(fields)
	_, err = st.Update(context.Background(), scope, func(json.RawMessage, string) (json.RawMessage, error) { return bad, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Update(scope, func(s *State) error { s.HistoryGap = "changed"; return nil }); err == nil {
		t.Fatal("malformed containing state reset protection")
	}
}

func TestProtectionBoundsAndNearLimitRemoval(t *testing.T) {
	scope := protectionScope(t)
	if _, err := SetProtection(context.Background(), scope, 0, make([]string, 33), ProtectionUntilSessionEnd); err == nil {
		t.Fatal("path count unbounded")
	}
	var s State
	var err error
	for i := 0; i < ProtectionActiveLimit; i++ {
		s, err = SetProtection(context.Background(), scope, i, []string{"src/**"}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SetProtection(context.Background(), scope, 32, []string{"src/**"}, ProtectionUntilSessionEnd); err == nil {
		t.Fatal("active preset count unbounded")
	}
	s, err = Update(scope, func(s *State) error { s.HistoryGap = strings.Repeat("x", sessionstate.MaxFileBytes-40000); return nil })
	if err != nil {
		t.Fatal(err)
	}
	id := s.Protection.Presets[0].ID
	s, err = RemoveProtection(context.Background(), scope, 32, id)
	if err != nil {
		t.Fatalf("near-limit remove: %v", err)
	}
	if ActiveProtectionCount(s) != 31 {
		t.Fatal("active enforcement evicted")
	}
	if err := Seal(scope, "exit"); err != nil {
		t.Fatalf("near-limit end: %v", err)
	}
}

func TestProtectionExpiryAuditedBeforeHistoryCompaction(t *testing.T) {
	scope := protectionScope(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	s, err := SetProtection(context.Background(), scope, 0, []string{"long-lived/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	for range 70 {
		s, err = SetProtection(context.Background(), scope, s.Protection.Revision, []string{"short-lived/**"}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
		s, err = RemoveProtection(context.Background(), scope, s.Protection.Revision, s.Protection.Presets[len(s.Protection.Presets)-1].ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := Seal(scope, "exit"); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range files {
		b, _ := os.ReadFile(filepath.Join(dir, f.Name()))
		if strings.Contains(string(b), `"outcome":"expired"`) {
			found = true
		}
	}
	if !found {
		t.Fatal("expiry audit lost during optional history compaction")
	}
}

func TestProtectionWildcardDirectoryAncestors(t *testing.T) {
	scope := protectionScope(t)
	for _, pattern := range []string{"private/*/secret.txt", "private/?eam/secret.txt", "private/[tu]eam/secret.txt", "private/**/secret.txt"} {
		s, err := SetProtection(context.Background(), scope, ProtectionViewOf(mustProtectionLoad(t, scope)).Revision, []string{pattern}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
		fc := FileChange{Path: filepath.Join(scope.Checkout, "private/team"), Op: OpDelete, Coverage: CoverageFull}
		if len(CheckProtection(s, []FileChange{fc})) == 0 {
			t.Errorf("ancestor bypass: %s", pattern)
		}
	}
}
func mustProtectionLoad(t *testing.T, scope Scope) State {
	t.Helper()
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func TestProtectionGCUnreadableRetainsDeny(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{"src/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	_ = s
	p := statePath(t, scope)
	bad := []byte(`{"schema_version":999}`)
	if err := os.WriteFile(p, bad, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	GC(scope.Provider, time.Now())
	got, err := os.ReadFile(p)
	if err != nil || string(got) != string(bad) {
		t.Fatalf("GC removed unknown protection: %s %v", got, err)
	}
	loaded, err := Load(scope)
	if err != nil || loaded.Recovery == nil {
		t.Fatalf("lost failclosed state: %+v %v", loaded, err)
	}
}

func TestProtectionMatcherBoundedAndCompatible(t *testing.T) {
	for _, tc := range []struct {
		pattern, candidate string
		descendant, want   bool
	}{
		{"private/*/secret.txt", "private/team", true, true},
		{"private/?eam/secret.txt", "private/team", true, true},
		{"private/[tu]eam/secret.txt", "private/team", true, true},
		{"private/**/secret.txt", "private/a/b", true, true},
		{"private/*/secret.txt", "public/team", true, false},
		{"private/*/secret.txt", "private/team", false, false},
		{"private/**/secret.txt", "private/secret.txt", false, true},
		{"private/*/secret.txt", "private/team/secret.txt", false, true},
		{strings.Repeat("**/a/", 30) + "z", strings.Repeat("a/", 60) + "b", false, false},
	} {
		if got := protectionPatternMatches(tc.pattern, tc.candidate, tc.descendant); got != tc.want {
			t.Errorf("%s %s %v got %v", tc.pattern, tc.candidate, tc.descendant, got)
		}
	}
}

// A Git command that discards files without naming them is held when a
// protected file is one of them, and runs when none is.
func TestProtectionReadsWhatGitDiscards(t *testing.T) {
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			t.Setenv(name, "")
			_ = os.Unsetenv(name)
		}
	}
	scope := protectionScope(t)
	root := scope.Checkout
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := SetProtection(context.Background(), scope, 0, []string{"protected/**", "secret.txt"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	git("init", "-q", "-b", "main")
	write("protected/a.txt", "one\n")
	write("src/app.txt", "one\n")
	write(".gitignore", "*.log\n")
	git("add", ".")
	git("commit", "-qm", "one")
	git("branch", "topic")
	write("protected/a.txt", "two\n")
	git("commit", "-qam", "two")
	git("switch", "-q", "topic")
	write("secret.txt", "topic's own\n")
	git("add", ".")
	git("commit", "-qm", "secret")
	git("switch", "-q", "main")
	sub := filepath.Join(root, "src")
	held := func(cwd, command string) []Finding {
		t.Helper()
		input, _ := json.Marshal(map[string]string{"command": command})
		return ClassifyCall("Bash", input, cwd, nil, nil).CheckProtection(s)
	}
	want := func(cwd string, hold bool, commands ...string) {
		t.Helper()
		for _, command := range commands {
			got := held(cwd, command)
			if hold != (len(got) > 0) {
				t.Errorf("%q in %s: held = %v, want %v (%+v)", command, cwd, len(got) > 0, hold, got)
			}
		}
	}

	discards := []string{"git checkout .", "git checkout -- .", "git checkout -f", "git checkout -f main", "git switch -f main", "git switch --discard-changes topic",
		"git restore .", "git restore :/", "git restore --staged --worktree .", "git reset --hard", "git reset --har HEAD", "git stash", "git stash push", "git stash -k", "git stash save 'a note'",
		"git checkout HEAD .", "git checkout HEAD -- .", "git checkout protected", "git checkout-index -f -a", "git read-tree -u --reset HEAD",
		"bash -c 'git reset --hard'", "sudo git reset --hard", "cd src && git -C .. checkout .", "git -C . stash", "flock /tmp/l git reset --hard"}

	// Nothing protected would change.
	write("src/app.txt", "changed\n")
	want(root, false, discards...)
	want(root, false, "git clean -fdx", "git stash -u")

	// A tracked protected file has unsaved changes.
	write("protected/a.txt", "unsaved\n")
	want(root, true, discards...)
	want(sub, true, "git reset --hard", "git stash", "git checkout ..", "cd .. && git checkout .", "git -C .. restore .")
	want(sub, false, "git checkout .", "git restore .", "git stash push .")
	want(root, false, "git clean -n", "git clean -fdn", "git clean -fdx", "git restore --staged .", "git reset", "git reset --soft HEAD~1", "git stash list", "git stash show", "git stash drop",
		"git switch topic", "git checkout topic", "git checkout main --", "git checkout -b new", "git checkout src/app.txt", "git stash push src", "git restore src",
		`echo "git reset --hard"`, "git commit -m 'git checkout .'")
	if got := held(root, "git reset --hard"); len(got) != 1 || !strings.Contains(got[0].Reason, `"protected/a.txt"`) || !strings.Contains(got[0].Reason, "protected/**") {
		t.Errorf("the reason does not name the file: %+v", got)
	}
	want(root, true, "git ls-files -m | xargs git checkout --", `cd "$DIR" && git checkout .`, `cd "$DIR" && git reset --hard`, "GIT_WORK_TREE=.. git checkout .", "git reset --hard $(cat commit)", `git checkout "$FILES"`)
	want(root, false, `cd "$DIR" && git checkout topic`)
	git("add", ".")
	want(root, true, "git reset --hard", "git reset --merge", "git stash --staged", "git stash")
	want(root, false, "git checkout .", "git restore .", "git reset --keep HEAD", "git reset --keep")
	git("reset", "-q", "--hard")

	// Another commit has other content.
	if upper := strings.ToUpper(root); !unrelated(root, filepath.Join(filepath.Dir(root), "x", ".git"), "", true) || unrelated(root, filepath.Join(upper, ".git"), "", true) {
		t.Error("a repository is taken for another one")
	}
	want(root, true, "git reset --hard HEAD~1", "git checkout HEAD~1 .", "git restore --source HEAD~1 .", "git checkout topic -- protected")
	want(root, false, "git checkout topic", "git checkout topic -- src", "git reset --hard HEAD", "git checkout nosuch .")
	for command, hold := range map[string]bool{
		"git status; git reset --hard HEAD~1": true, "git reset --hard HEAD~1; if ($LASTEXITCODE -ne 0) { exit 1 }": true, "& git reset --hard HEAD~1": true,
		"$out = git reset --hard HEAD~1": true, "Set-Location ..; git checkout .": true, "sl ..; git checkout .": true, "git `\n reset --hard HEAD~1": true,
		"if ($true) { git reset --hard HEAD~1 }": true, "try { git reset --hard HEAD~1 2>&1 } catch { }": true, "$a = @('reset','--hard','HEAD~1'); git @a": true,
		"cd src; $x = 1; git checkout .": true, "git reset --hard (git rev-parse HEAD~1)": true, "git @('reset','--hard','HEAD~1')": true, "git -C (Get-Location) reset --hard HEAD~1": true,
		"$a = @('--hard','HEAD~1'); git reset @a": true, "$f = '-fdx'; git clean $f": true, "$a = @('HEAD~1','.'); git checkout @a": true,
		"git merge $branch": false, "git switch -c $name": false, "git stash push -m $msg": false, "git reset --soft (git merge-base main HEAD)": false, "Write-Host 'Installing git (required)'": false,
		"git -C (Split-Path $f) status": false, `git merge topic -m "thanks to @bob"`: false, "$env:GIT_WORK_TREE='..'; git checkout .": true, "if (git status) { git add (Get-ChildItem) }": false, "foreach ($i in 1..2) { git reset --hard HEAD~0 }": true,
		"git reset --hard 2>&1": false, `git commit -m "fix: reset the counter (again)"`: false, "git merge main; if ($LASTEXITCODE -ne 0) { exit 1 }": false, `git checkout -b "$name"`: false,
		"git switch main 2>&1": false, "$x = git status": false, "git reset --hard; if ($?) { git clean -fd }": false,
		"git reset --hard": false, "if ($x) { git status }": false, "Get-ChildItem": false,
	} {
		var e MCPEffect
		e.ReadPowerShellDiscards(command, root, "")
		if got := len(e.CheckProtection(s)) > 0; got != hold {
			t.Errorf("PowerShell %q: held = %v, want %v", command, got, hold)
		}
	}
	git("switch", "-q", "topic")
	git("switch", "-q", "main")
	want(root, true, "git checkout - -- secret.txt protected", "git checkout - .", "git reset --keep HEAD~1", "git reset --merge HEAD~1", "git checkout HEAD~1...topic -- .",
		"git rebase --abort", "git cherry-pick --abort", "git revert --skip")
	want(root, false, "git reset --keep HEAD", "git merge --abort", "git merge topic", "git checkout -")

	other := t.TempDir()
	git("branch", "src") // a branch with a folder's name
	// The check asks Git before the command runs, so an earlier call that
	// moves the repository leaves a later one unread.
	want(root, true, "git fetch origin && git reset --hard origin/main", "git reset HEAD~1 && git checkout .", "git checkout topic && git reset --hard", "git reset --hard HEAD~0 && git reset --hard HEAD~0",
		"bash -c 'git pull' && git stash", `git checkout "$B" && git reset --hard HEAD~0`, `git checkout -f "$B" && git reset --hard HEAD~0`, "git checkout remote-only && git reset --hard HEAD~0",
		"for i in 1 2; do git reset --hard HEAD~0; done", "while true; do git reset --hard HEAD~0; done", "f() { git reset --hard HEAD~0; }; f; f", "for b in x y; do git stash; git checkout $b; done",
		"seq 2 | xargs -n1 git reset --hard HEAD~0", "git --git-dir=.git pull && git stash", "git config core.bare true && git stash",
		"f() { git reset --hard HEAD~0; }; git checkout topic; f", "git merge -Xtheirs topic && git reset --hard HEAD~0", "git fetch -u origin main:main && git reset --hard", "watch git reset --hard HEAD~0",
		"git -C "+other+" config --global core.excludesFile /dev/null && git clean -fd", "mkdir -p build && cd build && git reset --hard", `git switch -f "$B"`,
		"cd ../gone; git reset --hard", "git pull; cd ../gone; git reset --hard", "git worktree add ../w && git reset --hard HEAD~0", "git checkout src && git reset --hard HEAD~0", "pwsh -Command '$out = git reset --hard HEAD~1'", "pwsh -Command 'if ($true) { git reset --hard HEAD~1 }'")
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", other}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	want(root, false, "cd "+other+" && git pull && git reset --hard", "git clone x "+other+"/new && cd "+other+"/new && git checkout v1.2",
		"git checkout HEAD src && git clean -fd", "for i in 1 2; do git restore --source HEAD~1 src/app.txt; done", "git stash && git pull", "git branch --show-current && git reset --hard", "git remote -v && git stash", "git branch backup && git reset --hard", "git tag v1 && git stash", "git config --list && git stash", "git -c color.ui=false status && git stash", "git add src && cd src && git checkout -- app.txt",
		"git push && git stash", "git fetch && git stash", "git config --get user.name && git stash", "git checkout src/app.txt .gitignore && git checkout .",
		"if true; then git reset --hard; fi", "for i in 1 2; do git reset --hard; git clean -fd; done", "git checkout -b fresh && git status")
	want(root, true, "git -C src pull && git reset --hard", "git checkout -b fresh topic && git reset --hard")
	want(sub, false, "git checkout ../src/app.txt ../.gitignore", "git checkout -- ../src/app.txt ../.gitignore")
	unborn := t.TempDir()
	bare := scope
	bare.Checkout = Canonical(unborn)
	if got, err := SetProtection(context.Background(), bare, 0, []string{"protected/**"}, ProtectionUntilSessionEnd); err != nil {
		t.Fatal(err)
	} else {
		for _, command := range []string{"git init && git clean -fd", "cd .. && git init && git clean -ffdx", "git init && mkdir build && cd build && git clean -fd .."} {
			input, _ := json.Marshal(map[string]string{"command": command})
			if len(ClassifyCall("Bash", input, bare.Checkout, nil, nil).CheckProtection(got)) == 0 {
				t.Errorf("%q is not held", command)
			}
		}
	}
	want(root, false, "git status && git reset --hard && git clean -fd", "git add src && git checkout .", "git commit -qm x && git clean -fd", "git checkout src/app.txt && git checkout .",
		"git checkout . && git stash list && git reset --hard", "git reset --hard && git fetch")

	// A name that starts like an option never reaches Git as one.
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	write("protected/a.txt", "unsaved\n")
	for _, command := range []string{"git restore --source=--output=%s .", "git reset --hard -- --output=%s", "git read-tree -u --reset -- --output=%s", "git checkout -f -- --output=%s", "git switch -f -- --output=%s"} {
		held(root, fmt.Sprintf(command, victim))
		if got, _ := os.ReadFile(victim); string(got) != "precious" {
			t.Fatalf("%q made the check write %q", command, got)
		}
	}
	want(root, true, "git restore --source=--output="+victim+" .")
	git("reset", "-q", "--hard")

	// Without overlay, a checkout removes the files that the commit lacks.
	write("protected/new.txt", "new\n")
	git("add", ".")
	git("commit", "-qm", "three")
	want(root, true, "git checkout --no-overlay HEAD~1 -- .", "git checkout --no-overlay HEAD~1 .")
	want(root, false, "git checkout HEAD~1 -- .", "git checkout HEAD~1 .")
	git("reset", "-q", "--hard", "HEAD~1")

	// A merge that is given up loses the conflicts resolved so far.
	git("switch", "-qc", "side", "HEAD~1")
	write("protected/a.txt", "side\n")
	git("commit", "-qam", "side")
	if err := exec.Command("git", "-C", root, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "merge", "-q", "main").Run(); err == nil {
		t.Fatal("the merge has no conflict")
	}
	write("protected/a.txt", "resolved\n")
	want(root, true, "git merge --abort", "git merge --abo")
	git("merge", "--abort")
	git("switch", "-q", "main")

	// The ignore rules change before the clean.
	write(".gitignore", "*.log\nsecret.txt\n")
	write("secret.txt", "mine\n")
	want(root, false, "git clean -fd")
	want(root, true, "git checkout . && git clean -fd", "rm .gitignore && git clean -fd", "echo x > .gitignore; git clean -fd", "cp /tmp/tpl/.gitignore . && git clean -fd", "echo > .git/info/exclude; git clean -fd")
	git("checkout", ".")
	want(root, true, "git clean -fd -- secret.txt --help")
	want(root, false, "git clean --help")
	git("checkout", ".")

	// An untracked protected file.
	want(root, true, "git add . && git reset --hard", "git add -A && git stash")
	want(root, true, "git clean -f", "git clean -fd", "git clean --force", "git clean -fdx", "git clean -ffdx", "git clean -fd secret.txt", "git stash -u", "git stash -a", "git -c clean.requireForce=false clean",
		"git checkout -f topic", "git reset --hard topic")
	want(root, false, "git clean -n", "git clean", "git clean -fdX", "git clean -fd src", "git clean -fd -e secret.txt", "git stash", "git checkout .", "git reset --hard")
	want(sub, false, "git clean -fdx")
	git("config", "clean.requireForce", "false")
	want(root, true, "git clean")
	git("config", "--unset", "clean.requireForce")
	if err := os.Remove(filepath.Join(root, "secret.txt")); err != nil {
		t.Fatal(err)
	}

	// An ignored file in a protected folder.
	write("protected/run.log", "x\n")
	want(root, true, "git clean -fdx", "git clean -fdX", "git clean -fdx protected", "git stash -a")
	want(root, false, "git clean -fd", "git stash -u")
	if err := os.Remove(filepath.Join(root, "protected/run.log")); err != nil {
		t.Fatal(err)
	}

	// No program that the repository names runs for the answer.
	marker := filepath.Join(t.TempDir(), "ran")
	git("config", "filter.x.clean", "touch "+marker+"; cat")
	git("config", "core.fsmonitor", "touch "+marker+"; false")
	write(".gitattributes", "* filter=x\n")
	write("protected/a.txt", "unsaved\n")
	want(root, true, "git reset --hard")
	if _, err := os.Stat(marker); err == nil {
		t.Error("a program of the repository ran")
	}

	// A state that Git cannot read holds the command.
	if err := os.WriteFile(filepath.Join(root, ".git/index"), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	want(root, true, "git reset --hard", "git clean -fd")
	want(t.TempDir(), false, "git reset --hard")
	s.Protection.Presets[0].Status = "released"
	want(root, false, "git reset --hard")
}

// Codex can send its patch as a shell command. Its files are read as those of
// the apply_patch tool.
func TestProtectionReadsAShellPatch(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{"protected/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	patch := func(body string) string {
		return "apply_patch <<'EOF'\n*** Begin Patch\n" + body + "\n*** End Patch\nEOF\n"
	}
	const other = "*** Add File: src/b\n+x"
	for _, tc := range []struct {
		command, workdir string
		held             bool
	}{
		{patch("*** Add File: protected/a\n+x"), "", true},
		{patch("*** Update File: protected/a\n@@\n-x\n+y"), "", true},
		{patch("*** Delete File: protected/a"), "", true},
		{patch("*** Update File: src/a\n*** Move to: protected/a\n@@\n-x\n+y"), "", true},
		{patch("*** Update File: protected/a\n*** Move to: src/a\n@@\n-x\n+y"), "", true},
		{patch(other + "\n*** Add File: protected/a\n+x"), "", true},
		{"cd protected && " + patch("*** Add File: a\n+x"), "", true},
		{patch("*** Add File: a\n+x"), "protected", true},
		{"cat <<'EOF' | apply_patch\n*** Begin Patch\n*** Add File: protected/a\n+x\n*** End Patch\nEOF\n", "", true},
		{"apply_patch '*** Begin Patch\n*** Add File: protected/a\n+x\n*** End Patch'", "", true},
		{"apply_patch < change.patch", "", true},
		{"apply_patch <<EOF\n*** Begin Patch\n*** Add File: $NAME\n+x\n*** End Patch\nEOF\n", "", true},
		{patch(other), "", false},
		{"cd src && " + patch("*** Add File: a\n+x"), "", false},
		{"echo 'apply_patch *** Add File: protected/a'", "", false},
		{"git commit -m 'apply_patch <<EOF *** Add File: protected/a'", "", false},
		{"which apply_patch", "", false},
	} {
		for _, tool := range []string{"Bash", "exec_command", "shell"} {
			if tc.workdir != "" && tool == "Bash" {
				continue // Claude Code's tool has no such field
			}
			in := map[string]any{"command": tc.command}
			if tool == "exec_command" {
				in = map[string]any{"cmd": tc.command}
			} else if tool == "shell" {
				in["command"] = []string{"bash", "-lc", tc.command}
			}
			if tc.workdir != "" {
				in["workdir"] = tc.workdir
			}
			input, _ := json.Marshal(in)
			if got := ClassifyCall(tool, input, scope.Checkout, nil, nil).CheckProtection(s); (len(got) > 0) != tc.held {
				t.Errorf("%s %q: held = %v, want %v (%+v)", tool, tc.command, len(got) > 0, tc.held, got)
			}
		}
	}
	native, _ := json.Marshal(map[string]string{"command": "*** Begin Patch\n*** Add File: src/b\n+one\n+two\n*** End Patch"})
	shell, _ := json.Marshal(map[string]string{"cmd": patch("*** Add File: src/b\n+one\n+two")})
	if a, b := Normalise("apply_patch", native, scope.Checkout, nil), Normalise("exec_command", shell, scope.Checkout, nil); !reflect.DeepEqual(a, b) {
		t.Errorf("the shell patch reads as %+v, want %+v", b, a)
	}
}
