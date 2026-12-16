package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const rulesLocalRepoFile = `version: 1
rules:
  - label: no-backend
    instruction: Do not change example-backend
    check:
      kind: path_scope
      deny: ["example-backend/**"]
    on_violation: acknowledge
    on_timeout: acknowledge
    owner: platform-team
`

const rulesLocalUserFile = `version: 1
rules:
  - label: keep-env
    instruction: Keep .env unchanged
    check:
      kind: path_scope
      deny: [".env"]
    on_violation: block
    on_timeout: block
    owner: me
`

const rulesLocalBrokenFile = `version: 1
rules:
  - label: bad-kind
    instruction: Use a regex check
    check:
      kind: regex
      pattern: "TODO"
    on_violation: acknowledge
    on_timeout: acknowledge
    owner: platform-team
`

// rulesLocalFixture is a checkout with a repo rule file, a home with a
// personal rule file and a local identity; the working directory is inside
// the checkout. It returns the home and the checkout root.
func rulesLocalFixture(t *testing.T, repoFile, userFile string) (home, root string) {
	t.Helper()
	home = isolateHome(t)
	root = rulesTestCheckout(t)
	if _, err := identity.Ensure(home); err != nil {
		t.Fatal(err)
	}
	if repoFile != "" {
		rulesLocalWrite(t, filepath.Join(root, filepath.FromSlash(localcore.RepoRuleFile)), repoFile)
	}
	if userFile != "" {
		rulesLocalWrite(t, filepath.Join(home, localcore.UserRuleFile), userFile)
	}
	// The hook keys the checkout on its resolved path, and so does the view.
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	return home, root
}

func rulesLocalWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func rulesLocalRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	a, out, errb := testApp(nil)
	code := a.run(append([]string{"rules", "show"}, args...))
	return code, out.String(), errb.String()
}

