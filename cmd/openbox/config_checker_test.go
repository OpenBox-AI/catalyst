package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// fakeCheckers serves each provider's built-in pair plus test-model, and
// reports the named providers signed in, without running either CLI.
func fakeCheckers(t *testing.T, signedIn ...string) {
	t.Helper()
	prevCatalog, prevProviders := inferenceCatalog, modelProviders
	t.Cleanup(func() { inferenceCatalog, modelProviders = prevCatalog, prevProviders })
	inferenceCatalog = func(_ context.Context, p string, _ lms.InferenceConfig) []lms.ModelOption {
		pair := lms.BuiltinPair(p)
		return []lms.ModelOption{
			{Model: pair.Model, Efforts: []string{lms.ModelDefault, pair.Effort}},
			{Model: p + "-test-model", Efforts: []string{lms.ModelDefault, "medium"}},
		}
	}
	modelProviders = func() []lms.ProviderStatus {
		var out []lms.ProviderStatus
		for _, p := range []string{lms.Claude, lms.Codex} {
			st := lms.ProviderStatus{Selection: lms.BuiltinPair(p), State: lms.CodeModelNotReady, Reason: "signed out"}
			if slices.Contains(signedIn, p) {
				st.State, st.Configured, st.Reason = lms.StateAvailable, true, ""
			}
			out = append(out, st)
		}
		return out
	}
}

func mustSet(t *testing.T, input string) {
	t.Helper()
	if code, out, errb := configRun(t, input, "set", "--json"); code != exitOK {
		t.Fatalf("set %s: exit %d\n%s\n%s", input, code, out, errb)
	}
}

func configDoc(t *testing.T, args ...string) map[string]any {
	t.Helper()
	code, out, errb := configRun(t, "", append([]string{"get", "--json"}, args...)...)
	if code != exitOK {
		t.Fatalf("get: exit %d: %s", code, errb)
	}
	return requireMachineLines(t, out)[0]
}

func inferenceFile(t *testing.T) string {
	t.Helper()
	h, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(h, "inference.json")
}

func TestCodexCheckedByClaudeRoundTrip(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	mustSet(t, `{"provider":"codex","changes":{"inference.provider":"claude-code","inference.model":"claude-code-test-model","inference.effort":"medium"}}`)

	saved := lms.Selection{Provider: lms.Claude, Model: "claude-code-test-model", Effort: "medium"}
	cfg, err := lms.LoadInference()
	if err != nil || cfg.Checker(lms.Codex) != saved || cfg.Checker(lms.Claude) != lms.BuiltinPair(lms.Claude) {
		t.Fatalf("saved checkers: %+v %v", cfg, err)
	}
	doc := configDoc(t, "--provider", "codex")
	for key, want := range map[string]string{"inference.provider": saved.Provider, "inference.model": saved.Model, "inference.effort": saved.Effort} {
		if v := configValueOf(t, doc, "codex", key); v["value"] != want || v["source"] != "user" {
			t.Errorf("%s = %v", key, v)
		}
	}
	if doc["checker_cross_vendor"] != true || doc["inference_destination"] != lms.Destination(lms.Claude) {
		t.Fatalf("cross-vendor fields: %v / %v", doc["checker_cross_vendor"], doc["inference_destination"])
	}
	for _, raw := range doc["models"].([]any) {
		if m := raw.(map[string]any); m["provider"] != lms.Claude {
			t.Fatalf("models must be the checker provider's: %v", m)
		}
	}
	var providers []string
	for _, raw := range doc["checker_options"].([]any) {
		o := raw.(map[string]any)
		providers = append(providers, o["provider"].(string))
		if len(o["models"].([]any)) == 0 {
			t.Fatalf("option without models: %v", o)
		}
	}
	if strings.Join(providers, ",") != lms.Claude+","+lms.Codex {
		t.Fatalf("checker_options = %v", providers)
	}
}

// Every provider is listed, an unavailable one with its reason and no models,
// so the app can say why an agent offers none; a saved choice on one keeps its
// models, so the app can show it chosen instead of switching.
func TestCheckerOptionsListEveryProviderAndModelsOnlyWhereUsable(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Codex)
	if _, ok := configDoc(t)["checker_options"]; ok {
		t.Fatal("a plain config get must not probe providers")
	}
	opts := configDoc(t, "--checker-options")["checker_options"].([]any)
	if len(opts) != 2 {
		t.Fatalf("checker_options = %v", opts)
	}
	claude, codex := opts[0].(map[string]any), opts[1].(map[string]any)
	if claude["provider"] != lms.Claude || claude["available"] != false || claude["reason"] == "" || len(claude["models"].([]any)) != 0 {
		t.Fatalf("unavailable option = %v", claude)
	}
	if codex["provider"] != lms.Codex || codex["available"] != true || len(codex["models"].([]any)) == 0 {
		t.Fatalf("available option = %v", codex)
	}
	if err := lms.SaveInference(lms.InferenceConfig{Agents: map[string]lms.Selection{lms.Codex: lms.BuiltinPair(lms.Claude)}}); err != nil {
		t.Fatal(err)
	}
	opts = configDoc(t, "--provider", "codex")["checker_options"].([]any)
	claude = opts[0].(map[string]any)
	if claude["provider"] != lms.Claude || claude["available"] != false || claude["reason"] == "" || len(claude["models"].([]any)) == 0 {
		t.Fatalf("signed-out saved checker = %v", claude)
	}
}

