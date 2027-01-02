package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const rulesTestRepo = "github.com/acme/example"

func rulesTestCheckout(t *testing.T) string {
	t.Helper()
	repo := gitRepoWithACommit(t)
	for _, args := range [][]string{
		{"remote", "add", "origin", "git@GitHub.com:Acme/Example.git"},
		{"branch", "-m", "feat/PROJ-123-rules"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	subdir := filepath.Join(repo, "src")
	if err := os.Mkdir(subdir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(subdir)
	return repo
}

func rulesTestPack(t *testing.T, tool string) orgconstraints.Pack {
	t.Helper()
	return orgconstraints.Pack{
		PackVersion: 1, AgentID: testAgentIDFor(t, tool), Repo: rulesTestRepo,
		Readiness: "ready", Generation: 1, PolicyHash: strings.Repeat("a", 64),
		ValidUntil: time.Now().Add(time.Minute),
		Rules: []orgconstraints.Rule{{
			RuleUID: "rule-1", RuleRevisionUID: "revision-1", Label: "Protect environment", Status: "active",
			Instruction: "Keep .env unchanged", ScopeType: "repo", ScopeRef: rulesTestRepo,
			Trigger: json.RawMessage(`{"paths":["**"]}`), Check: json.RawMessage(`{"kind":"path_scope","deny":[".env"]}`),
			CheckKind: "path_scope", OnViolation: "approve", OnTimeout: "block",
		}},
	}
}

// Exercise the real command, credentials, HTTP client and pack cache. Only
// the server and its already-issued workload token are fixtures.
func rulesTestIdentity(t *testing.T, tool string, handler http.HandlerFunc) {
	t.Helper()
	srv := memhttptest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v3/governance/constraints/pack" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.URL.Query().Get("repo") != rulesTestRepo || r.URL.Query().Get("ticket") != "PROJ-123" {
			t.Errorf("wrong repository/ticket: %s", r.URL.RawQuery)
		}
		if r.Header.Get("Authorization") != "Bearer obx_test_k" ||
			r.Header.Get("X-OpenBox-Workload-Token") != "rules-test-"+tool {
			t.Error("request did not use the selected provider's workload identity")
		}
		handler(w, r)
	}))
	for _, p := range []string{"claude-code", "codex"} {
		seedToolCredentials(t, p, testAgentIDFor(t, p))
		if err := devconfig.WriteConfig(seedDevConfigPath(t, p), devconfig.Update{BaseURL: srv.URL}); err != nil {
			t.Fatal(err)
		}
		key, err := workloadauth.ParsePrivateKey(testWorkloadKeyOnce)
		if err != nil {
			t.Fatal(err)
		}
		thumb, err := workloadauth.Thumbprint(&key.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		path, err := devconfig.WorkloadTokenCachePathFor(p)
		if err != nil {
			t.Fatal(err)
		}
		cache, err := workloadauth.NewFileCache(path, testWorkloadKeyOnce)
		if err != nil {
			t.Fatal(err)
		}
		if err := cache.Store(workloadauth.Entry{
			Binding:     workloadauth.CacheBinding(srv.URL, "obx_test_k", thumb),
			AccessToken: "rules-test-" + p, KeyThumbprint: thumb, ExpiresAt: time.Now().Add(5 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRulesShow_RefreshesAndUsesProviderIdentity(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			home := isolateHomeUnbound(t)
			rulesTestCheckout(t)
			pack := rulesTestPack(t, tool)
			var calls atomic.Int32
			rulesTestIdentity(t, tool, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				if n == 1 && r.Header.Get("If-None-Match") != "" {
					t.Error("first fetch unexpectedly had an ETag")
				}
				if n == 2 && r.Header.Get("If-None-Match") != `"rules-v1"` {
					t.Error("second fetch did not revalidate the cached pack")
				}
				if n == 3 {
					if r.Header.Get("If-None-Match") != `"rules-v2"` {
						t.Error("third fetch did not revalidate the updated pack")
					}
					w.WriteHeader(http.StatusNotModified)
					return
				}
				current := pack
				current.Rules = append([]orgconstraints.Rule(nil), pack.Rules...)
				current.Generation = int64(n)
				if n == 2 {
					current.Rules[0].Instruction = "Keep .env and secrets unchanged"
				}
				w.Header().Set("ETag", fmt.Sprintf(`"rules-v%d"`, n))
				_ = json.NewEncoder(w).Encode(current)
			})
			for n := 1; n <= 3; n++ {
				a, out, errb := testApp(nil)
				args := []string{"rules", "show", "--provider", tool}
				if n == 3 {
					args = append(args, "--json")
				}
				if code := a.run(args); code != exitOK {
					t.Fatalf("fetch %d: exit %d: %s", n, code, errb)
				}
				if n < 3 {
					for _, want := range []string{rulesTestRepo, "Protect environment [active]", "require admin approval", `"deny":[".env"]`, "If check unavailable: block"} {
						if !strings.Contains(out.String(), want) {
							t.Errorf("missing %q: %s", want, out)
						}
					}
				} else {
					requireMachineLines(t, out.String())
					var v rulesView
					if err := json.Unmarshal(out.Bytes(), &v); err != nil {
						t.Fatal(err)
					}
					if v.Provider != tool || v.AgentID != testAgentIDFor(t, tool) || v.Generation != 2 || len(v.Rules) != 1 || v.Suppressions == nil {
						t.Fatalf("wrong JSON view: %+v", v)
					}
				}
				if n > 1 && !strings.Contains(out.String(), "Keep .env and secrets unchanged") {
					t.Fatalf("fresh server change was not displayed: %s", out)
				}
				if devconfig.BoundProvider() != "" {
					t.Fatal("command left a provider bound")
				}
			}
			if calls.Load() != 3 {
				t.Fatalf("fetches = %d; every show must check OpenBox", calls.Load())
			}
			cache := orgconstraints.Cache{Dir: filepath.Join(home, "constraint-packs", tool), Provider: tool, AgentID: testAgentIDFor(t, tool)}
			cached := cache.Load(rulesTestRepo, "PROJ-123")
			if cached == nil || cached.Pack.Generation != 2 {
				t.Fatal("command did not refresh the hook's pack cache")
			}
		})
	}
}

func TestRulesShow_RefusesUnavailableOrWrongPacksWithoutPrintingCachedRules(t *testing.T) {
	for _, failure := range []string{"unready", "server error", "wrong agent", "wrong repo"} {
		t.Run(failure, func(t *testing.T) {
			isolateHomeUnbound(t)
			rulesTestCheckout(t)
			pack := rulesTestPack(t, "claude-code")
			var calls atomic.Int32
			rulesTestIdentity(t, "claude-code", func(w http.ResponseWriter, r *http.Request) {
				current := pack
				if calls.Add(1) > 1 {
					switch failure {
					case "unready":
						w.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprint(w, `{"readiness":"pending"}`)
						return
					case "server error":
						w.WriteHeader(http.StatusInternalServerError)
						return
					case "wrong agent":
						current.AgentID = testAgentIDFor(t, "codex")
					case "wrong repo":
						current.Repo = "github.com/acme/another"
					}
				}
				_ = json.NewEncoder(w).Encode(current)
			})
			args := []string{"rules", "show", "--provider", "claude-code"}
			a, _, errb := testApp(nil)
			if code := a.run(args); code != exitOK {
				t.Fatalf("initial fetch: %s", errb)
			}
			a, out, errb := testApp(nil)
			if code := a.run(args); code != exitError || out.Len() != 0 || !strings.Contains(errb.String(), "fetch OpenBox rules") {
				t.Fatalf("failure displayed success or stale rules: exit %d, out %s, err %s", code, out, errb)
			}
		})
	}
}

func TestRulesShow_EmptyRules(t *testing.T) {
	isolateHomeUnbound(t)
	rulesTestCheckout(t)
	pack := rulesTestPack(t, "claude-code")
	pack.Readiness, pack.Generation, pack.Rules = "ready-empty", 0, nil
	rulesTestIdentity(t, "claude-code", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pack)
	})
	for _, asJSON := range []bool{false, true} {
		a, out, errb := testApp(nil)
		args := []string{"rules", "show", "--provider", "claude-code"}
		if asJSON {
			args = append(args, "--json")
		}
		if code := a.run(args); code != exitOK {
			t.Fatalf("empty pack: %s", errb)
		}
		if !asJSON && !strings.Contains(out.String(), "No OpenBox rules apply to this repository.") {
			t.Fatalf("empty listing: %s", out)
		}
		if asJSON {
			requireMachineLines(t, out.String())
			var v rulesView
			if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.Rules == nil || len(v.Rules) != 0 {
				t.Fatalf("empty JSON: %s (%v)", out, err)
			}
		}
	}
}

