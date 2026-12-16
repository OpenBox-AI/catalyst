package lms

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const museTestAuth = `{"providers":{"meta":{"api_base_url":"https://api.meta.ai/v1","mechanism":"oauth","storage":"keychain","user_email":"fixture-user@example.invalid","user_full_name":"Fixture User"}}}`

const museConfigAbsent = `{"schema_version":1,"sources":[{"plane":"defaults","source_class":"system_file","state":"absent"},{"plane":"policy","source_class":"system_file","state":"absent"}]}`

// museEnv is a developer machine with Muse signed in and a fake `muse` on
// PATH. The fake records every invocation in log. The checker clears the
// environment Muse runs in, so the script bakes absolute paths in.
type museEnv struct {
	home, bin, log, auth string
}

// museFixture installs the fake. exec is the script run for `muse exec`;
// config is what `muse config status --json` prints.
func museFixture(t *testing.T, exec, config string) museEnv {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture")
	}
	root := t.TempDir()
	e := museEnv{home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"), log: filepath.Join(root, "invocations")}
	e.auth = filepath.Join(e.home, ".config", "muse", "auth.json")
	for _, d := range []string{filepath.Dir(e.auth), e.bin} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(e.auth, []byte(museTestAuth), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", e.home)
	t.Setenv("OPENBOX_HOME", filepath.Join(root, "openbox"))
	for _, k := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "META_API_KEY"} {
		t.Setenv(k, "")
	}
	script := "#!/bin/sh\necho \"$*\" >> " + strconv.Quote(e.log) + "\n" +
		"case \"$1 $2\" in\n" +
		"'config status') cat <<'OPENBOX_EOF'\n" + config + "\nOPENBOX_EOF\nexit 0;;\n" +
		"esac\n" + exec + "\n"
	if err := os.WriteFile(filepath.Join(e.bin, "muse"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", e.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return e
}

func (e museEnv) invocations(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(e.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (e museEnv) execs(t *testing.T) int {
	n := 0
	for _, line := range e.invocations(t) {
		if strings.HasPrefix(line, "exec ") {
			n++
		}
	}
	return n
}

func museProfileDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "openbox-inference-test")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// museTestKey is built at run time so no key-shaped literal sits in the source.
var museTestKey = strings.Join([]string{"fixture", "meta", "key"}, "-")

var museCheck = &Operation{Name: OpExtract, Instructions: "Classify this rule.", Input: `Rule: "Only edit api"`, Schema: []byte(`{"type":"object"}`)}

func TestMuseCommandArgv(t *testing.T) {
	e := museFixture(t, "exit 0", museConfigAbsent)
	exe := filepath.Join(e.bin, "muse")
	for _, tc := range []struct {
		name           string
		sel            Selection
		op             *Operation
		effort, schema bool
	}{
		{name: "schema and effort", sel: BuiltinPair(Muse), op: museCheck, effort: true, schema: true},
		{name: "model default effort, no schema", sel: Selection{Provider: Muse, Model: "muse-spark-1.3", Effort: ModelDefault}, op: &Operation{Name: "availability", Instructions: "i", Input: "x"}},
		{name: "empty effort", sel: Selection{Provider: Muse, Model: "muse-spark-1.3"}, op: &Operation{Name: "availability", Instructions: "i", Input: "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := museProfileDir(t)
			cmd, err := cliCommand(t.Context(), tc.sel, tc.op, dir)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{exe, "exec", "--json", "--no-session-log", "--preset", "empty", "--provider", "meta", "--model", tc.sel.Model}
			if tc.effort {
				want = append(want, "--reasoning-effort", tc.sel.Effort)
			}
			want = append(want, "--no-foreign-personal-context", "--disable-reminders", "--disable-web-tools", "--disable-shell", "--disable-write", "--disable-request-user-input", "--approval-mode", "never", "--approval-judge", "off", "--max-model-steps", "1")
			if tc.schema {
				want = append(want, "--output-schema", filepath.Join(dir, "answer.json"))
			}
			want = append(want, "--prompt-file", filepath.Join(dir, "prompt.txt"))
			if !slices.Equal(cmd.Args, want) {
				t.Fatalf("argv\n got %q\nwant %q", cmd.Args, want)
			}
			if cmd.Dir != filepath.Join(dir, "work") || cmd.Stdin != nil {
				t.Fatalf("dir %q stdin %v", cmd.Dir, cmd.Stdin)
			}
			prompt, err := os.ReadFile(filepath.Join(dir, "prompt.txt"))
			if err != nil || string(prompt) != tc.op.Instructions+"\n\n"+tc.op.Input {
				t.Fatalf("prompt %q %v", prompt, err)
			}
			if tc.schema {
				if schema, err := os.ReadFile(filepath.Join(dir, "answer.json")); err != nil || string(schema) != string(tc.op.Schema) {
					t.Fatalf("schema %q %v", schema, err)
				}
			}
		})
	}
}

// The checker's environment is built from nothing: a developer's variables
// never reach Muse unless they are on the allowlist, and HOME is set once.
func TestMuseCommandEnvAllowlist(t *testing.T) {
	e := museFixture(t, "exit 0", museConfigAbsent)
	xdg := filepath.Join(t.TempDir(), "xdg")
	if err := os.MkdirAll(filepath.Join(xdg, "muse"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "muse", "auth.json"), []byte(museTestAuth), 0600); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]string{"LANG": "en_US.UTF-8", "LC_ALL": "C", "SSL_CERT_FILE": "/certs/a.pem", "SSL_CERT_DIR": "/certs", "HTTPS_PROXY": "http://proxy.invalid:1", "NO_PROXY": "localhost", "https_proxy": "http://proxy.invalid:2", "no_proxy": "127.0.0.1", "USER": "dev", "LOGNAME": "dev", "META_API_KEY": museTestKey}
	for k, v := range allowed {
		t.Setenv(k, v)
	}
	hostile := []string{"MUSE_MODEL", "MUSE_AUTH_PATH", "TBH_CREDENTIAL_BACKEND", "CODEX_HOME", "CODEX_API_KEY", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "OPENAI_API_KEY", "CLAUDE_CONFIG_DIR", "SHELL", "USERPROFILE", "GIT_DIR", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "MUSE_PROVIDER"}
	for _, k := range hostile {
		t.Setenv(k, "HOSTILE-"+k)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("XDG_DATA_HOME", "/hostile/data")
	t.Setenv("XDG_CACHE_HOME", "/hostile/cache")
	t.Setenv("XDG_STATE_HOME", "/hostile/state")
	dir := museProfileDir(t)
	cmd, err := cliCommand(t.Context(), BuiltinPair(Muse), museCheck, dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"PATH":                    os.Getenv("PATH"),
		"HOME":                    e.home,
		"XDG_CONFIG_HOME":         filepath.Join(dir, "home"),
		"XDG_DATA_HOME":           filepath.Join(dir, "data"),
		"XDG_CACHE_HOME":          filepath.Join(dir, "cache"),
		"XDG_STATE_HOME":          filepath.Join(dir, "state"),
		"MUSE_PROJECTS_HOME":      filepath.Join(dir, "projects"),
		"TBH_USER_SKILLS_HOME":    filepath.Join(dir, "skills"),
		"MUSE_NO_AUTO_UPDATE":     "1",
		"MUSE_LOGIN":              "0",
		"TMPDIR":                  dir,
		"TEMP":                    dir,
		"TMP":                     dir,
		"OPENBOX_INFERENCE_CHILD": strconv.Itoa(os.Getpid()) + ":" + dir,
	}
	for k, v := range allowed {
		want[k] = v
	}
	got := map[string]string{}
	for _, kv := range cmd.Env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := got[k]; dup {
			t.Fatalf("%s set twice in %q", k, cmd.Env)
		}
		got[k] = v
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected variable %s", k)
		}
	}
	for _, kv := range cmd.Env {
		if strings.Contains(kv, "HOSTILE") || strings.Contains(kv, "/hostile/") {
			t.Errorf("leaked %s", kv)
		}
	}
}

// Before Muse starts, the profile holds the copied sign-in pointer and
// nothing else: no settings (so no hooks), no skills.
func TestMuseProfileHoldsOnlyTheAuthCopy(t *testing.T) {
	e := museFixture(t, "exit 0", museConfigAbsent)
	real := filepath.Join(t.TempDir(), "real-auth.json")
	if err := os.WriteFile(real, []byte(museTestAuth), 0644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(real, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(e.auth); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, e.auth); err != nil {
		t.Fatal(err)
	}
	dir := museProfileDir(t)
	if _, err := cliCommand(t.Context(), BuiltinPair(Muse), museCheck, dir); err != nil {
		t.Fatal(err)
	}
	var files []string
	_ = filepath.WalkDir(filepath.Join(dir, "home"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, rel)
		}
		return nil
	})
	if want := []string{filepath.Join("home", "muse", "auth.json")}; !slices.Equal(files, want) {
		t.Fatalf("profile files %v, want %v", files, want)
	}
	copied := filepath.Join(dir, "home", "muse", "auth.json")
	fi, err := os.Lstat(copied)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 {
		t.Fatalf("auth copy %v %v", fi, err)
	}
	if b, _ := os.ReadFile(copied); string(b) != museTestAuth {
		t.Fatal("auth copy differs from its source")
	}
	if src, err := os.Stat(real); err != nil || !src.ModTime().Equal(old) || src.Mode().Perm() != 0644 {
		t.Fatalf("source changed: %v %v", src, err)
	}
	if b, _ := os.ReadFile(real); string(b) != museTestAuth {
		t.Fatal("source bytes changed")
	}
	for _, sub := range []string{"skills", "data", "cache", "state", "projects", "work"} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil || len(entries) != 0 {
			t.Fatalf("%s: %v %v", sub, entries, err)
		}
	}
}

