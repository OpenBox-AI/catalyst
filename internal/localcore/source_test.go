package localcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const (
	testRepo  = "local/dev/project"
	testAgent = "local-00000000-0000-4000-8000-000000000001"
)

func ruleFile(rules ...string) string {
	return "version: 1\nrules:\n" + strings.Join(rules, "")
}

func pathRule(label, onViolation, onTimeout string, deny ...string) string {
	return "  - label: " + label + "\n" +
		"    instruction: keep out of " + strings.Join(deny, ", ") + "\n" +
		"    check:\n      kind: path_scope\n      deny: [\"" + strings.Join(deny, "\", \"") + "\"]\n" +
		"    on_violation: " + onViolation + "\n" +
		"    on_timeout: " + onTimeout + "\n" +
		"    reason_policy: optional\n" +
		"    owner: me\n"
}

type fileSourceFixture struct {
	src  FileSource
	repo string // the repo rule file
	user string // the personal rule file
}

func newFileSourceFixture(t *testing.T) fileSourceFixture {
	t.Helper()
	root, home := t.TempDir(), t.TempDir()
	return fileSourceFixture{
		src:  FileSource{RepoRoot: root, Home: home, AgentID: testAgent, Repo: testRepo},
		repo: filepath.Join(root, ".openbox", "constraints.yaml"),
		user: filepath.Join(home, "rules.yaml"),
	}
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fetchPack(t *testing.T, src FileSource) orgconstraints.Pack {
	t.Helper()
	resp, err := src.FetchConstraintPack(context.Background(), testRepo, "", "")
	if err != nil {
		t.Fatalf("FetchConstraintPack: %v", err)
	}
	if resp.Unready || resp.NotModified {
		t.Fatalf("unexpected response %+v", resp)
	}
	var p orgconstraints.Pack
	if err := json.Unmarshal(resp.Body, &p); err != nil {
		t.Fatalf("decode pack: %v", err)
	}
	if want := rulefile.ETag(p); resp.ETag != want {
		t.Fatalf("ETag = %q, want %q", resp.ETag, want)
	}
	return p
}

// servedThroughCache runs the pack through the same cache path the org gate
// uses, so the pack passes the validation every served pack passes.
func servedThroughCache(t *testing.T, src FileSource) *orgconstraints.Cached {
	t.Helper()
	c := orgconstraints.Cache{Dir: t.TempDir(), Provider: "claude-code", AgentID: testAgent}
	got, err := c.Current(context.Background(), src, testRepo, "", false)
	if err != nil {
		t.Fatalf("Cache.Current refused the local pack: %v", err)
	}
	return got
}

func TestFileSourceRepoOnly(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, ruleFile(pathRule("no-vendor", "block", "block", "vendor/**")))
	p := fetchPack(t, f.src)
	if p.Readiness != "ready" || len(p.Rules) != 1 || p.Rules[0].ScopeType != "repo" || p.Rules[0].ScopeRef != testRepo {
		t.Fatalf("pack = %+v", p)
	}
	if p.AgentID != testAgent || p.Repo != testRepo {
		t.Fatalf("pack coordinates = %s %s", p.AgentID, p.Repo)
	}
	if got := servedThroughCache(t, f.src); !got.Pack.Active() {
		t.Fatalf("cache served an inactive pack: %+v", got.Pack)
	}
}

func TestFileSourceUserOnly(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.user, ruleFile(pathRule("no-secrets-dir", "acknowledge", "acknowledge", "secrets/**")))
	p := fetchPack(t, f.src)
	if p.Readiness != "ready" || len(p.Rules) != 1 || p.Rules[0].ScopeType != "user" || p.Rules[0].ScopeRef != "" {
		t.Fatalf("pack = %+v", p)
	}
	servedThroughCache(t, f.src)
}

