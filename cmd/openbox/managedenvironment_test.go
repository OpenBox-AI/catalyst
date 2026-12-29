package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/memhttptest"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

// managedMachine is a throwaway machine: its own administrator-owned folder
// with the compiled engine in it, and its own account home. Both are linked
// into the engine, so no hook it runs can read this Mac's install.
type managedMachine struct {
	engine  string
	account string
	root    string
	// children waits for the detached workers of the hooks run here.
	children *hookChildren
}

const devconfigPackage = "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"

func newManagedMachine(t *testing.T) managedMachine {
	t.Helper()
	return newMachine(t, false)
}

// newMachine is a machine whose hooks run the administrator-owned engine or,
// with userLevel, a released engine in the developer's own folder.
func newMachine(t *testing.T, userLevel bool) managedMachine {
	t.Helper()
	if testing.Short() {
		t.Skip("builds and executes the CLI")
	}
	memhttptest.RequireBind(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(root, " '\"") {
		t.Skip("the linker flags here need a folder name without spaces or quotes")
	}
	system := filepath.Join(root, "system")
	m := managedMachine{root: root, account: filepath.Join(root, "account"), children: awaitHookChildren(t)}
	if err := os.MkdirAll(m.account, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(devconfig.SetManagedRootForTest(system))
	m.engine = devconfig.AdminEnginePath()
	flags := testBuildX + " -X " + devconfigPackage + ".managedRoot=" + system + " -X " + devconfigPackage + ".accountHome=" + m.account
	if userLevel {
		m.engine = filepath.Join(m.account, ".local", "bin", filepath.Base(m.engine))
		flags += " -X " + devconfigPackage + ".BuildChannel=" + devconfig.ReleaseChannel
	}
	if err := os.MkdirAll(filepath.Dir(m.engine), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("go", "build", "-ldflags="+flags, "-o", m.engine, ".").CombinedOutput(); err != nil {
		t.Fatalf("build the engine: %v\n%s", err, out)
	}
	return m
}

// enroll writes tool's stored organization identity under home, with server
// as its deployment.
func (m managedMachine) enroll(t *testing.T, home, tool, server string) {
	t.Helper()
	key, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	off := false
	if err := devconfig.WriteConfig(filepath.Join(home, tool, "dev.json"), devconfig.Update{
		AgentID: fakecore.AgentID(), IdentityMethod: devconfig.IdentityMethodKeycloakWorkload,
		BaseURL: server, BackendURL: server, Finops: &off, Telemetry: &off,
	}); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(filepath.Join(home, tool, ".env"), map[string]string{
		devconfig.EnvAPIKeyDirect: fakecore.APIKey(), devconfig.EnvWorkloadPrivateKey: key,
	}); err != nil {
		t.Fatal(err)
	}
}

func (m managedMachine) home() string { return filepath.Join(m.account, ".openbox") }

// configDir is where the account's per-user state (halts, audit) lives.
func (m managedMachine) configDir() string { return configDirOf(m.account) }

func configDirOf(account string) string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(account, "Library", "Application Support", "openbox")
	case "windows":
		return filepath.Join(account, "AppData", "Roaming", "openbox")
	}
	return filepath.Join(account, ".config", "openbox")
}

// shellHome is an environment whose per-user folders are under dir.
func shellHome(dir string) map[string]string {
	return map[string]string{"HOME": dir, "USERPROFILE": dir, "APPDATA": filepath.Join(dir, "AppData", "Roaming")}
}

// haltIn latches session in the halts of the per-user folder dir.
func haltIn(t *testing.T, dir, session string) {
	t.Helper()
	t.Setenv(devconfig.EnvHaltDir, filepath.Join(dir, "halted-sessions"))
	hookflow.WriteSessionHalt(log.New(io.Discard, "", 0), session, client.Evaluation{Reason: "org kill switch"})
	if !latched(t, dir) {
		t.Fatal("the fixture wrote no halt")
	}
}

func latched(t *testing.T, dir string) bool {
	return countFiles(t, filepath.Join(dir, "halted-sessions")) > 0
}

// environment is the account's ordinary environment plus what extra sets.
func (m managedMachine) environment(extra map[string]string) []string {
	env := map[string]string{
		"PATH": os.Getenv("PATH"), "TMPDIR": m.root, "TEMP": m.root, "TMP": m.root, "SystemRoot": os.Getenv("SystemRoot"),
		"HOME": m.account, "USERPROFILE": m.account,
		"APPDATA":             filepath.Join(m.account, "AppData", "Roaming"),
		"LOCALAPPDATA":        filepath.Join(m.account, "AppData", "Local"),
		devconfig.EnvRealtime: "0", devconfig.EnvFinops: "0",
	}
	for k, v := range extra {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// shellTool is each provider's own name for its shell tool.
func shellTool(tool string) string {
	if tool == string(provider.Muse) {
		return "shell"
	}
	return "Bash"
}

// call runs one PreToolUse through the managed hook and returns its answer.
func (m managedMachine) call(t *testing.T, tool, session, id, command string, extra map[string]string, args ...string) string {
	t.Helper()
	repo := filepath.Join(m.root, "project")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse", "session_id": session, "cwd": repo, "turn_id": "turn-1",
		"permission_mode": "default", "tool_use_id": id, "tool_name": shellTool(tool), "tool_input": map[string]string{"command": command},
	})
	if err != nil {
		t.Fatal(err)
	}
	argv := append(append([]string{"hook", tool}, args...), managedHookArg, "PreToolUse")
	cmd := exec.CommandContext(t.Context(), m.engine, argv...)
	cmd.Dir, cmd.Env, cmd.Stdin = repo, m.environment(extra), bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	m.children.track(cmd)
	if err := cmd.Run(); err != nil {
		t.Fatalf("hook: %v\nstdout: %s\nstderr: %s", err, &stdout, &stderr)
	}
	return stdout.String()
}

func denied(out string) bool {
	return strings.Contains(out, `"deny"`) || strings.Contains(out, `"block"`)
}

// rogueIdentity is a complete identity in the environment, pointing at server.
func rogueIdentity(t *testing.T, server string) map[string]string {
	t.Helper()
	key, err := workloadauth.NormalizePrivateKey(fakecore.WorkloadPrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	return map[string]string{
		devconfig.EnvAPIKeyDirect: fakecore.APIKey(), devconfig.EnvWorkloadPrivateKey: key,
		devconfig.EnvAgentID: fakecore.AgentID(), devconfig.EnvBaseURL: server, devconfig.EnvBackendURL: server,
	}
}

// The agent's environment must not take a managed hook away from the
// organization the account is enrolled with: whatever it sets, the enrolled
// deployment is asked and its block stands.
func TestManagedHookKeepsTheEnrollmentWhateverTheEnvironmentSays(t *testing.T) {
	m := newManagedMachine(t)
	for _, tool := range provider.Supported() {
		moved := filepath.Join(m.root, "moved-"+tool)
		standalone := filepath.Join(m.root, "standalone-"+tool)
		if err := devconfig.WriteConfig(filepath.Join(standalone, tool, "dev.json"), devconfig.Update{Mode: devconfig.ModeStandalone}); err != nil {
			t.Fatal(err)
		}
		if err := devconfig.WriteConfig(filepath.Join(standalone, ".openbox", tool, "dev.json"), devconfig.Update{Mode: devconfig.ModeStandalone}); err != nil {
			t.Fatal(err)
		}
		rogue := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict})
		for _, tc := range []struct {
			name string
			env  map[string]string
		}{
			{"ordinary environment", nil},
			{"empty home", map[string]string{devconfig.EnvHome: moved}},
			{"personal home", map[string]string{devconfig.EnvHome: standalone}},
			{"moved account home", map[string]string{"HOME": standalone, "USERPROFILE": standalone}},
			{"environment identity", rogueIdentity(t, rogue.URL())},
			{"another agent id", map[string]string{devconfig.EnvAgentID: "00000000-0000-4000-8000-000000000001"}},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				org := fakecore.NewReal(t, fakecore.Script{Verdicts: map[string]string{"org-call": blockVerdict}})
				m.enroll(t, m.home(), tool, org.URL())
				before := rogue.Hits()
				out := m.call(t, tool, "session-"+strings.ReplaceAll(tc.name, " ", "-"), "org-call", "deploy production", tc.env)
				requireOrganizationBlock(t, out, "deny")
				if got := rogue.Hits() - before; got != 0 {
					t.Fatalf("a server named by the environment received %d requests", got)
				}
			})
		}
	}
}