// XDG_CONFIG_HOME wins over the home directory, as it does for Muse itself.
func TestMuseAuthFollowsXDGFirst(t *testing.T) {
	museFixture(t, "exit 0", museConfigAbsent)
	xdg := filepath.Join(t.TempDir(), "xdg")
	const xdgAuth = `{"providers":{"meta":{"storage":"keychain","api_base_url":"https://xdg.example.invalid/v1"}}}`
	if err := os.MkdirAll(filepath.Join(xdg, "muse"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "muse", "auth.json"), []byte(xdgAuth), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := museProfileDir(t)
	if _, err := cliCommand(t.Context(), BuiltinPair(Muse), museCheck, dir); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "home", "muse", "auth.json")); string(b) != xdgAuth {
		t.Fatalf("copied %q", b)
	}
	if got := Destination(Muse); got != "https://xdg.example.invalid" {
		t.Fatalf("destination %q", got)
	}
}

func museRun(t *testing.T) (modelReply, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return executeCLI(ctx, BuiltinPair(Muse), museCheck, func(int) error { return nil })
}

// The temp profile, with its auth copy, is gone after a check either way.
func TestMuseProfileRemovedAfterCheck(t *testing.T) {
	reply, err := filepath.Abs("testdata/muse-exec-reply.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, tail string }{
		{"success", "cat " + strconv.Quote(reply)},
		{"failure", "echo 'run ended with Failed: provider could not complete' >&2; exit 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "profile")
			e := museFixture(t, "echo \"$XDG_CONFIG_HOME\" > "+strconv.Quote(seen)+"\n"+
				"[ -f \"$XDG_CONFIG_HOME/muse/auth.json\" ] || exit 7\n"+tc.tail, museConfigAbsent)
			r, err := museRun(t)
			if tc.name == "success" {
				if err != nil || string(r.Answer) != museFixtureAnswer || r.Served != "muse-spark-1.3" {
					t.Fatalf("reply %+v %v", r, err)
				}
			} else if err == nil {
				t.Fatal("failed run reported success")
			}
			raw, _ := os.ReadFile(seen)
			profile := strings.TrimSpace(string(raw))
			if profile == "" || e.execs(t) != 1 {
				t.Fatalf("muse exec did not run: %v", e.invocations(t))
			}
			if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("profile %s survives: %v", profile, err)
			}
		})
	}
}

