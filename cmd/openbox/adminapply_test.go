//go:build !windows

package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/transport"
)

// fakeMac is the network services and System keychain admin-apply and
// admin-finalize talk to. It refuses sudo: nothing in the app's flow may
// reach the terminal elevation prompt.
type fakeMac struct {
	t       *testing.T
	mu      sync.Mutex
	urls    map[string]string
	enabled map[string]bool
	trusted map[string]bool
	calls   []string
}

func newFakeMac(t *testing.T) *fakeMac {
	return &fakeMac{t: t, urls: map[string]string{}, enabled: map[string]bool{}, trusted: map[string]bool{}}
}

func (m *fakeMac) run(_ context.Context, name string, args ...string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, name+" "+strings.Join(args, " "))
	switch {
	case name == "sudo":
		m.t.Fatalf("sudo invoked: %v", args)
	case name == "networksetup" && args[0] == "-listallnetworkservices":
		return []byte("An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n"), nil
	case name == "networksetup" && args[0] == "-getautoproxyurl":
		url := m.urls[args[1]]
		if url == "" {
			url = "(null)"
		}
		on := "No"
		if m.enabled[args[1]] {
			on = "Yes"
		}
		return []byte("URL: " + url + "\nEnabled: " + on + "\n"), nil
	case name == "networksetup" && args[0] == "-setautoproxyurl":
		m.urls[args[1]] = args[2]
		return nil, nil
	case name == "networksetup" && args[0] == "-setautoproxystate":
		m.enabled[args[1]] = args[2] == "on"
		return nil, nil
	case name == "security" && args[0] == "add-trusted-cert":
		raw, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return nil, err
		}
		sha1, err := activation.SHA1Fingerprint(raw)
		if err != nil {
			return nil, err
		}
		m.trusted[sha1] = true
		return nil, nil
	case name == "security" && args[0] == "trust-settings-export":
		if args[1] != "-d" {
			return nil, os.WriteFile(args[len(args)-1], []byte(`<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict/></dict></plist>`), 0o600)
		}

		raw := `<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict>`
		for sha1, trusted := range m.trusted {
			if trusted {
				raw += `<key>` + sha1 + `</key><dict><key>trustSettings</key><array><dict><key>kSecTrustSettingsPolicy</key><data>KoZIhvdjZAED</data><key>kSecTrustSettingsPolicyName</key><string>sslServer</string></dict></array></dict>`
			}
		}
		raw += `</dict></dict></plist>`
		return nil, os.WriteFile(args[2], []byte(raw), 0o600)
	case name == "security" && args[0] == "find-certificate":
		var b strings.Builder
		for h, ok := range m.trusted {
			if ok {
				b.WriteString("SHA-1 hash: " + h + "\n")
			}
		}
		return []byte(b.String()), nil
	case name == "security" && args[0] == "remove-trusted-cert":
		return nil, nil
	case name == "security" && args[0] == "delete-certificate":
		m.trusted[args[2]] = false
		return nil, nil
	}
	m.t.Fatalf("unhandled call %s %v", name, args)
	return nil, nil
}

// adminHomeFixture is a developer home whose OpenBox home is the default
// ~/.openbox, with a transport CA in it.
func adminHomeFixture(t *testing.T) (home, caPath string, caPEM []byte) {
	t.Helper()
	if runtime.GOOS != "darwin" {
		t.Skip("the administrator step is macOS only")
	}
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(devconfig.EnvHome, filepath.Join(home, ".openbox"))
	if _, err := transport.LoadOrCreateCA(filepath.Join(home, ".openbox")); err != nil {
		t.Fatal(err)
	}
	caPath, _ = transport.CAPaths(filepath.Join(home, ".openbox"))
	raw, err := os.ReadFile(caPath)
	if err != nil {
		t.Fatal(err)
	}
	prevLoad, prevRunner := loadRootAdminPlan, systemPACRunner
	loadRootAdminPlan = func(p string) (activation.AdminPlan, error) { return activation.LoadOwnAdminPlan(p, home) }
	t.Cleanup(func() { loadRootAdminPlan, systemPACRunner = prevLoad, prevRunner })
	return home, caPath, raw
}

