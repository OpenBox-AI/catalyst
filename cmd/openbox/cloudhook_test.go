package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/cloudlink"
	"github.com/openbox-ai/openbox-shift-left/internal/timeline"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const cloudTestRules = `version: 1
rules:
  - {label: no-billing, instruction: Do not touch billing, check: {kind: path_scope, deny: ["billing/**"]}, on_violation: block, on_timeout: block, owner: o}
  - {label: ask-src, instruction: Ask me before changing src, check: {kind: path_scope, deny: ["src/**"]}, on_violation: approve, on_timeout: block, owner: o}
`

const cloudTestThread = "46581a6f-fe7b-50e1-ac7a-f876585f6b1f"

// cloudRig is a developer's computer and a cloud machine, each with a home of
// its own. The cloud machine runs the real binary.
type cloudRig struct {
	t                   *testing.T
	project             string // CLAUDE_PROJECT_DIR and the working folder; wd when empty
	bin, mac, cloud, wd string
	url, key            string
	call                string // the last call's tool_use_id
	store               cloudlink.Store
	stop                func()
	children            *hookChildren
}

func newCloudRig(t *testing.T) *cloudRig { return buildCloudRig(t, "") }

// buildCloudRig builds the binary with more linker flags. Its administrator
// files are the test's own, so a Catalyst on the machine that runs the test
// changes nothing.
func buildCloudRig(t *testing.T, flags string) *cloudRig {
	t.Helper()
	if testing.Short() {
		t.Skip("builds the CLI")
	}
	root := t.TempDir()
	r := &cloudRig{t: t, bin: filepath.Join(root, "openbox"), mac: filepath.Join(root, "mac"), cloud: filepath.Join(root, "cloud"), wd: filepath.Join(root, "shop")}
	run := func(dir, name string, args ...string) {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
	}
	if strings.ContainsAny(root, " '\"") {
		t.Skip("the linker flags here need a folder name without spaces or quotes")
	}
	if flags == "" {
		flags = "-X " + devconfigPackage + ".managedRoot=" + filepath.Join(root, "system")
	}
	run(".", "go", "build", "-buildvcs=false", "-ldflags="+flags, "-o", r.bin, ".")
	for _, d := range []string{r.mac, r.cloud, filepath.Join(r.wd, "src"), filepath.Join(r.wd, "billing")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, v := range map[string]string{filepath.Join(r.mac, "rules.yaml"): cloudTestRules,
		filepath.Join(r.wd, "src", "a.txt"): "a", filepath.Join(r.wd, "billing", "b.txt"): "b"} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run(r.wd, "git", "init", "-q")
	run(r.wd, "git", "remote", "add", "origin", "https://github.com/acme/shop.git")
	t.Setenv(devconfig.EnvHome, r.mac)
	t.Setenv("HOME", r.mac)
	r.store = cloudlink.Store{Home: r.mac}
	var err error
	if r.key, err = r.store.NewKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&cloudlink.Server{Store: r.store, TraceDir: filepath.Join(r.mac, "trace"), Poll: 10 * time.Millisecond}).Handler())
	r.url, r.stop = srv.URL, srv.Close
	t.Cleanup(srv.Close)
	// Each hook starts a detached sync, which writes to the cloud home and
	// reads from the server after the hook has returned.
	r.children = awaitHookChildren(t)
	return r
}

func (r *cloudRig) folder() string {
	if r.project != "" {
		return r.project
	}
	return r.wd
}

func (r *cloudRig) env() []string {
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.cloud, "CLAUDE_PROJECT_DIR=" + r.folder(),
		cloudlink.EnvURL + "=" + r.url, cloudlink.EnvKey + "=" + r.key, envCloudWait + "=1s"}
}

// act runs the connector for one call and returns its decision and reason.
func (r *cloudRig) act(tool string, input map[string]any, env ...string) (decision, reason string) {
	r.t.Helper()
	r.call = "t" + time.Now().Format("150405.000000")
	return r.hook("PreToolUse", tool, map[string]any{"tool_input": input}, env...)
}