func TestRulesShowLocalListsEveryRuleWithItsSourceFile(t *testing.T) {
	home, root := rulesLocalFixture(t, rulesLocalRepoFile, rulesLocalUserFile)
	code, out, errOut := rulesLocalRun(t, "--local")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	repoPath := filepath.Join(root, ".git", rulefile.PrivateRepoStoreDir, "active", "constraints.yaml")
	userPath := filepath.Join(home, "rules.yaml")
	for _, want := range []string{
		"OpenBox rules for " + rulesTestRepo + " (local rule files)",
		"repo: " + repoPath + " (ready, 1 rule)",
		"user: " + userPath + " (ready, 1 rule)",
		"no-backend [active]",
		"  Instruction: Do not change example-backend",
		"  Source: " + repoPath,
		"keep-env [active]",
		"  On violation: block",
		"  Source: " + userPath,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestRulesShowLocalIsTheDefaultInStandaloneMode(t *testing.T) {
	rulesLocalFixture(t, rulesLocalRepoFile, "")
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	// No --provider and no server: standalone reads the rule files.
	code, out, errOut := rulesLocalRun(t)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "no-backend [active]") || !strings.Contains(out, "user: ") || !strings.Contains(out, "(missing)") {
		t.Fatalf("standalone rules show did not read the local files:\n%s", out)
	}
}

func TestRulesSetDryRunUsesLegacyWithoutMigrating(t *testing.T) {
	_, root := rulesLocalFixture(t, rulesLocalRepoFile, "")
	view, code, errOut := runRulesJSON(t, `{"id":"no-backend","remove":true}`, "set", "--json", "--dry-run")
	if code != exitOK || view["dry_run"] != true {
		t.Fatalf("dry run = %+v, exit %d; stderr=%s", view, code, errOut)
	}
	store := filepath.Join(root, ".git", rulefile.PrivateRepoStoreDir)
	if _, err := os.Lstat(store); !os.IsNotExist(err) {
		t.Fatalf("dry run created private rule state at %q: %v", store, err)
	}
	legacy := filepath.Join(root, filepath.FromSlash(localcore.RepoRuleFile))
	if data, err := os.ReadFile(legacy); err != nil || string(data) != rulesLocalRepoFile {
		t.Fatalf("legacy rule changed during dry run: %q, %v", data, err)
	}
}

func TestRulesShowLocalIncludesActiveSuppressions(t *testing.T) {
	home, root := rulesLocalFixture(t, rulesLocalRepoFile, "")
	id, err := identity.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	pack, err := localcore.FileSource{RepoRoot: root, AgentID: id.AgentID}.Pack(rulesTestRepo)
	if err != nil || len(pack.Rules) != 1 {
		t.Fatalf("pack = %+v, %v", pack, err)
	}
	r := pack.Rules[0]
	state := map[string]any{
		"version": 1,
		"suppressions": []map[string]any{{
			"rule_uid": r.RuleUID, "rule_revision_uid": r.RuleRevisionUID, "repo": rulesTestRepo,
			"path": "example-backend/src/app.ts", "check_kind": "path_scope", "fingerprint": strings.Repeat("ab", 32),
			"finding_id": "55555555-5555-4555-8555-555555555555", "created_at": time.Now().UTC(),
		}},
	}
	raw, _ := json.Marshal(state)
	rulesLocalWrite(t, filepath.Join(home, "standalone", "acks.json"), string(raw))
	const shown = "  Suppression: example-backend/src/app.ts"
	// A suppression from before signing, or written by anything but
	// OpenBox, is not active.
	if _, out, _ := rulesLocalRun(t, "--local"); strings.Contains(out, shown) {
		t.Fatalf("an unsigned suppression is shown as active:\n%s", out)
	}
	// The developer's own suppression is made the real way: the local
	// decision records the finding, and their confirmed `wrong` reply to it
	// signs the suppression.
	const run = "run-rules-local"
	facts := fmt.Sprintf(`{"facts_version":1,"action_id":%q,"attempt_id":%q,"repo":%q,`+
		`"pack":{"generation":%d,"policy_hash":%q,"etag":"\"%s\""},"coverage":"complete",`+
		`"results":[{"rule_uid":%q,"rule_revision_uid":%q,"result":"violation",`+
		`"occurrences":[{"path":"example-backend/src/app.ts","fingerprint":%q}]}]}`,
		uuid.NewString(), uuid.NewString(), rulesTestRepo, pack.Generation, pack.PolicyHash, pack.PolicyHash,
		r.RuleUID, r.RuleRevisionUID, strings.Repeat("ab", 32))
	var f orgconstraints.Facts
	if err := json.Unmarshal([]byte(facts), &f); err != nil {
		t.Fatal(err)
	}
	acks := localcore.OpenAckStore(home, devconfig.RetentionWindow())
	eval, err := localcore.Evaluate(f, pack, acks, localcore.Action{SessionID: run, ActivityType: "Edit",
		ActivityInput: json.RawMessage(`{"file_path":"example-backend/src/app.ts"}`)}, time.Now().UTC())
	if err != nil || len(eval.ConstraintDecision.Unresolved) != 1 {
		t.Fatalf("Evaluate = %+v, %v; want one finding", eval, err)
	}
	approvalsigtest.Confirmed(t, false)
	if _, err := acks.Acknowledge(context.Background(), client.AckRequest{RequestID: uuid.NewString(), SessionID: run, Channel: "prompt",
		Reason: "the backend owns this file",
		Items:  []client.AckItem{{FindingID: eval.ConstraintDecision.Unresolved[0].FindingID, Type: "wrong"}}}); err != nil {
		t.Fatalf("the developer's wrong reply: %v", err)
	}

	code, out, errOut := rulesLocalRun(t, "--local")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "  Suppression: example-backend/src/app.ts (path_scope, fingerprint "+strings.Repeat("ab", 32)+")") {
		t.Fatalf("output lacks the suppression:\n%s", out)
	}

	code, out, _ = rulesLocalRun(t, "--local", "--json")
	if code != exitOK {
		t.Fatalf("--json exit %d", code)
	}
	var v struct {
		Mode  string `json:"mode"`
		Repo  string `json:"repo"`
		Files []struct {
			Scope, Path, Readiness string
		} `json:"files"`
		Rules []struct {
			Label      string `json:"label"`
			SourceFile string `json:"source_file"`
		} `json:"rules"`
		Suppressions []struct {
			RuleUID string `json:"rule_uid"`
			Path    string `json:"path"`
		} `json:"suppressions"`
	}
	requireMachineLines(t, out)
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("decode %s: %v", out, err)
	}
	if v.Mode != "local" || v.Repo != rulesTestRepo || len(v.Files) != 2 || len(v.Rules) != 1 ||
		v.Rules[0].SourceFile != filepath.Join(root, ".git", rulefile.PrivateRepoStoreDir, "active", "constraints.yaml") ||
		len(v.Suppressions) != 1 || v.Suppressions[0].RuleUID != r.RuleUID {
		t.Fatalf("json view = %+v", v)
	}
}