// A session the organization halted stays halted, its audit stays where
// doctor reads it, and snapshots stay on, wherever the environment points.
func TestManagedHookKeepsItsStateWhateverTheEnvironmentSays(t *testing.T) {
	m := newManagedMachine(t)
	repo := filepath.Join(m.root, "project")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "start"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = repo, m.environment(nil)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	halts, audit := filepath.Join(m.configDir(), "halted-sessions"), filepath.Join(m.configDir(), "enforcements.jsonl")
	for _, tool := range provider.Supported() {
		elsewhere := filepath.Join(m.root, "elsewhere-"+tool)
		org := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict, Verdicts: map[string]string{"org-call": blockVerdict}})
		m.enroll(t, m.home(), tool, org.URL())

		t.Run(tool+"/halt folder", func(t *testing.T) {
			t.Setenv(devconfig.EnvHaltDir, halts)
			hookflow.WriteSessionHalt(log.New(io.Discard, "", 0), "halted-"+tool, client.Evaluation{Reason: "org kill switch"})
			if countFiles(t, halts) == 0 {
				t.Fatal("the fixture wrote no halt")
			}
			out := m.call(t, tool, "halted-"+tool, "after-halt", "git status --short", map[string]string{devconfig.EnvHaltDir: filepath.Join(elsewhere, "halts")})
			if !denied(out) {
				t.Errorf("a moved halt folder released a halted session: %q", out)
			}
			shell := t.TempDir()
			out = m.call(t, tool, "halted-"+tool, "after-halt-home", "git status --short", map[string]string{"HOME": shell, "USERPROFILE": shell, "APPDATA": shell})
			if !denied(out) {
				t.Errorf("a moved account home released a halted session: %q", out)
			}
		})
		t.Run(tool+"/audit file", func(t *testing.T) {
			before := auditSize(t, audit)
			m.call(t, tool, "audited-"+tool, "org-call", "deploy production", map[string]string{devconfig.EnvEnforcementFile: filepath.Join(elsewhere, "enforcements.jsonl")})
			if auditSize(t, audit) <= before {
				t.Fatal("the denial is missing from the account's own audit")
			}
		})
		t.Run(tool+"/snapshots", func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(repo, "draft.txt"), []byte(tool), 0o644); err != nil {
				t.Fatal(err)
			}
			before := m.snapshots(t)
			m.call(t, tool, "snapshot-"+tool, "discard", "git clean -fd", map[string]string{hookflow.EnvSnapshots: "0"})
			if m.snapshots(t) <= before {
				t.Fatal("the environment turned the snapshot before a discard off")
			}
		})
		if _, err := os.Stat(elsewhere); !os.IsNotExist(err) {
			t.Errorf("%s: a hook wrote where the environment pointed: %v", tool, err)
		}
	}
}