// hook runs the connector for one event of the last call.
func (r *cloudRig) hook(name, tool string, fields map[string]any, env ...string) (decision, reason string) {
	r.t.Helper()
	ev := map[string]any{"session_id": cloudTestThread, "cwd": r.folder(), "hook_event_name": name, "prompt_id": "p1",
		"permission_mode": "auto", "tool_name": tool, "tool_use_id": r.call}
	maps.Copy(ev, fields)
	event, _ := json.Marshal(ev)
	ctx, cancel := context.WithTimeout(r.t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, "cloud", "hook", name)
	cmd.Dir, cmd.Env = r.folder(), append(r.env(), env...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(event), &stderr
	r.children.track(cmd)
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("hook: %v\n%s", err, stderr.String())
	}
	var v struct {
		Hook struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
			Context  string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if len(bytes.TrimSpace(out)) > 0 {
		if err := json.Unmarshal(out, &v); err != nil {
			r.t.Fatalf("output %q: %v", out, err)
		}
	}
	return v.Hook.Decision, v.Hook.Reason + v.Hook.Context
}

func (r *cloudRig) edit(file, to string) (string, string) {
	r.t.Helper()
	return r.act("Edit", map[string]any{"file_path": filepath.Join(r.wd, file), "old_string": "a", "new_string": to})
}

// waiting is what the app's Decisions page lists for the thread.
func (r *cloudRig) waiting() (sessionRef, []attentionItem) {
	r.t.Helper()
	for _, s := range listSessions(nil) {
		if s.state.CloudThread != nil {
			items, _ := sessionDecisions(s)
			return s, items
		}
	}
	return sessionRef{}, nil
}

func (r *cloudRig) answer(id, answer string) string {
	r.t.Helper()
	ref, _ := r.waiting()
	var out, errs bytes.Buffer
	a := &app{stdout: &out, stderr: &errs, getenv: func(string) string { return "" }}
	if code := a.runSessionAnswer([]string{"--session-ref", ref.token(), id, answer}); code != exitOK {
		return errs.String()
	}
	return ""
}

// TestCloudThreadUsesTheDevelopersRulesAndAnswers is the 30 December test with
// the real engine: the developer's rule blocks, an ordinary hold asks them,
// No keeps it blocked, and Allow once releases one exact action.
func TestCloudThreadUsesTheDevelopersRulesAndAnswers(t *testing.T) {
	r := newCloudRig(t)
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d == "deny" {
		t.Fatalf("ls: %s", why)
	}
	if d, why := r.act("Edit", map[string]any{"file_path": filepath.Join(r.wd, "billing", "b.txt"), "old_string": "b", "new_string": "c"}); d != "deny" || !strings.Contains(why, "no-billing") {
		t.Fatalf("billing: %q %s", d, why)
	}
	if _, items := r.waiting(); len(items) != 0 {
		t.Fatalf("a protection asked for a release: %+v", items)
	}
	if d, why := r.edit("src/a.txt", "z"); d != "deny" || !strings.Contains(why, "stays open for one hour") {
		t.Fatalf("src: %q %s", d, why)
	}
	_, items := r.waiting()
	if len(items) != 1 || items[0].Action.Type != "answer" || items[0].QuestionID != "Q-1" || !strings.Contains(items[0].Summary, "src/a.txt") ||
		!strings.Contains(items[0].Target, "new_string: z") {
		t.Fatalf("Decisions = %+v", items)
	}
	if msg := r.answer("Q-1", "continue"); msg != "" {
		t.Fatal(msg)
	}
	if msg := r.answer("Q-1", "stop"); !strings.Contains(msg, "already answered") {
		t.Errorf("a second answer: %q", msg)
	}
	// Another edit is not what was allowed.
	if d, _ := r.edit("src/a.txt", "other"); d != "deny" {
		t.Error("the answer released another edit")
	}
	if d, why := r.edit("src/a.txt", "z"); d == "deny" || !strings.Contains(why, "allowed this attempt once") {
		t.Fatalf("the exact retry: %q %s", d, why)
	}
	if d, _ := r.edit("src/a.txt", "z"); d != "deny" {
		t.Error("the answer released the action twice")
	}
	_, items = r.waiting()
	for _, item := range items {
		if msg := r.answer(item.QuestionID, "stop"); msg != "" {
			t.Fatal(msg)
		}
	}
	if d, why := r.edit("src/a.txt", "z"); d != "deny" || !strings.Contains(why, "said no") {
		t.Errorf("after No: %q %s", d, why)
	}
}

// What the developer would allow is on the question, whole and redacted.
// A Catalyst that is installed on the cloud machine checks with its own rules.
// The connector's check must not leave the action to it.
func TestCloudThreadBesideAnInstalledCatalyst(t *testing.T) {
	root := t.TempDir()
	system, account := filepath.Join(root, "system"), filepath.Join(root, "account")
	t.Cleanup(devconfig.SetManagedRootForTest(system))
	doc, err := providers.MergeManagedHooks(cloudlink.Provider, nil, "/opt/openbox/bin/openbox", "")
	if err != nil {
		t.Fatal(err)
	}
	r := buildCloudRig(t, "-X "+devconfigPackage+".managedRoot="+system+" -X "+devconfigPackage+".accountHome="+account+
		" -X "+devconfigPackage+".BuildChannel="+devconfig.ReleaseChannel)
	billing := map[string]any{"file_path": filepath.Join(r.wd, "billing", "b.txt"), "old_string": "b", "new_string": "c"}
	if err := devconfig.WriteConfig(filepath.Join(account, ".openbox", cloudlink.Provider, "dev.json"),
		devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: "local"}); err != nil {
		t.Fatal(err)
	}
	if d, why := r.act("Edit", billing); d != "deny" || !strings.Contains(why, "no-billing") {
		t.Errorf("with an install of its own: %q %s", d, why)
	}
	writeManagedForTest(t, devconfig.ManagedHooksFileHere(cloudlink.Provider).Path, doc)
	if d, why := r.act("Edit", billing); d != "deny" || !strings.Contains(why, "no-billing") {
		t.Errorf("with administrator hooks: %q %s", d, why)
	}
}