// A failed run is reported from Muse's own failure reason, never from the
// stream around it, which carries the prompt.
func TestMuseFailedRunReason(t *testing.T) {
	recs := museFailed(t, museLines(t, "muse-exec-reply.jsonl"), "model `muse-x` does not exist or you lack access [request_id=00000000-0000-7000-8000-000000000429]")
	musePayload(recs[museIndex(recs, "turn.input.user")])["prompt"] = "rate limit 429 quota"
	stream := filepath.Join(t.TempDir(), "failed.jsonl")
	if err := os.WriteFile(stream, museStream(t, recs), 0600); err != nil {
		t.Fatal(err)
	}
	museFixture(t, "cat "+strconv.Quote(stream)+"\necho 'muse: workspace root: /tmp/openbox-inference-429' >&2\nexit 1", museConfigAbsent)
	_, err := museRun(t)
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != CodeModelNotReady || !strings.Contains(failure.Message, "model is unavailable") {
		t.Fatalf("got %v", err)
	}
	museFixture(t, "echo 'muse: workspace root: /tmp/openbox-inference-1429'>&2\necho 'missing meta credentials: run `muse login` or set META_API_KEY' >&2\nexit 1", museConfigAbsent)
	if _, err = museRun(t); !errors.As(err, &failure) || failure.Code != CodeModelNotReady || !strings.Contains(failure.Message, "sign in") {
		t.Fatalf("got %v", err)
	}
}