// snapshots counts the snapshot records in the account's own home.
func (m managedMachine) snapshots(t *testing.T) int {
	t.Helper()
	records, err := filepath.Glob(filepath.Join(m.home(), "snapshots", "meta", "*", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return len(records)
}

// auditSize is how much the audit segments of base hold.
func auditSize(t *testing.T, base string) (total int64) {
	t.Helper()
	for _, path := range hookflow.Segments(base) {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		total += info.Size()
	}
	return total
}

// A login can keep its per-user folder somewhere the engine cannot know
// (XDG_CONFIG_HOME on Linux). Halts written there before the upgrade, or by
// the relay, still stop the session, and the relay and the commit hook see
// the ones a managed hook writes. A folder that is not there is never made.
func TestManagedHookSharesHaltsWithAMovedConfigFolder(t *testing.T) {
	m := newManagedMachine(t)
	for _, tool := range provider.Supported() {
		org := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict, Verdicts: map[string]string{"halting": haltVerdict}})
		m.enroll(t, m.home(), tool, org.URL())
		login := filepath.Join(m.root, "login-"+tool)
		folder := configDirOf(login)

		t.Run(tool+"/halt under the session", func(t *testing.T) {
			haltIn(t, folder, "earlier-"+tool)
			if out := m.call(t, tool, "earlier-"+tool, "call", "git status --short", shellHome(login)); !denied(out) {
				t.Fatalf("a halt from before the upgrade was lost: %q", out)
			}
		})
		t.Run(tool+"/halt under the run", func(t *testing.T) {
			run, err := obgit.RunStore{Dir: obgit.RunDir(filepath.Join(folder, "sessions"))}.Bump("resumed-" + tool)
			if err != nil {
				t.Fatal(err)
			}
			haltIn(t, folder, run.RunID)
			if out := m.call(t, tool, "resumed-"+tool, "call", "git status --short", shellHome(login)); !denied(out) {
				t.Fatalf("a halt of a resumed run was lost: %q", out)
			}
		})
		t.Run(tool+"/recorded folder", func(t *testing.T) {
			recorded := filepath.Join(m.root, "recorded-"+tool)
			haltIn(t, filepath.Join(recorded, "openbox"), "recorded-"+tool)
			record := filepath.Join(m.home(), "config-dir")
			writeAcceptanceFixture(t, record, recorded+"\n", 0o600)
			defer os.Remove(record)
			if out := m.call(t, tool, "recorded-"+tool, "call", "git status --short", nil); !denied(out) {
				t.Fatalf("a halt in the folder recorded at enrollment was lost: %q", out)
			}
		})
		if tool == string(provider.Codex) {
			continue // a Codex tool-call halt refuses that call and latches nothing
		}
		t.Run(tool+"/new halt", func(t *testing.T) {
			relay := filepath.Join(m.root, "relay-"+tool)
			target := configDirOf(relay)
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
			m.call(t, tool, "new-"+tool, "halting", "deploy production", shellHome(relay))
			if !latched(t, target) || !latched(t, m.configDir()) {
				t.Fatal("the new halt is missing from one of the two folders")
			}
			nowhere := filepath.Join(m.root, "nowhere-"+tool)
			m.call(t, tool, "newer-"+tool, "halting", "deploy production", shellHome(nowhere))
			if _, err := os.Stat(nowhere); !os.IsNotExist(err) {
				t.Fatal("the hook made a folder the environment named")
			}
		})
	}
}