func TestCloudQuestionShowsTheWholeCommand(t *testing.T) {
	r := newCloudRig(t)
	secret := "ghp_" + strings.Repeat("aB3dE5", 6)
	command := "echo " + strings.Repeat("padding ", 60) + "&& echo z > src/a.txt && TOKEN=" + secret + " ./deploy.sh --last-word"
	r.act("Bash", map[string]any{"command": command, "description": "Tidy up"})
	_, items := r.waiting()
	if len(items) != 1 || !strings.HasSuffix(items[0].Target, "./deploy.sh --last-word") || !strings.Contains(items[0].Target, "echo z > src/a.txt") ||
		strings.Contains(items[0].Target, secret) || strings.Contains(items[0].Target, "Tidy up") {
		t.Fatalf("Decisions = %+v", items)
	}
	if got, ok := cloudActionText(cloudHookEvent{ToolName: "Bash", ToolInput: json.RawMessage(`{"command":"a\u202eb\rc"}`)}); !ok || got != `a\u{202e}b\u{d}c` {
		t.Errorf("hidden characters: %q", got)
	}
	long := "echo " + strings.Repeat("x", cloudActionLimit) + " > src/a.txt"
	if d, why := r.act("Bash", map[string]any{"command": long}); d != "deny" || !strings.Contains(why, "too long to show") {
		t.Errorf("a command too long to show: %q %s", d, why)
	}
	if _, items := r.waiting(); len(items) != 1 {
		t.Errorf("it was asked: %d questions", len(items))
	}
}

