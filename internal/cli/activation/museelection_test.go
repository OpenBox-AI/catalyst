package activation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func museSettings(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// TestResolveMuseElection: Muse has one lane, telemetry, and it is routed only
// when Muse's own settings export to THIS receiver on loopback. Loopback is the
// discriminator: electing a producer that cannot see the call would silence
// nothing and record nothing.
func TestResolveMuseElection(t *testing.T) {
	const addr = "127.0.0.1:8789"
	for _, tc := range []struct {
		name       string
		body       string // "" means no file
		wantLane   Lane
		wantInWhy  string
		wantProblm bool
	}{
		{"routed", `{"telemetry":{"enabled":true,"destination":"external","endpoint":"http://127.0.0.1:8789"}}`, LaneTelemetry, "pointed at this receiver", false},
		{"routed by localhost", `{"telemetry":{"enabled":true,"destination":"external","endpoint":"http://localhost:8789"}}`, LaneTelemetry, "", false},
		{"file absent", "", "", "does not exist", false},
		{"no telemetry block", `{"hooks":{}}`, "", "no telemetry", false},
		{"disabled", `{"telemetry":{"enabled":false,"destination":"external","endpoint":"http://127.0.0.1:8789"}}`, "", "enabled", false},
		{"enabled absent", `{"telemetry":{"destination":"external","endpoint":"http://127.0.0.1:8789"}}`, "", "enabled", false},
		{"meta destination", `{"telemetry":{"enabled":true,"destination":"meta","endpoint":"http://127.0.0.1:8789"}}`, "", "destination", false},
		{"destination absent", `{"telemetry":{"enabled":true,"endpoint":"http://127.0.0.1:8789"}}`, "", "destination", false},
		{"non-loopback endpoint", `{"telemetry":{"enabled":true,"destination":"external","endpoint":"https://otel.corp.example"}}`, "", "loopback", false},
		{"another loopback port", `{"telemetry":{"enabled":true,"destination":"external","endpoint":"http://127.0.0.1:4318"}}`, "", "not this receiver", false},
		{"endpoint absent", `{"telemetry":{"enabled":true,"destination":"external"}}`, "", "loopback", false},
		{"telemetry is not an object", `{"telemetry":true}`, "", "no telemetry", false},
		{"unparseable file", `{"telemetry":`, "", "could not be read", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := ResolveMuseElection(museSettings(t, tc.body), addr, "", "")
			if e.Elected != tc.wantLane {
				t.Errorf("Elected = %q, want %q (reason: %s)", e.Elected, tc.wantLane, e.Reason)
			}
			if (e.SettingsProblem != "") != tc.wantProblm {
				t.Errorf("SettingsProblem = %q, want a problem: %v", e.SettingsProblem, tc.wantProblm)
			}
			if !strings.Contains(e.Reason, tc.wantInWhy) {
				t.Errorf("Reason = %q, want it to contain %q", e.Reason, tc.wantInWhy)
			}
			if tc.wantLane != "" && (len(e.Routed) != 1 || e.Routed[0] != LaneTelemetry) {
				t.Errorf("Routed = %v", e.Routed)
			}
			if tc.wantLane == "" && len(e.Routed) != 0 {
				t.Errorf("Routed = %v for an election that named nobody", e.Routed)
			}
		})
	}
}

func TestResolveMuseElectionPathProblems(t *testing.T) {
	if e := ResolveMuseElection("", "127.0.0.1:8789", "", ""); e.SettingsProblem == "" || e.Elected != "" {
		t.Errorf("empty path: %+v, want a settings problem and no lane", e)
	}
	if e := ResolveMuseElection("relative/settings.json", "127.0.0.1:8789", "", ""); e.SettingsProblem == "" || !strings.Contains(e.SettingsProblem, "not absolute") {
		t.Errorf("relative path: %+v", e)
	}
	if e := ResolveMuseElection(t.TempDir(), "127.0.0.1:8789", "", ""); e.SettingsProblem == "" {
		t.Errorf("a directory where the file should be: %+v", e)
	}
}