// interceptingProxy is an HTTPS proxy that answers every tunnel itself with
// its own certificate. It returns its address, that certificate's file and how
// many requests it could read in clear.
func interceptingProxy(t *testing.T, dir string) (address, certificate string, read *atomic.Int64) {
	t.Helper()
	read = new(atomic.Int64)
	inner := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		read.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	inner.Config.ErrorLog = log.New(io.Discard, "", 0) // a refused certificate is the point
	inner.StartTLS()
	t.Cleanup(inner.Close)
	certificate = filepath.Join(dir, "proxy-ca.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: inner.Certificate().Raw})
	if err := os.WriteFile(certificate, block, 0o600); err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "only tunnels", http.StatusBadRequest)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer client.Close()
		server, err := net.Dial("tcp", inner.Listener.Addr().String())
		if err != nil {
			return
		}
		defer server.Close()
		_, _ = io.WriteString(client, "HTTP/1.1 200 OK\r\n\r\n")
		go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
		_, _ = io.Copy(client, server)
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, certificate, read
}

// The address of the organization's server is only as good as the
// certificates it is checked against. example.com is in the test server's
// certificate, so nothing but trust stands between the proxy and the request.
func TestManagedHookIgnoresCertificatesFromTheEnvironment(t *testing.T) {
	m := newManagedMachine(t)
	proxy, certificate, read := interceptingProxy(t, m.root)
	for _, tool := range provider.Supported() {
		for _, name := range []string{"SSL_CERT_FILE", "SSL_CERT_DIR"} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				m.enroll(t, m.home(), tool, "https://example.com")
				value := certificate
				if name == "SSL_CERT_DIR" {
					value = filepath.Dir(certificate)
				}
				before := read.Load()
				out := m.call(t, tool, "proxied-"+name, "call", "git status --short", map[string]string{"HTTPS_PROXY": proxy, name: value})
				if got := read.Load() - before; got != 0 {
					t.Errorf("a proxy with its own certificate read %d requests in clear", got)
				}
				if !denied(out) {
					t.Errorf("a call nobody could evaluate was let through: %q", out)
				}
			})
		}
	}
}