// A project thread starts in the folder that holds its repositories. The first
// action already meets the rules of the repository it touches.
func TestCloudThreadInTheParentFolder(t *testing.T) {
	rules := strings.ReplaceAll(cloudTestRules, "billing", "docs")
	for name, input := range map[string]func(r *cloudRig) (string, map[string]any){
		"edit": func(r *cloudRig) (string, map[string]any) {
			return "Write", map[string]any{"file_path": filepath.Join(r.wd, "docs", "a.md"), "content": "x"}
		},
		"command": func(r *cloudRig) (string, map[string]any) {
			return "Bash", map[string]any{"command": "cd shop && echo x > docs/a.md"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newCloudRig(t)
			r.project = filepath.Dir(r.wd)
			mine := filepath.Join(t.TempDir(), "shop")
			if err := os.MkdirAll(filepath.Join(mine, ".openbox"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(mine, ".openbox", "constraints.yaml"), []byte(rules), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := r.store.ConnectRepo(t.Context(), "github.com/acme/shop", mine); err != nil {
				t.Fatal(err)
			}
			tool, in := input(r)
			if d, why := r.act(tool, in); d != "deny" || !strings.Contains(why, "no-docs") {
				t.Errorf("%q %s", d, why)
			}
		})
	}
}

// With the computer away, a repository that nobody connected blocks nothing. A
// connected one whose rules never arrived does.
func TestCloudThreadMeetsANewRepositoryWithTheComputerAway(t *testing.T) {
	r := newCloudRig(t)
	r.project = filepath.Dir(r.wd)
	checkout := func(name, origin string) string {
		dir := filepath.Join(r.project, name)
		for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", origin}} {
			if origin == "" && args[0] == "-C" {
				continue
			}
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git: %v\n%s", err, out)
			}
		}
		return dir
	}
	if err := r.store.ConnectRepo(t.Context(), "github.com/acme/later", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d == "deny" {
		t.Fatalf("ls: %s", why)
	}
	r.stop()
	checkout("library", "https://github.com/someone/library.git")
	checkout("scratch", "")
	for _, in := range []string{"ls", "date", "cat library/README.md", "ls scratch/"} {
		if d, why := r.act("Bash", map[string]any{"command": in}); d == "deny" {
			t.Errorf("%s: %s", in, why)
		}
	}
	checkout("later", "https://github.com/acme/later.git")
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d != "deny" || !strings.Contains(why, "rules for github.com/acme/later") {
		t.Errorf("a connected repository without its rules: %q %s", d, why)
	}
}

// However many repositories a thread uses, a slow computer sends their rules
// in one answer.
func TestCloudRulesOfManyRepositoriesComeTogether(t *testing.T) {
	r := newCloudRig(t)
	r.project = filepath.Dir(r.wd)
	for i := range 30 {
		name := fmt.Sprintf("many%02d", i)
		dir := filepath.Join(r.project, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/" + name + ".git"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git: %v\n%s", err, out)
			}
		}
		if err := r.store.ConnectRepo(t.Context(), "github.com/acme/"+name, t.TempDir()); err != nil {
			t.Fatal(err)
		}
	}
	var asked atomic.Int32
	link := (&cloudlink.Server{Store: r.store, TraceDir: filepath.Join(r.mac, "trace")}).Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/v2/rules" {
			asked.Add(1)
			time.Sleep(2 * time.Second)
		}
		link.ServeHTTP(w, q)
	}))
	defer srv.Close()
	r.url = srv.URL
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d == "deny" || asked.Load() > 2 {
		t.Errorf("%d requests: %q %s", asked.Load(), d, why)
	}
}