// TestResolveMuseElectionWithoutAReceiverAddrChecksLoopbackOnly: a caller that
// does not know the receiver's address (none today beyond tests) still gets the
// loopback discriminator.
func TestResolveMuseElectionWithoutAReceiverAddrChecksLoopbackOnly(t *testing.T) {
	e := ResolveMuseElection(museSettings(t, `{"telemetry":{"enabled":true,"destination":"external","endpoint":"http://127.0.0.1:1"}}`), "", "", "")
	if e.Elected != LaneTelemetry {
		t.Errorf("Elected = %q (%s)", e.Elected, e.Reason)
	}
}

const museRoutedSettings = `{"telemetry":{"enabled":true,"destination":"external","endpoint":"http://127.0.0.1:8789"}}`

// museFixture lays out the files Muse's election reads: Muse's settings.json,
// the activation record and the relay's observed marker.
type museFixture struct {
	settings, record, marker string
}

func newMuseFixture(t *testing.T, settingsBody string) museFixture {
	t.Helper()
	dir := t.TempDir()
	f := museFixture{
		settings: filepath.Join(dir, "settings.json"),
		record:   filepath.Join(dir, "activation.json"),
		marker:   filepath.Join(dir, "muse-spool", "relay-observed", "muse"),
	}
	if settingsBody != "" {
		writeTestFile(t, f.settings, settingsBody)
	}
	return f
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f museFixture) resolve(receiverAddr string) Election {
	return ResolveMuseElection(f.settings, receiverAddr, f.record, f.marker)
}

// TestResolveMuseElectionRelayArm is the matrix of Muse's two lanes and the
// evidence the relay arm needs: the relay is elected only once the committed
// PAC lists Muse and the relay has seen a Muse call under it, and from then
// on telemetry stands by whatever the settings say. Both daemons ask the same
// question, telemetry with its own address and the relay with none, and must
// get the same lane.
func TestResolveMuseElectionRelayArm(t *testing.T) {
	for _, tc := range []struct {
		name     string
		settings string // "" = no file
		record   string // "" = no file
		marker   string // "" = none; "current" = the record's commit time
		want     Lane
		routed   int
		problem  bool
	}{
		{"telemetry only", museRoutedSettings, "", "", LaneTelemetry, 1, false},
		{"PAC lists muse, relay has not seen muse: telemetry stays", museRoutedSettings, committedRecord(`"muse"`), "", LaneTelemetry, 1, false},
		{"PAC lists muse and the relay has seen muse: relay outranks telemetry", museRoutedSettings, committedRecord(`"muse"`), "current", LaneTransport, 2, false},
		{"relay elected with no telemetry routed", "", committedRecord(`"muse"`), "current", LaneTransport, 1, false},
		{"relay elected though the settings cannot be read", `{"telemetry":`, committedRecord(`"muse"`), "current", LaneTransport, 1, false},
		{"PAC without muse", museRoutedSettings, committedRecord(`"claude-code","codex"`), "current", LaneTelemetry, 1, false},
		{"pending record", museRoutedSettings,
			`{"system":{"pending":true,"pac_activated":false,"activated_at":"` + committedAt + `","providers":["muse"]}}`,
			"current", LaneTelemetry, 1, false},
		{"stale marker from an earlier activation", museRoutedSettings, committedRecord(`"muse"`), "2026-01-01T00:00:00Z", LaneTelemetry, 1, false},
		{"unreadable record", museRoutedSettings, "{not json", "current", LaneTelemetry, 1, false},
		{"neither routed", "", committedRecord(`"muse"`), "", "", 0, false},
		{"unreadable settings and no relay evidence", `{"telemetry":`, committedRecord(`"muse"`), "", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMuseFixture(t, tc.settings)
			if tc.record != "" {
				writeTestFile(t, f.record, tc.record)
			}
			switch tc.marker {
			case "":
			case "current":
				writeTestFile(t, f.marker, committedAt+"\n")
			default:
				writeTestFile(t, f.marker, tc.marker+"\n")
			}
			for _, addr := range []string{"127.0.0.1:8789", ""} {
				e := f.resolve(addr)
				if e.Elected != tc.want || len(e.Routed) != tc.routed {
					t.Errorf("addr %q: Elected=%q Routed=%v; want %q with %d routed (%s)", addr, e.Elected, e.Routed, tc.want, tc.routed, e.Reason)
				}
				if (e.SettingsProblem != "") != tc.problem {
					t.Errorf("addr %q: SettingsProblem = %q, want a problem: %v", addr, e.SettingsProblem, tc.problem)
				}
			}
		})
	}
}

