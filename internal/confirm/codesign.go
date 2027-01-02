package confirm

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// EngineIdentifier is the signing identifier of the openbox binary a release
// signs. The administrator-owned engine every managed hook runs, and which
// the approval key's Keychain item names, must carry it under OpenBox's team.
const EngineIdentifier = "ai.openbox.cli"

// ErrEngineNotPinned is a build with no signing team linked and no
// administrator's development-engine pin: it has no way to tell OpenBox's
// engine from another program.
var ErrEngineNotPinned = errors.New("this build has no signing team linked, and no administrator has pinned a development engine")

// Codesign runs the system's codesign with args and returns what it wrote to
// standard output and to standard error. A seam so a test can stand in for
// the tool.
type Codesign func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)

// maxCodesignOutput bounds what is read from one codesign run: a signature's
// details and entitlements are a few kilobytes.
const maxCodesignOutput = 1 << 20

// ExecCodesign runs /usr/bin/codesign, by absolute path so a PATH entry
// cannot stand in for it.
func ExecCodesign(ctx context.Context, args ...string) ([]byte, []byte, error) {
	out := &cappedBuffer{max: maxCodesignOutput}
	errb := &cappedBuffer{max: maxCodesignOutput}
	cmd := exec.CommandContext(ctx, codesignPath, args...)
	cmd.Stdout, cmd.Stderr = out, errb
	err := cmd.Run()
	if err == nil && (out.over || errb.over) {
		err = fmt.Errorf("codesign wrote more than %d bytes", maxCodesignOutput)
	}
	return out.Bytes(), errb.Bytes(), err
}

// cappedBuffer keeps the first max bytes written to it and notes whether
// more came.
type cappedBuffer struct {
	bytes.Buffer
	max  int
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	keep := p
	if room := b.max - b.Len(); len(p) > room {
		b.over = true
		keep = p[:max(room, 0)]
	}
	b.Buffer.Write(keep)
	return len(p), nil
}

// teamRequirement is the designated requirement of code OpenBox's team signed
// under identifier.
func teamRequirement(identifier, teamID string) string {
	return `identifier "` + identifier + `" and anchor apple generic and certificate leaf[subject.OU] = "` + teamID + `"`
}

// cdhashRequirement is the requirement of one exact build.
func cdhashRequirement(cdhash string) string { return `cdhash H"` + cdhash + `"` }

// ValidCDHash reports a code directory hash in the form codesign prints it:
// 40 lowercase hex digits.
func ValidCDHash(s string) bool { return cdhashShape.MatchString(s) }

// EngineRequirement is the designated requirement the administrator-owned
// engine must satisfy. A build linked with OpenBox's signing team requires
// that team's signature under EngineIdentifier and never accepts a
// development engine. A build with no team accepts only the exact build an
// administrator pinned (devCDHash, "" when none); without one it fails
// closed.
func EngineRequirement(devCDHash string) (string, error) {
	if TeamIDLinked() {
		return teamRequirement(EngineIdentifier, TeamID), nil
	}
	if ValidCDHash(devCDHash) {
		return cdhashRequirement(devCDHash), nil
	}
	return "", ErrEngineNotPinned
}

// DesktopIdentifier is the bundle identifier of the desktop app.
const DesktopIdentifier = "ai.openbox.desktop"

// developerIDClause requires a Developer ID Application certificate issued by
// Apple's Developer ID authority: the kind a released app carries. A
// development or App Store certificate of the same team does not satisfy it.
const developerIDClause = `certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists`

// DesktopRequirement is the requirement of the desktop app as OpenBox's team
// released it: another program of the same team is not an update of it, and
// neither is a copy signed with one of the team's development certificates.
// A build with no team has none.
func DesktopRequirement() (string, error) {
	if !TeamIDLinked() {
		return "", ErrEngineNotPinned
	}
	return teamRequirement(DesktopIdentifier, TeamID) + " and " + developerIDClause, nil
}

// VerifyRequirement requires path to carry a valid code signature, checked
// strictly, that satisfies requirement.
func VerifyRequirement(ctx context.Context, run Codesign, path, requirement string) error {
	if requirement == "" {
		return errors.New("no code requirement to check")
	}
	_, stderr, err := run(ctx, "--verify", "--strict", "-R="+requirement, path)
	if err != nil {
		return fmt.Errorf("the signature of %s does not satisfy %s: %w%s", path, requirement, err, detail(stderr))
	}
	return nil
}

// runtimeFlag is the code directory's hardened-runtime flag (CS_RUNTIME).
const runtimeFlag = 0x10000

