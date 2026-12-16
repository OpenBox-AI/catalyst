// Package blocklist loads the measured block list that ships inside each
// release: the ATR rules promoted to run synchronously, under Enforce, in
// the hook. The list is verified offline against an Ed25519 signature; it is
// never fetched.
//
// The signed bytes are the file's bytes, which must be the list's canonical
// JSON encoding (compact, fields in the order of document, rules as an
// array), so one list has exactly one signed form.
//
// The built-in check catalogue (internal/safety/builtin/catalogue/checks.json)
// is signed by the same release key, over its exact bytes. Both signatures
// are a build-integrity check: they catch a binary assembled from assets the
// release did not sign. They do not stop someone who controls this machine.
package blocklist

import (
	"bytes"
	"crypto/ed25519"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
)

// FileName is the block list asset; its signature is FileName + ".sig",
// base64 of the 64-byte Ed25519 signature.
const FileName = "blocklist.json"

// CatalogueFileName is the built-in check catalogue; its signature is
// CatalogueFileName + ".sig" under release/, in the same format.
const CatalogueFileName = "checks.json"

// EnvReleaseBuild is set by the release pipeline when it runs this package's
// tests, so a release build fails if it still embeds the development key.
const EnvReleaseBuild = "OPENBOX_RELEASE_BUILD"

// Version is the block list format version.
const Version = 1

// List is a verified block list.
type List struct {
	CorpusVersion string
	Rules         []string
	SignedAt      time.Time
}

// document is the canonical encoding; field order is the signed order.
type document struct {
	Version       int       `json:"version"`
	CorpusVersion string    `json:"corpus_version"`
	SignedAt      time.Time `json:"signed_at"`
	Rules         []string  `json:"rules"`
}

var ruleIDRe = regexp.MustCompile(`^ATR-[0-9]{4}-[0-9]{5}$`)

// The committed files. The list is the one every build ships. The two
// signatures are the development ones, made with a throwaway key whose
// private half was discarded (go run ./tools/blocklist-sign dev).
var (
	//go:embed release/blocklist.json
	releaseList []byte
	//go:embed release/blocklist.json.sig
	developmentListSig []byte
	//go:embed release/checks.json.sig
	developmentCatalogueSig []byte
)

// The release build links these with -X, from the release workflow's
// sign-release-assets job, the only place the release private key is used:
// the public key (hex, 32 bytes) and the signatures over release/blocklist.json
// and the embedded catalogue (base64). They are public values. All three are
// empty in a development build; linking is all-or-nothing, so a binary with
// only some of them verifies nothing.
var (
	releasePublicKey    string
	releaseListSig      string
	releaseCatalogueSig string
)

// developmentPublicKey is the throwaway key the development assets are
// signed with. A release build that still uses it is not a release.
const developmentPublicKey = "5997ef095050d3ec325832d499cb79ffcb5a1a175e7959333cb6fb01707241b8"

// DevelopmentPublicKey is the development key (hex), which the signing tool
// refuses to sign a release with.
func DevelopmentPublicKey() string { return developmentPublicKey }

// Development reports whether this binary is a development build: no release
// key or signature was linked into it.
func Development() bool {
	return releasePublicKey == "" && releaseListSig == "" && releaseCatalogueSig == ""
}

// ReleaseKeyStatus reports whether this binary is a development build. A
// release-version binary for which it is true is not a release: doctor fails
// it, and the release pipeline's test refuses it.
func ReleaseKeyStatus() (dev bool) { return Development() }

// ReleaseKeyError is the refusal of a release build that is still a
// development build: nil for a development build, or for a release build
// with the release key and signatures linked.
func ReleaseKeyError(releaseBuild, dev bool) error {
	if releaseBuild && dev {
		return fmt.Errorf("this release build carries only the development key and signatures for release/%s and the catalogue; "+
			"the release workflow links the release key and both signatures from its sign-release-assets job "+
			"(OPENBOX_BLOCKLIST_PUBLIC_KEY, OPENBOX_BLOCKLIST_LIST_SIG, OPENBOX_BLOCKLIST_CATALOGUE_SIG)", FileName)
	}
	return nil
}

// Channel names the assets this binary verifies its block list with, for
// `openbox version --json`: "development" for a development build, "release"
// for linked release values that verify, and "unverified" for anything else
// (some values linked, or values that do not verify).
func Channel() string {
	switch {
	case Development():
		return "development"
	case VerifyEmbedded() == nil:
		return "release"
	default:
		return "unverified"
	}
}

// signingKey is the key and the two signatures this binary verifies with.
type signingKey struct {
	publicKey             string
	listSig, catalogueSig []byte
}