type fileState struct {
	mode  fs.FileMode
	size  int64
	mtime int64
	uid   uint32
}

func snapshot(t *testing.T, root string) map[string]fileState {
	t.Helper()
	files := map[string]fileState{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, err := os.Lstat(p)
		if err != nil {
			return nil
		}
		st := fi.Sys().(*syscall.Stat_t)
		files[p] = fileState{fi.Mode(), fi.Size(), fi.ModTime().UnixNano(), st.Uid}
		return nil
	})
	return files
}

func TestAdminApplyAppliesTheFinalizedRoundTrip(t *testing.T) {
	home, caPath, caPEM := adminHomeFixture(t)
	mac := newFakeMac(t)
	const priorPAC = "http://corp.example/proxy.pac"
	mac.urls["Wi-Fi"] = priorPAC
	mac.enabled["Wi-Fi"] = false
	systemPACRunner = mac.run

	// The app's init: pending record, then a plan, no sudo.
	out, err := activation.ActivateSystemPAC(context.Background(), mac.run, activation.Plan{
		HomeDir: home, PACURL: "http://127.0.0.1:8790/proxy.pac", CAPath: caPath, CAPEM: caPEM,
		Providers: []string{"claude-code"}, DeferAdmin: true,
	})
	if err != nil || out.Class != activation.NeedsAdmin {
		t.Fatalf("plan: %+v, %v", out, err)
	}

	// Check again before applying must not consume the plan or its directory.
	check, checked, checkErr := testApp(map[string]string{"HOME": home})
	check.geteuid = func() int { return 501 }
	if code := check.run([]string{"admin-finalize", "--plan", out.AdminPlan, "--json"}); code == exitOK {
		t.Fatal("an unapplied plan was confirmed")
	}
	if res := terminalEvent(t, requireMachineLines(t, checked.String())); res["code"] != "not_confirmed" {
		t.Fatalf("check returned %v; stderr=%s", res, checkErr)
	}
	if _, err := activation.LoadOwnAdminPlan(out.AdminPlan, home); err != nil {
		t.Fatalf("Check again consumed the pending plan: %v", err)
	}

	// Root applies it, writing nothing under the home.
	before := snapshot(t, home)
	a, stdout, errb := testApp(map[string]string{"HOME": home})
	a.geteuid = func() int { return 0 }
	if code := a.run([]string{"admin-apply", "--plan", out.AdminPlan, "--json"}); code != exitOK {
		t.Fatalf("admin-apply exit = %d; stderr=%s", code, errb)
	}
	docs := requireMachineLines(t, stdout.String())
	if res := terminalEvent(t, docs); res["ok"] != true {
		t.Fatalf("terminal = %v", res)
	}
	if len(eventsNamed(docs, "step")) != 2 {
		t.Fatalf("steps = %v", eventsNamed(docs, "step"))
	}
	after := snapshot(t, home)
	for p, st := range after {
		if st.uid == 0 {
			t.Errorf("%s is owned by root", p)
		}
		if before[p] != st {
			t.Errorf("admin-apply changed %s", p)
		}
	}
	if len(after) != len(before) {
		t.Errorf("admin-apply created or removed files under the home")
	}
	if mac.urls["Wi-Fi"] != "http://127.0.0.1:8790/proxy.pac" || !mac.enabled["Wi-Fi"] {
		t.Fatalf("scope not applied: %v", mac.calls)
	}
	if _, err := os.Stat(out.AdminPlan); err != nil {
		t.Fatal("the plan was removed before finalize")
	}

	// The developer finalizes: the record becomes active and the plan goes.
	a, stdout, errb = testApp(map[string]string{"HOME": home})
	a.geteuid = func() int { return 501 }
	if code := a.run([]string{"admin-finalize", "--plan", out.AdminPlan, "--json"}); code != exitOK {
		t.Fatalf("admin-finalize exit = %d; stderr=%s", code, errb)
	}
	if res := terminalEvent(t, requireMachineLines(t, stdout.String())); res["confirmed"] != true {
		t.Fatalf("terminal = %v", res)
	}
	entry, err := activation.LoadSystemEntry(home)
	if err != nil || entry == nil || entry.Pending || !entry.PACActivated {
		t.Fatalf("record = %+v, %v", entry, err)
	}
	if _, err := os.Stat(out.AdminPlan); !os.IsNotExist(err) {
		t.Fatal("the plan survived finalize")
	}

	// The app's uninstall: the record and the CA are kept for the admin step.
	a, _, errb = testApp(map[string]string{"HOME": home})
	a.enterMachineMode()
	if keep := a.deactivateSystemPAC(home); !keep || !a.adminPending {
		t.Fatalf("deactivate: keep=%v pending=%v stderr=%s", keep, a.adminPending, errb)
	}
	a.purgeLaneData(home, true, true)
	if _, err := os.Stat(caPath); err != nil {
		t.Fatal("the CA was deleted before its trust was removed")
	}
	plans, _ := filepath.Glob(filepath.Join(activation.AdminDir(home), "plan-*.json"))
	if len(plans) != 1 {
		t.Fatalf("deactivation plans = %v", plans)
	}

	a, stdout, errb = testApp(map[string]string{"HOME": home})
	a.geteuid = func() int { return 0 }
	if code := a.run([]string{"admin-apply", "--plan", plans[0], "--json"}); code != exitOK {
		t.Fatalf("admin-apply (removal) exit = %d; stderr=%s", code, errb)
	}
	if mac.urls["Wi-Fi"] != priorPAC || mac.enabled["Wi-Fi"] {
		t.Fatalf("the exact prior scope was not restored: url=%q enabled=%v", mac.urls["Wi-Fi"], mac.enabled["Wi-Fi"])
	}
	a, _, errb = testApp(map[string]string{"HOME": home})
	a.geteuid = func() int { return 501 }
	if code := a.run([]string{"admin-finalize", "--plan", plans[0], "--json"}); code != exitOK {
		t.Fatalf("admin-finalize (removal) exit = %d; stderr=%s", code, errb)
	}
	if entry, _ := activation.LoadSystemEntry(home); entry != nil {
		t.Fatalf("record = %+v, want it cleared", entry)
	}
	if _, err := os.Stat(caPath); !os.IsNotExist(err) {
		t.Fatal("the CA outlived the confirmed removal")
	}
	if _, err := os.Stat(activation.AdminDir(home)); !os.IsNotExist(err) {
		t.Fatal("the empty admin directory was left")
	}
}

func TestAdminApplyRefusesWithoutRoot(t *testing.T) {
	a, out, _ := testApp(nil)
	a.geteuid = func() int { return 501 }
	if code := a.run([]string{"admin-apply", "--plan", "/tmp/x.json", "--json"}); code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["code"] != "not_root" {
		t.Fatalf("terminal = %v", res)
	}
}

func TestAdminFinalizeRefusesAsRoot(t *testing.T) {
	a, out, _ := testApp(nil)
	a.geteuid = func() int { return 0 }
	if code := a.run([]string{"admin-finalize", "--plan", "/tmp/x.json", "--json"}); code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["code"] != "is_root" {
		t.Fatalf("terminal = %v", res)
	}
}

func TestAdminVerbsPrintUsage(t *testing.T) {
	for _, verb := range []string{"admin-apply", "admin-finalize"} {
		a, _, errb := testApp(nil)
		if code := a.run([]string{verb, "--help"}); code != exitUsage || !strings.Contains(errb.String(), "usage: openbox "+verb) {
			t.Fatalf("%s --help: exit=%d stderr=%s", verb, code, errb)
		}
	}
}