func TestCheckerProviderChangeWithoutModelUsesThatProvidersBuiltinPair(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	mustSet(t, `{"provider":"codex","changes":{"inference.provider":"claude-code"}}`)
	if cfg, _ := lms.LoadInference(); cfg.Checker(lms.Codex) != lms.BuiltinPair(lms.Claude) {
		t.Fatalf("checker = %+v", cfg.Checker(lms.Codex))
	}
	mustSet(t, `{"provider":"codex","changes":{"inference.provider":"same"}}`)
	if cfg, _ := lms.LoadInference(); cfg.Checker(lms.Codex) != lms.BuiltinPair(lms.Codex) {
		t.Fatalf("checker = %+v", cfg.Checker(lms.Codex))
	}
	doc := configDoc(t, "--provider", "codex")
	if v := configValueOf(t, doc, "codex", "inference.provider"); v["value"] != "same" {
		t.Fatalf("inference.provider = %v", v)
	}
	if doc["checker_cross_vendor"] != false {
		t.Fatalf("same-vendor checker reported cross-vendor")
	}
	// "Same" alone clears the choice instead of saving built-ins as a user pick.
	if v := configValueOf(t, doc, "codex", "inference.model"); v["source"] != "default" {
		t.Fatalf("cleared checker still reads as a choice: %v", v)
	}
	if cfg, _ := lms.LoadInference(); len(cfg.Agents) != 0 {
		t.Fatalf("same left an entry: %+v", cfg.Agents)
	}
}

func TestCrossVendorCheckerIsValidatedAgainstItsProvider(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	before, _ := os.ReadFile(inferenceFile(t))
	code, out, _ := configRun(t, `{"provider":"codex","changes":{"inference.provider":"claude-code","inference.model":"gpt-6-luna","inference.effort":"low"}}`, "set", "--json")
	if code != exitUsage || !strings.Contains(out, "does not list the model gpt-6-luna") {
		t.Fatalf("Codex model on a Claude checker = %d %s", code, out)
	}
	if after, _ := os.ReadFile(inferenceFile(t)); string(after) != string(before) {
		t.Fatalf("refused change was written: %s", after)
	}
}

func TestDefaultModelTripleRoundTrip(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	doc := configDoc(t)
	for _, key := range []string{"inference.default.provider", "inference.default.model", "inference.default.effort"} {
		if v := configValueOf(t, doc, "", key); v["source"] != "unset" || v["value"] != nil {
			t.Fatalf("unset %s = %v", key, v)
		}
	}

	mustSet(t, `{"changes":{"inference.default.provider":"codex"}}`)
	doc = configDoc(t)
	codex := lms.BuiltinPair(lms.Codex)
	for key, want := range map[string]string{"inference.default.provider": codex.Provider, "inference.default.model": codex.Model, "inference.default.effort": codex.Effort} {
		if v := configValueOf(t, doc, "", key); v["value"] != want || v["source"] != "user" {
			t.Errorf("%s = %v", key, v)
		}
	}

	// A second, identical save writes nothing it did not write the first time.
	for range 2 {
		mustSet(t, `{"changes":{"inference.default.model":"codex-test-model","inference.default.effort":"medium"}}`)
		b, err := os.ReadFile(inferenceFile(t))
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(b, &keys); err != nil {
			t.Fatal(err)
		}
		if len(keys) != 1 || keys["default"] == nil {
			t.Fatalf("default-only save wrote %s", b)
		}
	}
	if s := lms.ResolveDefault(t.Context()); s != (lms.Selection{Provider: lms.Codex, Model: "codex-test-model", Effort: "medium"}) {
		t.Fatalf("default = %+v", s)
	}
	mustSet(t, `{"changes":{"inference.default.provider":"claude-code"}}`)
	if s := lms.ResolveDefault(t.Context()); s != lms.BuiltinPair(lms.Claude) {
		t.Fatalf("provider change must reset to its built-in pair: %+v", s)
	}
}

func TestLegacyDefaultProviderReadsBackAsTheDefaultModel(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	legacy := `{"default_provider":"codex","agents":{"codex":{"provider":"codex","model":"codex-test-model","effort":"medium"}}}`
	if err := os.MkdirAll(filepath.Dir(inferenceFile(t)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inferenceFile(t), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	doc := configDoc(t, "--provider", "codex")
	codex := lms.BuiltinPair(lms.Codex)
	for key, want := range map[string]string{"inference.default.provider": codex.Provider, "inference.default.model": codex.Model, "inference.default.effort": codex.Effort} {
		if v := configValueOf(t, doc, "", key); v["value"] != want || v["source"] != "user" {
			t.Errorf("%s = %v", key, v)
		}
	}
	for key, want := range map[string]string{"inference.provider": "same", "inference.model": "codex-test-model", "inference.effort": "medium"} {
		if v := configValueOf(t, doc, "codex", key); v["value"] != want {
			t.Errorf("checker %s = %v", key, v)
		}
	}
}

func TestRetiredDefaultProviderKeyIsRejected(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	code, out, _ := configRun(t, `{"changes":{"inference.default_provider":"codex"}}`, "set", "--json")
	if code != exitUsage || !strings.Contains(out, "invalid_change") || !strings.Contains(out, "inference.default.provider") {
		t.Fatalf("retired key = %d %s", code, out)
	}
	if _, err := os.Stat(inferenceFile(t)); err == nil {
		t.Fatal("retired key wrote inference.json")
	}
}

func TestDefaultModelWithoutAProviderIsRejected(t *testing.T) {
	isolateHome(t)
	fakeCheckers(t, lms.Claude, lms.Codex)
	code, out, _ := configRun(t, `{"changes":{"inference.default.model":"gpt-6-luna"}}`, "set", "--json")
	if code != exitUsage || !strings.Contains(out, "inference.default.provider") {
		t.Fatalf("model without provider = %d %s", code, out)
	}
}