// resolveKey is the development key and signatures when nothing is linked,
// the linked ones when all three are, and an error naming what is missing
// otherwise.
func resolveKey() (signingKey, error) {
	if Development() {
		return signingKey{developmentPublicKey, developmentListSig, developmentCatalogueSig}, nil
	}
	var missing []string
	for _, v := range []struct{ name, value string }{
		{"public key", releasePublicKey},
		{"block list signature", releaseListSig},
		{"catalogue signature", releaseCatalogueSig},
	} {
		if v.value == "" {
			missing = append(missing, v.name)
		}
	}
	if len(missing) > 0 {
		return signingKey{}, fmt.Errorf("%s: this build links only part of the release signing; missing the release %s",
			FileName, strings.Join(missing, ", "))
	}
	if strings.EqualFold(releasePublicKey, developmentPublicKey) {
		return signingKey{}, fmt.Errorf("%s: the linked release key is the development key", FileName)
	}
	return signingKey{releasePublicKey, []byte(releaseListSig), []byte(releaseCatalogueSig)}, nil
}

// Release verifies the catalogue embedded in this binary and loads the
// block list. The two are signed together, so a catalogue that does not
// verify costs the block list as well; the built-in checks still run.
func Release() (List, error) {
	k, err := resolveKey()
	if err != nil {
		return List{}, err
	}
	pub, err := hex.DecodeString(k.publicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return List{}, fmt.Errorf("%s: release public key is malformed", FileName)
	}
	if err := VerifyCatalogue(builtin.CatalogueJSON(), k.catalogueSig, ed25519.PublicKey(pub)); err != nil {
		return List{}, err
	}
	return Load(releaseList, k.listSig, ed25519.PublicKey(pub))
}

// VerifyEmbedded checks the catalogue and the block list embedded in this
// binary against the key it resolves: the linked release key, or the
// development key in a development build.
func VerifyEmbedded() error {
	_, err := Release()
	return err
}

// VerifyCatalogue checks sig over the catalogue's exact bytes with pub.
func VerifyCatalogue(raw, sig []byte, pub ed25519.PublicKey) error {
	return verify(CatalogueFileName, raw, sig, pub)
}

// verify checks a base64 Ed25519 signature over raw; errors name the file.
func verify(name string, raw, sig []byte, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("%s: no public key to verify it with", name)
	}
	s, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(sig)))
	if err != nil || len(s) != ed25519.SignatureSize {
		return fmt.Errorf("%s.sig: not a base64 Ed25519 signature", name)
	}
	if !ed25519.Verify(pub, raw, s) {
		return fmt.Errorf("%s: signature does not verify", name)
	}
	return nil
}

// Load verifies sig over raw with pub and decodes the list. Any failure names
// the file; nothing from an unverified list is returned.
func Load(raw, sig []byte, pub ed25519.PublicKey) (List, error) {
	if err := verify(FileName, raw, sig, pub); err != nil {
		return List{}, err
	}
	return Decode(raw)
}

// Decode checks that raw is a well-formed list in its canonical form and
// decodes it. It checks no signature (Load does both); the signing tool uses
// it on the list it is about to sign.
func Decode(raw []byte) (List, error) {
	var d document
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return List{}, fmt.Errorf("%s: %w", FileName, err)
	}
	if dec.More() {
		return List{}, fmt.Errorf("%s: trailing data after the list", FileName)
	}
	l := List{CorpusVersion: d.CorpusVersion, Rules: d.Rules, SignedAt: d.SignedAt}
	if err := l.validate(); err != nil {
		return List{}, fmt.Errorf("%s: %w", FileName, err)
	}
	if d.Version != Version {
		return List{}, fmt.Errorf("%s: version %d unsupported", FileName, d.Version)
	}
	if d.Rules == nil {
		return List{}, fmt.Errorf("%s: rules is not an array", FileName)
	}
	canon, err := Encode(l)
	if err != nil {
		return List{}, fmt.Errorf("%s: %w", FileName, err)
	}
	if !bytes.Equal(canon, raw) {
		return List{}, fmt.Errorf("%s: not in canonical form", FileName)
	}
	return l, nil
}

func (l List) validate() error {
	if l.CorpusVersion == "" || len(l.CorpusVersion) > 32 {
		return errors.New("corpus_version is not a 1..32 character string")
	}
	if l.SignedAt.IsZero() {
		return errors.New("signed_at is missing")
	}
	seen := map[string]bool{}
	for _, id := range l.Rules {
		if !ruleIDRe.MatchString(id) {
			return fmt.Errorf("rule %q is not an ATR rule id", id)
		}
		if seen[id] {
			return fmt.Errorf("rule %s is listed twice", id)
		}
		seen[id] = true
	}
	return nil
}

// Encode is the canonical form a list is signed in.
func Encode(l List) ([]byte, error) {
	rules := l.Rules
	if rules == nil {
		rules = []string{}
	}
	return json.Marshal(document{Version: Version, CorpusVersion: l.CorpusVersion, SignedAt: l.SignedAt.UTC(), Rules: rules})
}
