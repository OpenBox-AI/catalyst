package confirm

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeCodesign stands in for /usr/bin/codesign: it reports flags for -d, the
// entitlements plist for --entitlements, and accepts --verify when verify
// is nil or returns nil. It records every argument list.
type fakeCodesign struct {
	flags        string
	entitlements string
	verify       func(args []string) error
	calls        [][]string
}

func (f *fakeCodesign) run(_ context.Context, args ...string) ([]byte, []byte, error) {
	f.calls = append(f.calls, args)
	switch {
	case args[0] == "--verify":
		if f.verify != nil {
			if err := f.verify(args); err != nil {
				return nil, []byte("test-requirement: code failed to satisfy specified code requirement(s)"), err
			}
		}
		return nil, nil, nil
	case len(args) > 1 && args[1] == "--entitlements":
		return []byte(f.entitlements), []byte("Executable=/x\n"), nil
	default:
		return nil, []byte("Executable=/x\nIdentifier=ai.openbox.cli\nCodeDirectory v=20500 size=3756 flags=" +
			f.flags + " hashes=111+2 location=embedded\n"), nil
	}
}

func plist(body string) string {
	return `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" ` +
		`"https://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict>` + body + `</dict></plist>`
}

func withTeam(t *testing.T, team string) {
	t.Helper()
	prev := TeamID
	TeamID = team
	t.Cleanup(func() { TeamID = prev })
}

// A build with OpenBox's team requires the team's signature under the
// engine's identifier and ignores a development pin; a build with none
// accepts only the pinned build, and without a pin fails closed.
func TestEngineRequirement(t *testing.T) {
	dev := strings.Repeat("ab", 20)
	withTeam(t, "ABCDE12345")
	req, err := EngineRequirement(dev)
	want := `identifier "ai.openbox.cli" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"`
	if err != nil || req != want {
		t.Fatalf("team build: %q, %v", req, err)
	}
	withTeam(t, "")
	if req, err := EngineRequirement(dev); err != nil || req != `cdhash H"`+dev+`"` {
		t.Fatalf("pinned development build: %q, %v", req, err)
	}
	for _, bad := range []string{"", "ABAB", strings.Repeat("g", 40), strings.Repeat("AB", 20), dev + "\n"} {
		if _, err := EngineRequirement(bad); !errors.Is(err, ErrEngineNotPinned) {
			t.Errorf("pin %q: %v, want ErrEngineNotPinned", bad, err)
		}
	}
}

// The requirement is checked strictly on the path given, and a failing check
// says why.
func TestVerifyRequirement(t *testing.T) {
	cs := &fakeCodesign{}
	if err := VerifyRequirement(context.Background(), cs.run, "/a/openbox", `cdhash H"00"`); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cs.calls[0], " "); got != `--verify --strict -R=cdhash H"00" /a/openbox` {
		t.Fatalf("codesign %s", got)
	}
	cs.verify = func([]string) error { return errors.New("exit status 3") }
	err := VerifyRequirement(context.Background(), cs.run, "/a/openbox", `cdhash H"00"`)
	if err == nil || !strings.Contains(err.Error(), "failed to satisfy") {
		t.Fatalf("a failing requirement: %v", err)
	}
	if err := VerifyRequirement(context.Background(), cs.run, "/a/openbox", ""); err == nil {
		t.Fatal("an empty requirement passed")
	}
}