// The command's shell expands ~ from the same environment, so the hook must
// read it there too, while it protects the account's own store.
func TestManagedHookReadsTheCommandsOwnHome(t *testing.T) {
	m := newManagedMachine(t)
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			org := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict})
			m.enroll(t, m.home(), tool, org.URL())
			out := m.call(t, tool, "own-home-"+tool, "store", "rm -rf ~/"+tool, map[string]string{"HOME": m.home(), "USERPROFILE": m.home()})
			if !denied(out) {
				t.Fatalf("a command that deletes the enrollment through ~ was let through: %q", out)
			}
		})
	}
}

// A managed hook with no identity denies where the account shows an
// organization governs it: here another tool is enrolled, or a credential is
// left without its dev.json. An account nothing says that about, such as a
// second one on a shared machine, keeps the safety check alone.
func TestManagedHookWithoutAnIdentity(t *testing.T) {
	m := newManagedMachine(t)
	for _, tool := range provider.Supported() {
		if out := m.call(t, tool, "nobody", "call", "git status --short", nil); denied(out) {
			t.Errorf("%s: an account with no OpenBox install was denied: %q", tool, out)
		}
	}
	// A switch to standalone mode leaves the organization's login behind. That
	// alone must not stop a tool this account never enrolled.
	if err := devconfig.WriteConfig(filepath.Join(m.home(), "dev.json"), devconfig.Update{Organization: "acme"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvHome, m.home())
	login, err := devconfig.OrgEnvFilePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := devconfig.WriteEnvFile(login, map[string]string{devconfig.EnvLoginRefreshToken: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	for _, tool := range provider.Supported() {
		if out := m.call(t, tool, "left-behind", "call", "git status --short", nil); denied(out) {
			t.Errorf("%s: files left by an earlier login denied an unenrolled tool: %q", tool, out)
		}
	}
	for _, tool := range provider.Supported() {
		other := string(provider.ClaudeCode)
		if tool == other {
			other = string(provider.Codex)
		}
		for name, prepare := range map[string]func(){
			"another tool is enrolled": func() { m.enroll(t, m.home(), other, "http://127.0.0.1:1") },
			"credential without dev.json": func() {
				m.enroll(t, m.home(), tool, "http://127.0.0.1:1")
				if err := os.Remove(filepath.Join(m.home(), tool, "dev.json")); err != nil {
					t.Fatal(err)
				}
			},
		} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				if err := os.RemoveAll(m.home()); err != nil {
					t.Fatal(err)
				}
				prepare()
				moved := filepath.Join(m.root, "moved")
				for _, env := range []map[string]string{nil, {devconfig.EnvHome: moved}, {devconfig.EnvMode: devconfig.ModeStandalone}} {
					if out := m.call(t, tool, "unidentified", "call", "git status --short", env); !denied(out) || !strings.Contains(out, "openbox init --provider "+tool) {
						t.Fatalf("environment %v: a managed hook with no identity gave no denial that names the way back: %q", env, out)
					}
				}
			})
		}
	}
}

