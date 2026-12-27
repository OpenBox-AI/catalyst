package activation

import (
	"bufio"
	"bytes"
	"reflect"
	"strings"
	"testing"
)

type writeCloseBuffer struct{ bytes.Buffer }

func (*writeCloseBuffer) Close() error { return nil }

func TestSCUtilPrefsCommandUsesTheFixedBinaryAndExistingPrivilegeModes(t *testing.T) {
	name, args := scutilPrefsCommand(false)
	if name != "/usr/bin/sudo" || !reflect.DeepEqual(args, []string{"-n", scutilPath, "--prefs"}) {
		t.Fatalf("cached-sudo command = %s %v", name, args)
	}
	name, args = scutilPrefsCommand(true)
	if name != scutilPath || !reflect.DeepEqual(args, []string{"--prefs"}) {
		t.Fatalf("already-root command = %s %v", name, args)
	}
}

func TestSCUtilPrefsStagesOnlyTheTwoPACKeysBeforeCommit(t *testing.T) {
	const path = "/NetworkServices/SERVICE-1/Proxies"
	response := "<dictionary> {\n  HTTPEnable : 1\n  HTTPProxy : corp.example\n  ProxyAutoConfigEnable : 1\n}\n"
	input := &writeCloseBuffer{}
	session := &execSCUtilPrefsSession{
		stdin:  input,
		stdout: bufio.NewReader(strings.NewReader(response)),
		locked: true,
	}

	if _, err := session.stageProxyURLAbsent(path, true); err != nil {
		t.Fatalf("stageProxyURLAbsent: %v", err)
	}
	want := strings.Join([]string{
		"d.remove " + proxyURLKey,
		"d.remove " + proxyEnableKey,
		"d.add " + proxyEnableKey + " # 1",
		"set " + path,
		"d.init",
		"get " + path,
		"d.show",
		"",
	}, "\n")
	if input.String() != want {
		t.Fatalf("scutil input = %q, want %q", input.String(), want)
	}
	if strings.Contains(input.String(), "commit\n") || strings.Contains(input.String(), "apply\n") {
		t.Fatal("the staged mutation committed before its dictionary read-back was checked")
	}
}

func TestSCUtilPrefsRejectsDiagnosticOutputEvenWhenADictionaryFollows(t *testing.T) {
	const path = "/NetworkServices/SERVICE-1/Proxies"
	response := "  Invalid argument\n<dictionary> {\n  ProxyAutoConfigEnable : 0\n}\n"
	session := &execSCUtilPrefsSession{
		stdin:  &writeCloseBuffer{},
		stdout: bufio.NewReader(strings.NewReader(response)),
		locked: true,
	}

	if _, err := session.stageProxyURLAbsent(path, false); err == nil || !strings.Contains(err.Error(), "Invalid argument") {
		t.Fatalf("stageProxyURLAbsent error = %v, want diagnostic rejection", err)
	}
}

func TestSCUtilPrefsBoundsEachInputLine(t *testing.T) {
	session := &execSCUtilPrefsSession{stdin: &writeCloseBuffer{}}
	if err := session.write(strings.Repeat("x", maxSCUtilInputLine+1) + "\n"); err == nil {
		t.Fatal("accepted an input line longer than scutil's parser bound")
	}
}

func TestParseNetworkServiceDevice(t *testing.T) {
	raw := []byte("An asterisk (*) denotes that a network service is disabled.\n" +
		"(1) Wi-Fi\n(Hardware Port: Wi-Fi, Device: en0)\n" +
		"(2) iPhone USB\n(Hardware Port: iPhone, Device: en8)\n")
	device, found, err := parseNetworkServiceDevice("iPhone USB", raw)
	if err != nil || !found || device != "en8" {
		t.Fatalf("parseNetworkServiceDevice = %q, %v, %v; want en8, true, nil", device, found, err)
	}
}

func TestSCUtilServiceIDAllowsDottedNamesOnlyWithinOnePathComponent(t *testing.T) {
	const prefix = "/Sets/CURRENT/Network/Service"
	for _, id := range []string{"ch.protonvpn.mac", "ABC-123", "", ".", "..", ".vpn", "vpn.", "a..b", "a/b", "../vpn", "vpn get", "vpn;quit", "vpn\nquit"} {
		want := id == "ch.protonvpn.mac" || id == "ABC-123"
		paths, err := parseSCUtilPathList([]byte("path [0] = "+prefix+"/"+id), prefix)
		if (err == nil) != want || (want && !reflect.DeepEqual(paths, []string{prefix + "/" + id})) {
			t.Errorf("list %q = %v, %v", id, paths, err)
		}
		if err := validateProxyPreferencesPath("/NetworkServices/" + id + "/Proxies"); (err == nil) != want {
			t.Errorf("proxy path %q: %v", id, err)
		}
	}
}

// sudo looks a bare name up on the caller's PATH, which the governed agent can
// change, so sudo and the tools it runs are named by their fixed paths.
func TestToolsRunAsRootAreNamedByTheirFixedPaths(t *testing.T) {
	given := []string{"-n", "networksetup", "-setautoproxystate", "Wi-Fi", "on"}
	name, args := systemTools("sudo", given)
	if name != "/usr/bin/sudo" || !reflect.DeepEqual(args, []string{"-n", "/usr/sbin/networksetup", "-setautoproxystate", "Wi-Fi", "on"}) {
		t.Errorf("sudo networksetup = %s %q", name, args)
	}
	if given[1] != "networksetup" {
		t.Error("the caller's arguments were changed")
	}
	if name, args := systemTools("sudo", []string{"-n", "security", "find-certificate"}); name != "/usr/bin/sudo" || args[1] != "/usr/bin/security" {
		t.Errorf("sudo security = %s %q", name, args)
	}
	if name, args := systemTools("security", []string{"find-certificate"}); name != "/usr/bin/security" || args[0] != "find-certificate" {
		t.Errorf("security = %s %q", name, args)
	}
	if name, args := systemTools("sudo", []string{"-n", "true"}); name != "/usr/bin/sudo" || args[1] != "true" {
		t.Errorf("sudo true = %s %q", name, args)
	}
}