// Only a hardened-runtime signature with none of the three entitlements
// that let another process run code in the program passes.
func TestCheckHardenedRuntime(t *testing.T) {
	cases := []struct {
		name, flags, ents string
		ok                bool
	}{
		{"hardened, no entitlements", "0x10000(runtime)", "", true},
		{"ad hoc and hardened", "0x10002(adhoc,runtime)", "", true},
		{"hardened, harmless entitlement", "0x10000(runtime)",
			plist(`<key>com.apple.security.network.client</key><true/>`), true},
		{"hardened, get-task-allow false", "0x10000(runtime)",
			plist(`<key>com.apple.security.get-task-allow</key><false/>`), true},
		{"a forbidden key only inside another value", "0x10000(runtime)",
			plist(`<key>x</key><dict><key>com.apple.security.get-task-allow</key><true/></dict>`), true},
		{"linker-signed, no runtime", "0x20002(adhoc,linker-signed)", "", false},
		{"no flags", "0x0(none)", "", false},
		{"dyld variables", "0x10000(runtime)",
			plist(`<key>com.apple.security.cs.allow-dyld-environment-variables</key><true/>`), false},
		{"library validation off", "0x10000(runtime)",
			plist(`<key>com.apple.security.cs.disable-library-validation</key><true/>`), false},
		{"debuggable", "0x10000(runtime)",
			plist(`<key>a</key><string>b</string><key>com.apple.security.get-task-allow</key><true/>`), false},
		{"a forbidden key with a non-boolean value", "0x10000(runtime)",
			plist(`<key>com.apple.security.get-task-allow</key><string>yes</string>`), false},
		{"unreadable entitlements", "0x10000(runtime)", "<plist><dict><key>x</key>", false},
		{"entitlements that are no dictionary", "0x10000(runtime)", "<plist><array/></plist>", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := &fakeCodesign{flags: tc.flags, entitlements: tc.ents}
			err := CheckHardenedRuntime(context.Background(), cs.run, "/a/openbox")
			if (err == nil) != tc.ok {
				t.Fatalf("CheckHardenedRuntime = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

// What codesign printed is the only source: no code directory line, or two
// that disagree, is refused; a failing codesign is reported.
func TestCodeDirectoryFlagsAreReadStrictly(t *testing.T) {
	if _, err := parseCodeDirectoryFlags([]byte("Executable=/x\nSignature=adhoc\n")); err == nil {
		t.Fatal("no code directory line was read as flags")
	}
	two := "CodeDirectory v=1 size=1 flags=0x10000(runtime) hashes=1\nCodeDirectory v=1 size=1 flags=0x0(none) hashes=1\n"
	if _, err := parseCodeDirectoryFlags([]byte(two)); err == nil {
		t.Fatal("two code directories with different flags were accepted")
	}
	if f, err := parseCodeDirectoryFlags([]byte("CodeDirectory v=20500 size=3 flags=0x10002(adhoc,runtime) hashes=1+2\n")); err != nil || f != 0x10002 {
		t.Fatalf("flags = %#x, %v", f, err)
	}
	failing := func(context.Context, ...string) ([]byte, []byte, error) {
		return nil, []byte("code object is not signed at all"), errors.New("exit status 1")
	}
	if err := CheckHardenedRuntime(context.Background(), failing, "/a/openbox"); err == nil ||
		!strings.Contains(err.Error(), "not signed at all") {
		t.Fatalf("an unsigned binary: %v", err)
	}
}

// codesign's output is bounded: more than the cap is an error, not a
// partial read that might drop an entitlement.
func TestCappedBufferNotesOverflow(t *testing.T) {
	b := &cappedBuffer{max: 4}
	if n, err := b.Write([]byte("abcdef")); n != 6 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if b.String() != "abcd" || !b.over {
		t.Fatalf("kept %q, over=%v", b.String(), b.over)
	}
}

func TestVaultRequirementPinsTeamOrHash(t *testing.T) {
	if req, ok := vaultRequirement("ABCDE12345", ""); !ok || !strings.Contains(req, `identifier "ai.openbox.vault"`) || !strings.Contains(req, "ABCDE12345") {
		t.Fatalf("team: %q %v", req, ok)
	}
	if req, ok := vaultRequirement("", "0123456789abcdef0123456789abcdef01234567"); !ok || req != `cdhash H"0123456789abcdef0123456789abcdef01234567"` {
		t.Fatalf("hash: %q %v", req, ok)
	}
	if _, ok := vaultRequirement("", ""); ok {
		t.Fatal("an unpinned build claimed a vault helper identity")
	}
}

// The update service accepts the released desktop app only: the app's own
// identifier, the team, and a Developer ID certificate.
func TestDesktopRequirement(t *testing.T) {
	withTeam(t, "ABCDE12345")
	req, err := DesktopRequirement()
	want := `identifier "ai.openbox.desktop" and anchor apple generic and certificate leaf[subject.OU] = "ABCDE12345"` +
		` and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists`
	if err != nil || req != want {
		t.Fatalf("team build: %q, %v", req, err)
	}
	withTeam(t, "")
	if _, err := DesktopRequirement(); !errors.Is(err, ErrEngineNotPinned) {
		t.Errorf("a build with no team: %v, want ErrEngineNotPinned", err)
	}
}