func TestCloudRootsFindsWhatAnActionTouches(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := func(p string) string {
		p = filepath.Join(base, p)
		if err := os.MkdirAll(filepath.Join(p, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a, b, far := repo("work/a"), repo("work/org/b"), repo("far/c")
	work := filepath.Join(base, "work")
	if err := os.Symlink(far, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	roots := func(project, cwd, tool string, in map[string]any) []string {
		raw, _ := json.Marshal(in)
		out := cloudRoots(project, cloudHookEvent{Cwd: cwd, ToolName: tool, ToolInput: raw})
		slices.Sort(out)
		return out
	}
	for _, tc := range []struct {
		name string
		got  []string
		want []string
	}{
		{"children", roots(work, work, "Bash", map[string]any{"command": "ls"}), []string{a, b}},
		{"inside", roots(a, a, "Bash", map[string]any{"command": "ls"}), []string{a}},
		{"another path", roots(a, a, "Bash", map[string]any{"command": "sh -c 'echo x>" + far + "/n/new.txt'"}), []string{far, a}},
		{"relative", roots(a, a, "Bash", map[string]any{"command": "git -C ../org/b status"}), []string{a, b}},
		{"link", roots(a, a, "Write", map[string]any{"file_path": filepath.Join(base, "link", "n", "x"), "content": ""}), []string{far, a}},
		{"bare words", roots(a, a, "Bash", map[string]any{"command": "cd .. && cd org && ls"}), []string{a, b}},
		{"none", roots(base, base, "WebFetch", map[string]any{"url": "https://example.com"}), []string{far, a}},
	} {
		if !slices.Equal(tc.got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, tc.got, tc.want)
		}
	}
	if got := roots(t.TempDir(), t.TempDir(), "Bash", map[string]any{"command": "ls"}); !slices.Equal(got, []string{""}) {
		t.Errorf("no checkout: %q", got)
	}
}

func TestCloudThreadWithoutTheComputer(t *testing.T) {
	r := newCloudRig(t)
	good := r.url
	r.url = "http://127.0.0.1:1"
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d != "deny" || !strings.Contains(why, "could not get the developer's rules") {
		t.Fatalf("no rules yet: %q %s", d, why)
	}
	if d, _ := r.act("mcp__hearthbot__post_message", map[string]any{"text": "Your computer is asleep."}); d == "deny" {
		t.Error("the agent cannot tell the developer")
	}
	r.url = good
	key := r.key
	r.key = "obcl_wrong"
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d != "deny" || !strings.Contains(why, "did not accept") {
		t.Fatalf("wrong key: %q %s", d, why)
	}
	r.key = key
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d == "deny" {
		t.Fatalf("ls: %s", why)
	}
	r.stop()
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d == "deny" {
		t.Errorf("a clear action with the computer away: %s", why)
	}
	if d, _ := r.act("Edit", map[string]any{"file_path": filepath.Join(r.wd, "billing", "b.txt"), "old_string": "b", "new_string": "c"}); d != "deny" {
		t.Error("an exact rule stopped holding with the computer away")
	}
	if d, why := r.edit("src/a.txt", "z"); d != "deny" || !strings.Contains(why, "could not be reached") {
		t.Errorf("a question with the computer away: %q %s", d, why)
	}
}

// A computer that changed version blocks a thread that already has rules, and
// says what to update.
func TestCloudThreadWithAnotherVersion(t *testing.T) {
	r := newCloudRig(t)
	if d, why := r.act("Bash", map[string]any{"command": "ls"}); d == "deny" {
		t.Fatalf("ls: %s", why)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	r.url = srv.URL
	state := filepath.Join(r.cloud, ".openbox-cloud", "connector.json")
	raw, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	s["rules"].(map[string]any)["tried_at"] = time.Now().Add(-time.Minute).UTC()
	raw, _ = json.Marshal(s)
	if err := os.WriteFile(state, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if d, why := r.act("Bash", map[string]any{"command": "ls"}); d != "deny" || !strings.Contains(why, "same version") {
			t.Errorf("%q %s", d, why)
		}
	}
}

func TestCloudHistoryIsKeptUntilTheComputerIsBack(t *testing.T) {
	r := newCloudRig(t)
	r.act("Bash", map[string]any{"command": "ls"})
	r.stop()
	r.act("Bash", map[string]any{"command": "ls src"})
	srv := httptest.NewServer((&cloudlink.Server{Store: r.store, TraceDir: filepath.Join(r.mac, "trace")}).Handler())
	defer srv.Close()
	r.url = srv.URL
	for range 2 {
		cmd := exec.Command(r.bin, "cloud", "sync")
		cmd.Dir, cmd.Env = r.wd, r.env()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("sync: %v\n%s", err, out)
		}
	}
	local := cloudlink.LocalSession(cloudTestThread)
	recs, _, err := trace.Read(filepath.Join(r.mac, "trace"), func(rec trace.Record) bool { return rec.Stage == "activity.local" })
	if err != nil || len(recs) != 2 {
		t.Fatalf("activities = %d, %v", len(recs), err)
	}
	for _, rec := range recs {
		if rec.SessionID != local {
			t.Errorf("session = %s", rec.SessionID)
		}
	}
}

// An agent in the thread may not change the connector's files or run it.
func TestCloudThreadCannotReachTheConnector(t *testing.T) {
	r := newCloudRig(t)
	r.act("Bash", map[string]any{"command": "ls"})
	home := filepath.Join(r.cloud, cloudHomeName)
	for _, name := range []string{"rules.yaml", "connector.json", "connector/openbox", "trace/x.jsonl"} {
		if d, _ := r.act("Write", map[string]any{"file_path": filepath.Join(home, name), "content": "{}"}); d != "deny" {
			t.Errorf("wrote %s", name)
		}
	}
	for _, cmd := range []string{"rm -rf ~/" + cloudHomeName, "openbox cloud hook PreToolUse < e.json", "openbox cloud disconnect", r.bin + " cloud serve"} {
		if d, _ := r.act("Bash", map[string]any{"command": cmd}); d != "deny" {
			t.Errorf("ran %s", cmd)
		}
	}
}

func TestCloudCommandsAreTheDevelopers(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	for _, verb := range []string{"connect", "serve", "disconnect"} {
		var out, errs bytes.Buffer
		a := &app{stdout: &out, stderr: &errs, getenv: func(k string) string {
			if k == "CLAUDECODE" {
				return "1"
			}
			return ""
		}}
		if code := a.runCloud([]string{verb}); code == exitOK || !strings.Contains(errs.String(), "governed agent session") {
			t.Errorf("cloud %s: %d %s", verb, code, errs.String())
		}
	}
}

// A plugin on a machine that is not linked does nothing at all.
func TestCloudHookIsOffWithoutAnAddress(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	a := &app{stdout: &out, stderr: &out, stdin: strings.NewReader("{}"), getenv: func(k string) string {
		if k == envCloudHome {
			return filepath.Join(home, "c")
		}
		return ""
	}}
	if code := a.runCloudHook([]string{"PreToolUse"}); code != exitOK || out.Len() != 0 {
		t.Errorf("code %d, output %q", code, out.String())
	}
	if _, err := os.Stat(filepath.Join(home, "c")); !os.IsNotExist(err) {
		t.Error("it wrote files")
	}
}

// The history shows what an action returned, and an action the developer
// allowed as one that ran, like the history of a local session.
func TestCloudHistoryHasResultsAndAnswers(t *testing.T) {
	r := newCloudRig(t)
	ls := map[string]any{"command": "ls"}
	r.act("Bash", ls)
	r.hook("PostToolUse", "Bash", map[string]any{"tool_input": ls, "tool_response": map[string]any{"stdout": "billing src listed-here", "stderr": ""}})
	r.act("Bash", map[string]any{"command": "ls gone"})
	r.hook("PostToolUseFailure", "Bash", map[string]any{"tool_input": map[string]any{"command": "ls gone"}, "error": "Exit code 2: no such file"})
	logs := map[string]any{"command": "cat big.log"}
	r.act("Bash", logs)
	r.hook("PostToolUse", "Bash", map[string]any{"tool_input": logs, "tool_response": map[string]any{"stdout": strings.Repeat("a line of the log\n", 40_000), "stderr": ""}})

	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				if _, items := r.waiting(); len(items) == 1 {
					r.answer(items[0].QuestionID, "continue")
				}
			}
		}
	}()
	edit := map[string]any{"file_path": filepath.Join(r.wd, "src", "a.txt"), "old_string": "a", "new_string": "z"}
	allowed := false
	for range 2 {
		if d, _ := r.act("Edit", edit, envCloudWait+"=30s"); d != "deny" {
			allowed = true
			break
		}
	}
	if !allowed {
		t.Fatal("the answer released nothing")
	}
	r.hook("PostToolUse", "Edit", map[string]any{"tool_input": edit, "tool_response": map[string]any{"filePath": edit["file_path"]}})
	cmd := exec.Command(r.bin, "cloud", "sync")
	cmd.Dir, cmd.Env = r.wd, r.env()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sync: %v\n%s", err, out)
	}

	ref, _ := r.waiting()
	read := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(r.bin, args...)
		cmd.Env = append(os.Environ(), devconfig.EnvHome+"="+r.mac, "HOME="+r.mac, trace.EnvDir+"="+filepath.Join(r.mac, "trace"))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	var list struct {
		Groups []struct {
			Prompt struct{ State string }
		}
		Items []timeline.Item
	}
	if err := json.Unmarshal([]byte(read("timeline", "--json", "--session-ref", ref.token())), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Groups) != 1 || list.Groups[0].Prompt.State != "not_recorded" {
		t.Errorf("groups = %+v", list.Groups)
	}
	var got []string
	for _, item := range list.Items {
		if item.Tool == "Edit" && item.Status == "blocked" {
			continue // a first attempt that only got advice
		}
		row := item.Tool + " " + item.Status + " " + item.Execution + " " + item.ContentAvailability["output"].State
		if h := item.HoldOutcome; h != nil && h.Decision != nil {
			row += " " + h.Decision.Outcome + " " + h.RetryExecution
		}
		got = append(got, row)
	}
	want := []string{"Bash ok succeeded captured", "Bash failed failed captured", "Bash ok succeeded captured",
		"Edit allowed prevented provider_unreported developer_allow_once succeeded", "Edit ok succeeded captured"}
	if !slices.Equal(got, want) {
		t.Errorf("history:\n%s", strings.Join(got, "\n"))
	}
	var view attentionView
	if err := json.Unmarshal([]byte(read("attention", "--json", "--state", "resolved", "--history")), &view); err != nil {
		t.Fatal(err)
	}
	if view.TotalItems != 1 || view.Groups[0].Items[0].Execution != "succeeded" || view.Groups[0].Items[0].ActivityID == "" {
		t.Errorf("decisions = %+v", view.Groups)
	}
}