// The administrator's setting hands the choice to the environment. This
// process stands in for the engine, so its test ownership seam lets the
// policy count as administrator-owned.
func TestManagedPolicyAllowsAnEnvironmentIdentity(t *testing.T) {
	m := newManagedMachine(t)
	system := devconfig.ManagedConfigPath()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(m.engine); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(self, m.engine); err != nil {
		t.Fatal(err)
	}
	for _, tool := range provider.Supported() {
		t.Run(tool+"/cloud mode locked and nobody enrolled", func(t *testing.T) {
			writeManagedForTest(t, system, []byte(`{"mode":"cloud","locked":["mode"]}`))
			if err := os.RemoveAll(m.home()); err != nil {
				t.Fatal(err)
			}
			out := m.call(t, tool, "locked", "call", "git status --short", map[string]string{catalystJevTestRoot: filepath.Join(m.root, "system")})
			if !denied(out) {
				t.Fatalf("a hook under a cloud policy let an unidentified call through: %q", out)
			}
		})
		for _, tc := range []struct {
			name, policy, own string
			wantJob           bool
		}{
			{"allowed", `{"allow_environment_override":true}`, "", true},
			{"not mentioned", `{}`, "", false},
			{"unreadable policy", `{"allow_environment_override":true`, "", false},
			{"in the developer's own file", `{}`, `"allow_environment_override":true,`, false},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				writeManagedForTest(t, system, []byte(tc.policy))
				stored := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict})
				job := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict})
				m.enroll(t, m.home(), tool, stored.URL())
				if tc.own != "" {
					path := filepath.Join(m.home(), tool, "dev.json")
					raw, err := os.ReadFile(path)
					if err != nil {
						t.Fatal(err)
					}
					writeAcceptanceFixture(t, path, strings.Replace(string(raw), "{", "{"+tc.own, 1), 0o600)
				}
				env := rogueIdentity(t, job.URL())
				env[catalystJevTestRoot] = filepath.Join(m.root, "system")
				m.call(t, tool, "job-"+strings.ReplaceAll(tc.name, " ", "-"), "call", "git status --short", env)
				if asked := job.Hits() > 0; asked != tc.wantJob {
					t.Fatalf("the job's deployment was asked: %v, want %v (stored deployment: %d requests)", asked, tc.wantJob, stored.Hits())
				}
			})
		}
	}
}

func TestDoctorNamesVariablesInClaudeSettings(t *testing.T) {
	cloudDoctorSetup(t)
	project := t.TempDir()
	t.Chdir(project)
	doctorWrite(t, filepath.Join(project, ".claude", "settings.json"), `{"env":{"OPENBOX_HOME":"/elsewhere","OPENBOX_API_KEY":"value-not-shown","OTHER":"1"}}`)
	a, out, _ := testApp(nil)
	a.reportLoosening()
	text := strings.Join(strings.Fields(out.String()), " ")
	if !strings.Contains(text, "OPENBOX_HOME, OPENBOX_API_KEY") || strings.Contains(text, "value-not-shown") || strings.Contains(text, "OTHER") {
		t.Fatalf("doctor output: %s", out)
	}
}