func TestRulesShowLocalReportsAFailedFile(t *testing.T) {
	home, _ := rulesLocalFixture(t, rulesLocalRepoFile, rulesLocalBrokenFile)
	code, out, _ := rulesLocalRun(t, "--local")
	if code != exitError {
		t.Fatalf("exit %d, want %d for a failed rule file", code, exitError)
	}
	userPath := filepath.Join(home, "rules.yaml")
	for _, want := range []string{
		"user: " + userPath + " (failed)",
		"check.kind must be one of",
		"every governed call is blocked until this file is fixed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "no-backend [active]") {
		t.Errorf("a failed pack still listed rules as if they applied:\n%s", out)
	}
}

func TestRulesShowLocalOutsideAGitCheckoutUsesTheDirectory(t *testing.T) {
	home := isolateHome(t)
	if _, err := identity.Ensure(home); err != nil {
		t.Fatal(err)
	}
	rulesLocalWrite(t, filepath.Join(home, localcore.UserRuleFile), rulesLocalUserFile)
	code, out, errOut := rulesLocalRun(t, "--local")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "OpenBox rules for local/") || !strings.Contains(out, "keep-env [active]") {
		t.Fatalf("output:\n%s", out)
	}
}

// The app has no working directory: --repo names the checkout, and each
// rule says which file it comes from so the app can tell what it may edit.
func TestRulesJSONLocalTakesARepoAndNamesTheAuthority(t *testing.T) {
	_, root := rulesLocalFixture(t, rulesLocalRepoFile, rulesLocalUserFile)
	t.Chdir(t.TempDir())
	code, out, errOut := rulesLocalRun(t, "--local", "--repo", root, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	doc := requireMachineLines(t, out)[0]
	if doc["repo"] != rulesTestRepo {
		t.Fatalf("repo = %v", doc["repo"])
	}
	seen := map[any]bool{}
	for _, raw := range doc["rules"].([]any) {
		seen[raw.(map[string]any)["authority"]] = true
	}
	if !seen["repo"] || !seen["personal"] {
		t.Fatalf("authorities = %v", seen)
	}
}

func TestRulesShowLocalListsRulesNotCheckedYet(t *testing.T) {
	_, root := rulesLocalFixture(t, "version: 2\nrules:\n  - text: Do not change example-backend\n  - text: Keep the API stable\n", "")
	code, out, errOut := rulesLocalRun(t, "--local")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	repoPath := filepath.Join(root, ".git", rulefile.PrivateRepoStoreDir, "active", "constraints.yaml")
	for _, want := range []string{
		"repo: " + repoPath + " (ready-empty, 0 rules, 2 not checked yet)",
		"do-not-change-example-backend [not checked yet]",
		"  Instruction: Keep the API stable",
		"`openbox rules compile --all`",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