func TestRulesShow_AdvisoryActionsAndCurrentSuppressions(t *testing.T) {
	isolateHomeUnbound(t)
	rulesTestCheckout(t)
	pack := rulesTestPack(t, "claude-code")
	pack.Rules[0].Status = "advisory"
	pack.Rules[0].OnViolation = "block"
	pack.Rules[0].OnTimeout = "acknowledge"
	pack.Suppressions = []orgconstraints.Suppression{
		{RuleUID: "rule-1", RuleRevisionUID: "revision-1", Path: ".env.example", CheckKind: "path_scope", Fingerprint: "current-match"},
		{RuleUID: "rule-1", RuleRevisionUID: "old-revision", Path: ".env.old", CheckKind: "path_scope", Fingerprint: "old-match"},
	}
	rulesTestIdentity(t, "claude-code", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(pack)
	})
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "show", "--provider", "claude-code"}); code != exitOK {
		t.Fatalf("advisory pack: %s", errb)
	}
	for _, want := range []string{"[advisory]", "On violation: block", "require developer acknowledgement", "advisory only", "Suppression: .env.example", "current-match"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
	if strings.Contains(out.String(), "old-match") {
		t.Fatalf("obsolete suppression shown for current rule: %s", out)
	}
}

func TestRulesShow_RequiresProviderRepositoryAndCredentials(t *testing.T) {
	isolateHomeUnbound(t)
	for _, args := range [][]string{
		{"rules"}, {"rules", "delete"}, {"rules", "show"},
		{"rules", "show", "--provider", "../claude-code"},
		{"rules", "show", "--provider", "claude-code", "extra"},
		{"rules", "show", "--provider", "claude-code"}, // no repository yet
	} {
		a, out, _ := testApp(nil)
		if code := a.run(args); code != exitError || out.Len() != 0 {
			t.Errorf("invalid command %v: exit %d, out %s", args, code, out)
		}
	}
	rulesTestCheckout(t)
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "show", "--provider", "claude-code"}); code != exitError || out.Len() != 0 || !strings.Contains(errb.String(), "load claude-code identity") {
		t.Fatalf("missing credentials: exit %d, out %s, err %s", code, out, errb)
	}
}