func TestFileSourceBothWithAConflictTightens(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, ruleFile(
		pathRule("shared", "acknowledge", "acknowledge", "gen/**"),
		pathRule("repo-only", "acknowledge", "allow", "docs/**"),
	))
	writeFile(t, f.user, ruleFile(
		pathRule("shared", "block", "block", "gen/**"),
		pathRule("mine", "approve", "block", "tmp/**"),
	))
	p := fetchPack(t, f.src)
	byLabel := map[string]orgconstraints.Rule{}
	for _, r := range p.Rules {
		if _, dup := byLabel[r.Label]; dup {
			t.Fatalf("label %s served twice: %+v", r.Label, p.Rules)
		}
		byLabel[r.Label] = r
	}
	if len(byLabel) != 3 {
		t.Fatalf("rules = %+v, want shared, repo-only and mine", p.Rules)
	}
	shared := byLabel["shared"]
	if shared.OnViolation != "block" || shared.OnTimeout != "block" {
		t.Fatalf("shared rule = %s/%s, want the stricter block/block", shared.OnViolation, shared.OnTimeout)
	}
	if byLabel["mine"].OnViolation != "approve" || byLabel["repo-only"].OnTimeout != "allow" {
		t.Fatalf("an unshared rule changed: %+v", p.Rules)
	}
	// The policy hash covers the merged rules exactly.
	want, err := rulefile.PolicyHash(p.Rules, decideSettings())
	if err != nil || p.PolicyHash != want {
		t.Fatalf("policy hash = %s (%v), want %s", p.PolicyHash, err, want)
	}
	servedThroughCache(t, f.src)

	// An approve rule met by an acknowledge one keeps approve and blocks on
	// timeout, as the check spec requires.
	writeFile(t, f.repo, ruleFile(pathRule("shared", "acknowledge", "allow", "gen/**")))
	writeFile(t, f.user, ruleFile(pathRule("shared", "approve", "block", "gen/**")))
	p = fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].ScopeType != "repo" || p.Rules[0].OnViolation != "approve" || p.Rules[0].OnTimeout != "block" {
		t.Fatalf("approve merge = %+v", p.Rules)
	}

	// A loosening personal rule never weakens the repo's.
	writeFile(t, f.user, ruleFile(pathRule("shared", "acknowledge", "allow", "gen/**")))
	writeFile(t, f.repo, ruleFile(pathRule("shared", "block", "block", "gen/**")))
	p = fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].OnViolation != "block" || p.Rules[0].OnTimeout != "block" {
		t.Fatalf("loosened rule = %+v", p.Rules)
	}
}

// A new repository copy in probation never weakens an active personal rule
// with the same label: the active rule is the one served, active. Nor does a
// personal copy in probation weaken an active repository rule.
func TestFileSourceProbationCopyKeepsTheActiveRule(t *testing.T) {
	inProbation := func(rule string) string { return rule + "    status: probation\n" }
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, ruleFile(inProbation(pathRule("shared", "block", "block", "gen/**"))))
	writeFile(t, f.user, ruleFile(pathRule("shared", "block", "block", "src/**")))
	p := fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].Status != "active" || p.Rules[0].ScopeType != "user" || !strings.Contains(p.Rules[0].Instruction, "src/**") {
		t.Fatalf("merged rule = %+v, want the active personal rule", p.Rules)
	}

	writeFile(t, f.repo, ruleFile(pathRule("shared", "block", "block", "gen/**")))
	writeFile(t, f.user, ruleFile(inProbation(pathRule("shared", "block", "block", "src/**"))))
	p = fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].Status != "active" || p.Rules[0].ScopeType != "repo" {
		t.Fatalf("merged rule = %+v, want the active repository rule", p.Rules)
	}

	// Both in probation: the rule stays in probation.
	writeFile(t, f.repo, ruleFile(inProbation(pathRule("shared", "block", "block", "gen/**"))))
	p = fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].Status != "probation" {
		t.Fatalf("merged rule = %+v, want probation", p.Rules)
	}
	servedThroughCache(t, f.src)
}

func TestFileSourceMissingFilesAreReadyEmpty(t *testing.T) {
	f := newFileSourceFixture(t)
	p := fetchPack(t, f.src)
	if p.Readiness != "ready-empty" || len(p.Rules) != 0 {
		t.Fatalf("pack = %+v, want ready-empty", p)
	}
	if got := servedThroughCache(t, f.src); got.Pack.Active() {
		t.Fatal("an empty pack reads as active")
	}
}

func TestFileSourceBadFileIsFailed(t *testing.T) {
	for name, path := range map[string]func(fileSourceFixture) string{
		"repo": func(f fileSourceFixture) string { return f.repo },
		"user": func(f fileSourceFixture) string { return f.user },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFileSourceFixture(t)
			writeFile(t, path(f), "version: 3\nrules: []\n")
			resp, err := f.src.FetchConstraintPack(context.Background(), testRepo, "", "")
			if err != nil {
				t.Fatalf("a bad file is a failed pack, not an error: %v", err)
			}
			if !resp.Unready || !strings.HasPrefix(resp.Readiness, "failed") || !strings.Contains(resp.Readiness, "version must be 1 or 2") {
				t.Fatalf("response = %+v, want failed with the parse error", resp)
			}
			if !strings.Contains(resp.Readiness, path(f)) {
				t.Fatalf("readiness %q does not name the file", resp.Readiness)
			}
			_, err = f.src.Pack(testRepo)
			var rfe *RuleFileError
			if !errors.As(err, &rfe) || rfe.Path != path(f) || !strings.Contains(rfe.Err.Error(), "version must be 1 or 2") ||
				strings.Contains(rfe.Err.Error(), rfe.Path) {
				t.Fatalf("Pack error = %v, want a RuleFileError naming the file once and carrying the parse error", err)
			}
		})
	}
}

