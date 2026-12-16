package safetyhook

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// signedBlockList is a canonical bundle carrying a block list, signed over
// the literal the backend would serve.
func signedBlockList(key ed25519.PrivateKey, blockList string) []byte {
	body := `{"block_list":` + blockList + `,"corpus_diff":null,"locks":[],"mal_index":null,"organization_id":"demo","schema":1}`
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(body)))
	return []byte(body[:len(body)-1] + `,"signature":"` + signature + `","signing_key_id":"pin-1"}`)
}

// ineligibleRule is a corpus rule the hook may not run synchronously.
func ineligibleRule(t *testing.T) string {
	t.Helper()
	cat, err := atr.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range cat.Order {
		if r := cat.Rules[id]; !r.SyncEligible {
			return id
		}
	}
	t.Skip("every corpus rule is sync-eligible")
	return ""
}

// With the threat and organization checks at Block, matching a rule in a
// verified organization bundle attributes the denial to organization policy.
// Under Recommended the same match warns. The bundle retains only rules
// eligible for this build.
func TestTeamBlockListBlocksAtBlock(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cat, err := atr.LoadCatalogue()
	if err != nil {
		t.Fatal(err)
	}
	dir := lockEnv(t, "")
	block := func() {
		t.Helper()
		settingstest.Save(t, dir, settings.File{Version: settings.FileVersion,
			Checks: map[string]string{builtin.CheckThreatInToolCall: settings.Enforce, builtin.CheckOrgBlockList: settings.Enforce}})
	}
	block()
	root := t.TempDir()
	input := hookflow.RuntimeATRInput{Provider: "claude-code", SessionRef: "fixture-team",
		ProjectRoot: root, Checkpoint: atr.CheckpointToolCall, Tool: "Bash",
		Content: "echo " + "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)}
	baseline := hookflow.EvaluateWrappedATRSecurity(context.Background(), input)
	rule := baseline.DecidingRule
	if baseline.Final != atr.VerdictDeny || baseline.Source != "atr" || rule == "" {
		t.Fatalf("baseline = %+v, want corpus denial for the synthetic credential", baseline)
	}
	bad := ineligibleRule(t)
	hash := cat.Rules[rule].PatternHash
	bl := `{"corpus_version":"v1","pattern_hashes":{"` + rule + `":"` + hash + `","` + bad + `":null},"rule_ids":["` + rule + `","` + bad + `"],"signed_at":"2026-11-01T00:00:00.000Z","version":3}`
	srv := newBundleServer(t, signedBlockList(key, bl), nil)
	t.Setenv(devconfig.EnvBackendURL, srv.url)
	pin(t, pub)
	Register(log.New(io.Discard, "", 0), time.Now().Add(5*time.Second))
	result := hookflow.EvaluateWrappedATRSecurity(context.Background(), input)
	if result.Final != atr.VerdictDeny || result.Source != "organization_atr" || result.DecidingRule != rule {
		t.Fatalf("decision = %+v, want the organization rule %s to deny", result, rule)
	}
	settingstest.Save(t, dir, settings.File{Version: settings.FileVersion})
	if warned := hookflow.EvaluateWrappedATRSecurity(context.Background(), input); warned.Final != atr.VerdictAllow || warned.OrgWarned != rule {
		t.Fatalf("Recommended decision = %+v, want the organization rule %s to warn", warned, rule)
	}
	block()
	b, err := teamBundle(context.Background(), log.New(io.Discard, "", 0))
	if err != nil || b == nil {
		t.Fatal(err)
	}
	tl := teamBlockListOf(log.New(io.Discard, "", 0), b)
	if tl.Version != 3 || strings.Join(tl.Rules, ",") != rule {
		t.Fatalf("team list = %+v, want version 3 with only the eligible rule", tl)
	}
	st, err := CachedBundleStatus()
	if err != nil || !st.Pinned || st.State != BundleFresh || st.BlockListVersion != 3 {
		t.Fatalf("CachedBundleStatus = %+v %v", st, err)
	}
}

// A rule whose signed pattern hash is not this build's is not enforced.
func TestTeamBlockListSkipsADifferentPattern(t *testing.T) {
	other := "0000"
	bl := &bundleBlockList{Version: 1, RuleIDs: []string{"ATR-2026-00121"}, PatternHashes: map[string]*string{"ATR-2026-00121": &other}}
	if got := teamRules(log.New(io.Discard, "", 0), bl); len(got) != 0 {
		t.Fatalf("teamRules = %v, want the mismatched rule left out", got)
	}
	bl.PatternHashes = map[string]*string{}
	if got := teamRules(log.New(io.Discard, "", 0), bl); len(got) != 1 {
		t.Fatalf("teamRules = %v, want the rule when no hash is pinned", got)
	}
}

// A malformed block list is dropped and the bundle's locks kept.
func TestBundleBlockListOutOfShapeIsDropped(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, bl := range []string{
		`{"corpus_version":"v1","pattern_hashes":{},"rule_ids":["not-a-rule"],"signed_at":"x","version":1}`,
		`{"corpus_version":"v1","pattern_hashes":{},"rule_ids":["ATR-2026-00121"],"signed_at":"x","version":0}`,
		`{"corpus_version":"v1","pattern_hashes":{},"rule_ids":["ATR-2026-00121","ATR-2026-00121"],"signed_at":"x","version":1}`,
	} {
		b, err := verifyBundle(signedBlockList(key, bl), "demo", "pin-1", pub)
		if err != nil || b.blockList != nil || b.locks == nil {
			t.Fatalf("%s: bundle = %+v %v, want verified with no block list", bl, b, err)
		}
	}
}

// A verified bundle older than store.StaleAfter is stale, yet still used.
func TestBundleStatusStaleAfterMaxAge(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	srv := newBundleServer(t, signedLocks(key, `[{"check":"personal_data","mode":"enforce"}]`), nil)
	dir := lockEnv(t, srv.url)
	if st, _ := CachedBundleStatus(); st.Pinned || st.State != BundleMissing {
		t.Fatalf("no pin: %+v", st)
	}
	pin(t, pub)
	if st, _ := CachedBundleStatus(); !st.Pinned || st.State != BundleMissing {
		t.Fatalf("pinned, nothing fetched: %+v", st)
	}
	if _, err := TeamLocks(context.Background(), log.New(io.Discard, "", 0)); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "bundle", "*.json"))
	if len(files) != 1 {
		t.Fatalf("cache files %v", files)
	}
	old := time.Now().Add(-store.StaleAfter - time.Hour)
	if err := os.Chtimes(files[0], old, old); err != nil {
		t.Fatal(err)
	}
	srv.phase.Store(2) // outage: the stale bundle is kept
	locks, err := TeamLocks(context.Background(), log.New(io.Discard, "", 0))
	if err != nil || len(locks) != 1 {
		t.Fatalf("locks under an outage = %v %v, want the stale bundle's", locks, err)
	}
	st, _ := CachedBundleStatus()
	if st.State != BundleStale || st.Age < store.StaleAfter {
		t.Fatalf("status = %+v, want stale", st)
	}
}