// TestResolveMuseElectionWithoutARecordPathStaysTelemetry is the upgrade
// case: a unit written before the record path reached Muse's election
// resolves exactly as it always did.
func TestResolveMuseElectionWithoutARecordPathStaysTelemetry(t *testing.T) {
	f := newMuseFixture(t, museRoutedSettings)
	writeTestFile(t, f.record, committedRecord(`"muse"`))
	writeTestFile(t, f.marker, committedAt+"\n")
	if e := ResolveMuseElection(f.settings, "127.0.0.1:8789", "", f.marker); e.Elected != LaneTelemetry {
		t.Fatalf("Elected = %q, want telemetry", e.Elected)
	}
}

// TestMarkMuseProxyObservedWritesOnlyUnderACommittedRecord pins the evidence
// rules for Muse: nothing while the record is pending, absent, or without
// Muse (a Codex-only PAC is no evidence about Muse); the activation stamp once
// it is committed; and a re-activation makes the old marker stale.
func TestMarkMuseProxyObservedWritesOnlyUnderACommittedRecord(t *testing.T) {
	f := newMuseFixture(t, museRoutedSettings)
	mark := func() bool {
		t.Helper()
		ok, err := MarkMuseProxyObserved(f.record, f.marker)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if mark() {
		t.Error("wrote a marker with no record at all")
	}
	writeTestFile(t, f.record, `{"system":{"pending":true,"providers":["muse"]}}`)
	if mark() {
		t.Error("wrote a marker under a pending record")
	}
	writeTestFile(t, f.record, committedRecord(`"claude-code","codex"`))
	if mark() {
		t.Error("wrote a marker under a record that does not list muse")
	}
	writeTestFile(t, f.record, committedRecord(`"muse"`))
	if !mark() {
		t.Fatal("did not write under a committed record that lists muse")
	}
	if mark() {
		t.Error("rewrote an identical marker")
	}
	if e := f.resolve("127.0.0.1:8789"); e.Elected != LaneTransport {
		t.Fatalf("Elected = %q after the marker, want transport", e.Elected)
	}
	writeTestFile(t, f.record, strings.Replace(committedRecord(`"muse"`), committedAt, "2026-09-30T11:00:00Z", 1))
	if e := f.resolve("127.0.0.1:8789"); e.Elected != LaneTelemetry {
		t.Errorf("Elected = %q after a re-activation, want telemetry until the relay sees Muse again", e.Elected)
	}
}

// TestCodexEvidenceIsNotMuseEvidence: the two providers' markers are separate
// files, and Codex's evidence never routes Muse's relay arm.
func TestCodexEvidenceIsNotMuseEvidence(t *testing.T) {
	f := newMuseFixture(t, museRoutedSettings)
	writeTestFile(t, f.record, committedRecord(`"codex","muse"`))
	codexMarker := filepath.Join(filepath.Dir(f.marker), "codex")
	if ok, err := MarkCodexProxyObserved(f.record, codexMarker); err != nil || !ok {
		t.Fatalf("MarkCodexProxyObserved = %v, %v", ok, err)
	}
	if e := f.resolve("127.0.0.1:8789"); e.Elected != LaneTelemetry {
		t.Errorf("Elected = %q from Codex's evidence alone, want telemetry", e.Elected)
	}
}