func TestFileSourceNotModifiedAndPicksUpEdits(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, ruleFile(pathRule("no-vendor", "block", "block", "vendor/**")))
	first, err := f.src.FetchConstraintPack(context.Background(), testRepo, "", "")
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.src.FetchConstraintPack(context.Background(), testRepo, "", first.ETag)
	if err != nil || !again.NotModified || again.ETag != first.ETag || len(again.Body) != 0 {
		t.Fatalf("conditional fetch = %+v (%v), want not modified", again, err)
	}

	// The cache refetches on every use (the pack carries no validity
	// window), so an edited file takes effect at once.
	c := orgconstraints.Cache{Dir: t.TempDir(), Provider: "codex", AgentID: testAgent, Now: func() time.Time { return time.Now() }}
	if _, err := c.Current(context.Background(), f.src, testRepo, "", false); err != nil {
		t.Fatal(err)
	}
	writeFile(t, f.repo, ruleFile(pathRule("no-vendor", "block", "block", "vendor/**"), pathRule("no-dist", "block", "block", "dist/**")))
	got, err := c.Current(context.Background(), f.src, testRepo, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Pack.Rules) != 2 {
		t.Fatalf("cache served the old pack after an edit: %+v", got.Pack.Rules)
	}
}

func TestFileSourceUsesItsRepoWhenNoneIsAsked(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, ruleFile(pathRule("no-vendor", "block", "block", "vendor/**")))
	resp, err := f.src.FetchConstraintPack(context.Background(), "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	var p orgconstraints.Pack
	if err := json.Unmarshal(resp.Body, &p); err != nil || p.Repo != testRepo {
		t.Fatalf("pack repo = %q (%v), want %q", p.Repo, err, testRepo)
	}
}

func TestLocalRepoFallback(t *testing.T) {
	for _, tc := range []struct{ user, dir, want string }{
		{"Dev", "/x/My Project", "local/dev/my-project"},
		{"", "/x/app", "local/user/app"},
		{"a@b", "/", "local/a-b/checkout"},
	} {
		got := LocalRepo(tc.user, tc.dir)
		if got != tc.want || orgconstraints.CanonicalRepo(got) != got {
			t.Errorf("LocalRepo(%q, %q) = %q, want canonical %q", tc.user, tc.dir, got, tc.want)
		}
	}
}

// warn is the weakest action a rule file allows: a personal warn rule never
// loosens the repo's acknowledge, and a repo warn rule takes a personal
// block. A warn rule alone stays warn, allowing on timeout.
func TestFileSourceWarnIsTheWeakestWhenMerged(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, ruleFile(pathRule("shared", "acknowledge", "allow", "gen/**"), pathRule("repo-warn", "warn", "allow", "docs/**")))
	writeFile(t, f.user, ruleFile(pathRule("shared", "warn", "allow", "gen/**")))
	byLabel := map[string]orgconstraints.Rule{}
	for _, r := range fetchPack(t, f.src).Rules {
		byLabel[r.Label] = r
	}
	if r := byLabel["shared"]; r.OnViolation != "acknowledge" || r.OnTimeout != "allow" {
		t.Fatalf("shared = %s/%s, want the repo's acknowledge/allow", r.OnViolation, r.OnTimeout)
	}
	if r := byLabel["repo-warn"]; r.OnViolation != "warn" || r.OnTimeout != "allow" {
		t.Fatalf("repo-warn = %s/%s, want warn/allow as written", r.OnViolation, r.OnTimeout)
	}

	writeFile(t, f.repo, ruleFile(pathRule("shared", "warn", "allow", "gen/**")))
	writeFile(t, f.user, ruleFile(pathRule("shared", "block", "block", "gen/**")))
	p := fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].OnViolation != "block" || p.Rules[0].OnTimeout != "block" {
		t.Fatalf("warn met by block = %+v, want block/block", p.Rules)
	}
}

func TestFileSourceRetainsReadOperationWithoutRepeatingPath(t *testing.T) {
	f := newFileSourceFixture(t)
	if err := os.Mkdir(f.user, 0700); err != nil {
		t.Fatal(err)
	}
	_, err := f.src.AutonomousRules(testRepo)
	var file *RuleFileError
	var op *os.PathError
	if !errors.As(err, &file) || !errors.As(err, &op) || op.Path != f.user || op.Op != "read" && op.Op != "open" || strings.Contains(file.Err.Error(), f.user) {
		t.Fatalf("lost read operation or repeated path: %v", err)
	}
}