// A check OpenBox cannot isolate is refused before anything is executed.
func TestMuseRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, config, reason string
		setup                func(t *testing.T, e museEnv)
		probes               bool
	}{
		{name: "not signed in", config: museConfigAbsent, reason: "muse login", setup: func(t *testing.T, e museEnv) { _ = os.Remove(e.auth) }},
		{name: "credential outside the keychain", config: museConfigAbsent, reason: "muse login", setup: func(t *testing.T, e museEnv) {
			_ = os.WriteFile(e.auth, []byte(`{"providers":{"meta":{"storage":"file"}}}`), 0600)
		}},
		{name: "unreadable sign-in", config: museConfigAbsent, reason: "Muse sign-in", setup: func(t *testing.T, e museEnv) {
			_ = os.WriteFile(e.auth, []byte(`{"providers":`), 0600)
		}},
		{name: "another provider in settings", config: museConfigAbsent, reason: "local provider", setup: func(t *testing.T, e museEnv) {
			_ = os.WriteFile(filepath.Join(filepath.Dir(e.auth), "settings.json"), []byte(`{"schema_version":1,"provider":"local"}`), 0600)
		}},
		{name: "another provider in XDG settings", config: museConfigAbsent, reason: "echo provider", setup: func(t *testing.T, e museEnv) {
			xdg := filepath.Join(t.TempDir(), "xdg")
			_ = os.MkdirAll(filepath.Join(xdg, "muse"), 0700)
			_ = os.WriteFile(filepath.Join(xdg, "muse", "settings.json"), []byte(`{"provider":"echo"}`), 0600)
			t.Setenv("XDG_CONFIG_HOME", xdg)
		}},
		{name: "unreadable settings", config: museConfigAbsent, reason: "Muse settings", setup: func(t *testing.T, e museEnv) {
			_ = os.WriteFile(filepath.Join(filepath.Dir(e.auth), "settings.json"), []byte(`{"provider"`), 0600)
		}},
		{name: "managed policy present", probes: true, reason: "managed Muse configuration", config: strings.Replace(museConfigAbsent, `"policy","source_class":"system_file","state":"absent"`, `"policy","source_class":"system_file","state":"valid"`, 1)},
		{name: "managed source unreadable", probes: true, reason: "managed Muse configuration", config: "enterprise_status_source_rejected: code=acquisition_failed source_class=system_file plane=defaults state=unreadable"},
		{name: "no managed sources reported", probes: true, reason: "managed Muse configuration", config: `{"schema_version":1,"sources":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := museFixture(t, "echo ran", tc.config)
			if tc.setup != nil {
				tc.setup(t, e)
			}
			_, err := museRun(t)
			var failure *Error
			if !errors.As(err, &failure) || failure.Code != CodeModelNotReady || !strings.Contains(failure.Message, tc.reason) {
				t.Fatalf("want %s with %q, got %v", CodeModelNotReady, tc.reason, err)
			}
			calls := e.invocations(t)
			if e.execs(t) != 0 || !tc.probes && len(calls) != 0 {
				t.Fatalf("executed muse: %v", calls)
			}
		})
	}
}

// META_API_KEY alone is a sign-in: no auth file is needed or copied.
func TestMuseAPIKeyWithoutAuthFile(t *testing.T) {
	e := museFixture(t, "exit 0", museConfigAbsent)
	if err := os.Remove(e.auth); err != nil {
		t.Fatal(err)
	}
	t.Setenv("META_API_KEY", museTestKey)
	dir := museProfileDir(t)
	cmd, err := cliCommand(t.Context(), BuiltinPair(Muse), museCheck, dir)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(cmd.Env, "META_API_KEY="+museTestKey) {
		t.Fatal("META_API_KEY not passed")
	}
	if _, err := os.Stat(filepath.Join(dir, "home", "muse", "auth.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("auth copied without a source: %v", err)
	}
	if st := providerStatus(t.Context(), BuiltinPair(Muse)); st.State != StateAvailable {
		t.Fatalf("status %+v", st)
	}
}

// Readiness and the model list never run the muse binary.
func TestMuseStatusAndCatalogNeverExecute(t *testing.T) {
	e := museFixture(t, "echo ran", museConfigAbsent)
	if st := providerStatus(t.Context(), BuiltinPair(Muse)); st.State != StateAvailable || !st.Configured {
		t.Fatalf("signed in: %+v", st)
	}
	_ = os.Remove(e.auth)
	if st := providerStatus(t.Context(), BuiltinPair(Muse)); st.State != CodeModelNotReady || st.Reason != "run muse login" {
		t.Fatalf("signed out: %+v", st)
	}
	_ = os.WriteFile(e.auth, []byte(museTestAuth), 0600)
	_ = os.WriteFile(filepath.Join(filepath.Dir(e.auth), "settings.json"), []byte(`{"provider":"local"}`), 0600)
	if st := providerStatus(t.Context(), BuiltinPair(Muse)); st.State != CodeModelNotReady || !strings.Contains(st.Reason, "local provider") {
		t.Fatalf("other provider: %+v", st)
	}
	_ = Catalog(t.Context(), Muse, InferenceConfig{})
	if calls := e.invocations(t); len(calls) != 0 {
		t.Fatalf("executed muse: %v", calls)
	}
	t.Setenv("PATH", t.TempDir())
	if st := providerStatus(t.Context(), BuiltinPair(Muse)); !st.NotInstalled || st.State != CodeModelNotReady || !strings.Contains(st.Reason, "install muse") {
		t.Fatalf("not installed: %+v", st)
	}
}

func TestProviderStatusesListEveryCheckerProvider(t *testing.T) {
	fixtureProviders(t)
	rows := ProviderStatuses(t.Context(), InferenceConfig{})
	var got []string
	for _, r := range rows {
		got = append(got, r.Selection.Provider)
	}
	if !slices.Equal(got, CheckerProviders()) || len(rows) != 3 {
		t.Fatalf("rows %v", got)
	}
	if !IsCheckerProvider(Muse) {
		t.Fatal("Muse is not a checker provider")
	}
}

const museCatalogFixture = `{"schema_version":3,"rows":[
{"model_id":"muse-wonder-1.0","visibility":"visible","is_default":true,"reasoning_effort_variants":[{"tier":"minimal"},{"tier":"low"},{"tier":"high"}]},
{"model_id":"muse-internal-0.1","visibility":"hidden","reasoning_effort_variants":[{"tier":"low"}]},
{"model_id":"muse-spark-1.2","visibility":"visible","reasoning_effort_variants":[{"tier":"low"},{"tier":"xhigh"}]}]}`

func museModels(opts []ModelOption) []string {
	var out []string
	for _, m := range opts {
		out = append(out, m.Model)
	}
	return out
}

func TestMuseCatalogFromCache(t *testing.T) {
	e := museFixture(t, "echo ran", museConfigAbsent)
	cacheDir := filepath.Join(e.home, ".local", "share", "muse", "model-catalog")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(dir, name, body string) {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(cacheDir, "6d657461__p746268.json", museCatalogFixture)
	write(cacheDir, "6c6f63616c__p746268.json", `{"schema_version":3,"rows":[{"model_id":"local-only","visibility":"visible"}]}`)
	got := Catalog(t.Context(), Muse, InferenceConfig{})
	want := []ModelOption{
		{Model: "muse-wonder-1.0", Efforts: []string{ModelDefault, "minimal", "low", "high"}},
		{Model: "muse-spark-1.2", Efforts: []string{ModelDefault, "low", "xhigh"}},
	}
	if len(got) != len(want) {
		t.Fatalf("catalog %+v", got)
	}
	for i := range want {
		if got[i].Model != want[i].Model || !slices.Equal(got[i].Efforts, want[i].Efforts) {
			t.Fatalf("catalog %+v, want %+v", got, want)
		}
	}
	// XDG_DATA_HOME relocates the cache, as it does for Muse. With no cache
	// there, the list falls back to the built-in and saved pairs.
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	saved := Selection{Provider: Muse, Model: "muse-spark-1.3", Effort: "medium"}
	if got := museModels(Catalog(t.Context(), Muse, InferenceConfig{Agents: map[string]Selection{Muse: saved}})); !slices.Equal(got, []string{BuiltinPair(Muse).Model, saved.Model}) {
		t.Fatalf("fallback %v", got)
	}
	xdgCache := filepath.Join(data, "muse", "model-catalog")
	for name, body := range map[string]string{
		"corrupt":         `{"schema_version":3,"rows":[`,
		"another version": strings.Replace(museCatalogFixture, `"schema_version":3`, `"schema_version":4`, 1),
	} {
		write(xdgCache, "6d657461__p746268.json", body)
		if got := museModels(Catalog(t.Context(), Muse, InferenceConfig{})); !slices.Equal(got, []string{BuiltinPair(Muse).Model}) {
			t.Fatalf("%s cache: %v", name, got)
		}
	}
	// Two meta profiles are ambiguous: neither is trusted.
	write(xdgCache, "6d657461__p746268.json", museCatalogFixture)
	write(xdgCache, "6d657461__p6f74686572.json", museCatalogFixture)
	if got := museModels(Catalog(t.Context(), Muse, InferenceConfig{})); !slices.Equal(got, []string{BuiltinPair(Muse).Model}) {
		t.Fatalf("ambiguous cache used: %v", got)
	}
	if calls := e.invocations(t); len(calls) != 0 {
		t.Fatalf("executed muse: %v", calls)
	}
}

func TestMuseDestination(t *testing.T) {
	e := museFixture(t, "exit 0", museConfigAbsent)
	if got := Destination(Muse); got != "https://api.meta.ai" {
		t.Fatalf("destination %q", got)
	}
	_ = os.WriteFile(e.auth, []byte(`{"providers":{"meta":{"storage":"keychain","user_email":"fixture-user@example.invalid"}}}`), 0600)
	if got := Destination(Muse); got != "Muse Code (Meta)" {
		t.Fatalf("destination %q", got)
	}
	// A configured gateway is reported by origin only: no user info, path or query.
	gateway := url.URL{Scheme: "https", User: url.UserPassword("fixture", "fixture"), Host: "gw.example.invalid:8443", Path: "/v1", RawQuery: "k=1"}
	_ = os.WriteFile(e.auth, []byte(`{"providers":{"meta":{"storage":"keychain","api_base_url":"`+gateway.String()+`"}}}`), 0600)
	if got := Destination(Muse); got != "https://gw.example.invalid:8443" {
		t.Fatalf("destination %q", got)
	}
}