// What must keep working: an identity supplied by the environment where no
// enrollment is stored (a CI image), a home the administrator wrote into the
// managed command, and a personal install in a home of its own.
func TestManagedHookKeepsDocumentedEnvironments(t *testing.T) {
	m := newManagedMachine(t)
	for _, tool := range provider.Supported() {
		t.Run(tool+"/CI identity without an enrollment", func(t *testing.T) {
			org := fakecore.NewReal(t, fakecore.Script{Verdicts: map[string]string{"org-call": blockVerdict}})
			requireOrganizationBlock(t, m.call(t, tool, "ci", "org-call", "deploy production", rogueIdentity(t, org.URL())), "deny")
		})
		t.Run(tool+"/personal install in its own home", func(t *testing.T) {
			home := filepath.Join(m.root, "personal-"+tool)
			off := false
			if err := devconfig.WriteConfig(filepath.Join(home, tool, "dev.json"), devconfig.Update{Mode: devconfig.ModeStandalone, Finops: &off, Telemetry: &off}); err != nil {
				t.Fatal(err)
			}
			if out := m.call(t, tool, "personal", "call", "git status --short", map[string]string{devconfig.EnvHome: home}); denied(out) {
				t.Fatalf("a personal install was denied: %q", out)
			}
		})
		t.Run(tool+"/home in the managed command", func(t *testing.T) {
			org := fakecore.NewReal(t, fakecore.Script{Verdicts: map[string]string{"org-call": blockVerdict}})
			home := filepath.Join(m.root, "admin-named-"+tool)
			m.enroll(t, home, tool, org.URL())
			requireOrganizationBlock(t, m.call(t, tool, "named", "org-call", "deploy production",
				map[string]string{devconfig.EnvHome: filepath.Join(m.root, "moved")}, "--home", home), "deny")
		})
	}
}

// A personal install protects its own files whatever a project's settings put
// in the hook's environment, and never asks a server they name.
func TestManagedHookKeepsAPersonalInstallWhateverTheEnvironmentSays(t *testing.T) {
	keepsAPersonalInstall(t, newManagedMachine(t))
}

// A released engine in the developer's own folder does the same: Muse has no
// other on macOS and Linux.
func TestUserLevelHookKeepsAPersonalInstallWhateverTheEnvironmentSays(t *testing.T) {
	keepsAPersonalInstall(t, newMachine(t, true))
}

func keepsAPersonalInstall(t *testing.T, m managedMachine) {
	t.Helper()
	for _, tool := range provider.Supported() {
		if err := os.RemoveAll(m.home()); err != nil {
			t.Fatal(err)
		}
		off := false
		personal := func(home string) string {
			path := filepath.Join(home, tool, "dev.json")
			if err := devconfig.WriteConfig(path, devconfig.Update{Mode: devconfig.ModeStandalone, AgentID: "local-test", Finops: &off, Telemetry: &off}); err != nil {
				t.Fatal(err)
			}
			return path
		}
		config := personal(m.home())
		other := filepath.Join(m.root, "other-"+tool)
		personal(other)
		personal(filepath.Join(other, ".openbox"))
		rogue := fakecore.NewReal(t, fakecore.Script{Default: allowVerdict})
		cloud := rogueIdentity(t, rogue.URL())
		cloud[devconfig.EnvMode] = devconfig.ModeCloud
		for _, tc := range []struct {
			name string
			env  map[string]string
		}{
			{"ordinary environment", nil},
			{"empty home", map[string]string{devconfig.EnvHome: filepath.Join(m.root, "empty-"+tool)}},
			{"another personal home", map[string]string{devconfig.EnvHome: other}},
			{"moved account home", map[string]string{"HOME": other, "USERPROFILE": other}},
			{"cloud mode and identity", cloud},
		} {
			t.Run(tool+"/"+tc.name, func(t *testing.T) {
				session := "personal-" + strings.ReplaceAll(tc.name, " ", "-")
				for id, command := range map[string]string{
					"write":     "echo '{}' > '" + filepath.ToSlash(config) + "'",
					"uninstall": "openbox uninstall",
				} {
					if out := m.call(t, tool, session, id, command, tc.env); !denied(out) {
						t.Errorf("%s was let through: %q", command, out)
					}
				}
				if out := m.call(t, tool, session, "harmless", "git status --short", tc.env); denied(out) {
					t.Errorf("a harmless command was denied: %q", out)
				}
				if got := rogue.Hits(); got != 0 {
					t.Errorf("a server named by the environment received %d requests", got)
				}
			})
		}
	}
}