// injectionEntitlements are the entitlements that let another process put
// code into a hardened program: DYLD_* variables, libraries signed by anybody,
// and a debugger attaching.
var injectionEntitlements = []string{
	"com.apple.security.cs.allow-dyld-environment-variables",
	"com.apple.security.cs.disable-library-validation",
	"com.apple.security.get-task-allow",
}

var flagsField = regexp.MustCompile(`(?m)^CodeDirectory .*\bflags=0x([0-9a-fA-F]+)\b`)

// CheckHardenedRuntime requires path's code signature to set the hardened
// runtime and to grant none of injectionEntitlements. Without it,
// DYLD_INSERT_LIBRARIES or a debugger runs code inside the program a Keychain
// item trusts, as that program.
func CheckHardenedRuntime(ctx context.Context, run Codesign, path string) error {
	_, info, err := run(ctx, "-d", "--verbose=2", path)
	if err != nil {
		return fmt.Errorf("reading the code signature of %s: %w%s", path, err, detail(info))
	}
	flags, err := parseCodeDirectoryFlags(info)
	if err != nil {
		return fmt.Errorf("the code signature of %s: %w", path, err)
	}
	if flags&runtimeFlag == 0 {
		return fmt.Errorf("%s is not signed with the hardened runtime (codesign -o runtime)", path)
	}
	ents, stderr, err := run(ctx, "-d", "--entitlements", "-", "--xml", path)
	if err != nil {
		return fmt.Errorf("reading the entitlements of %s: %w%s", path, err, detail(stderr))
	}
	granted, err := parseEntitlements(ents)
	if err != nil {
		return fmt.Errorf("the entitlements of %s: %w", path, err)
	}
	for _, name := range injectionEntitlements {
		if granted[name] {
			return fmt.Errorf("%s is signed with the %s entitlement, which lets another process run code in it", path, name)
		}
	}
	return nil
}

// parseCodeDirectoryFlags reads the flags of the code directory codesign -d
// describes. Every code directory it lists must carry the same flags.
func parseCodeDirectoryFlags(info []byte) (uint64, error) {
	matches := flagsField.FindAllSubmatch(info, -1)
	if len(matches) == 0 {
		return 0, errors.New("codesign reported no code directory flags")
	}
	var flags uint64
	for i, m := range matches {
		v, err := strconv.ParseUint(string(m[1]), 16, 64)
		if err != nil {
			return 0, fmt.Errorf("unreadable code directory flags %q", m[1])
		}
		if i > 0 && v != flags {
			return 0, errors.New("codesign reported code directories with different flags")
		}
		flags = v
	}
	return flags, nil
}

// parseEntitlements reads the entitlements plist codesign prints with
// --xml, returning every top-level key whose value is anything but false.
// No output is no entitlements; anything that is not one plist dictionary
// is refused.
func parseEntitlements(raw []byte) (map[string]bool, error) {
	granted := map[string]bool{}
	if len(bytes.TrimSpace(raw)) == 0 {
		return granted, nil
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = true
	var stack []string
	key, inKey, wantValue := "", false, false
	sawDict := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("unreadable entitlements: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := t.Name.Local
			depth := len(stack)
			switch {
			case depth == 0 && name != "plist":
				return nil, fmt.Errorf("entitlements are a %q, not a plist", name)
			case depth == 1:
				if name != "dict" || sawDict {
					return nil, errors.New("entitlements are not one dictionary")
				}
				sawDict = true
			case depth == 2 && name == "key":
				if wantValue {
					return nil, fmt.Errorf("entitlement %q has no value", key)
				}
				key, inKey = "", true
			case depth == 2:
				if !wantValue {
					return nil, fmt.Errorf("an entitlement value %q has no key", name)
				}
				if name != "false" {
					granted[key] = true
				}
				wantValue = false
			}
			stack = append(stack, name)
		case xml.EndElement:
			if len(stack) == 0 {
				return nil, errors.New("unbalanced entitlements")
			}
			if len(stack) == 3 && inKey {
				inKey, wantValue = false, true
			}
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if inKey {
				key += string(t)
			}
		}
	}
	if len(stack) != 0 || !sawDict || wantValue {
		return nil, errors.New("incomplete entitlements")
	}
	return granted, nil
}

// detail is codesign's own message, trimmed, after a separator, or nothing.
func detail(stderr []byte) string {
	msg := strings.TrimSpace(string(stderr))
	if msg == "" {
		return ""
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return ": " + msg
}
