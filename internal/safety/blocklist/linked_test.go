package blocklist

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
)

// linkedValues is what the release workflow's signing job prints for a key:
// the public key and the signatures over the embedded list and catalogue.
type linkedValues struct{ pub, listSig, catalogueSig string }

func signedValues(t *testing.T) linkedValues {
	t.Helper()
	pub, priv := newKey(t)
	sig := func(raw []byte) string { return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw)) }
	return linkedValues{hex.EncodeToString(pub), sig(releaseList), sig(builtin.CatalogueJSON())}
}

// link sets the -X variables for one test and restores them after it.
func link(t *testing.T, v linkedValues) {
	t.Helper()
	saved := linkedValues{releasePublicKey, releaseListSig, releaseCatalogueSig}
	t.Cleanup(func() {
		releasePublicKey, releaseListSig, releaseCatalogueSig = saved.pub, saved.listSig, saved.catalogueSig
	})
	releasePublicKey, releaseListSig, releaseCatalogueSig = v.pub, v.listSig, v.catalogueSig
}

func TestLinkedReleaseValues(t *testing.T) {
	good := signedValues(t)

	t.Run("none linked is a development build", func(t *testing.T) {
		link(t, linkedValues{})
		if !Development() || !ReleaseKeyStatus() || Channel() != "development" {
			t.Fatalf("Development = %v, Channel = %q; want a development build", Development(), Channel())
		}
		if ReleaseKeyError(true, ReleaseKeyStatus()) == nil {
			t.Fatal("a release build with nothing linked was not refused")
		}
		if err := VerifyEmbedded(); err != nil {
			t.Fatalf("the development assets no longer verify: %v", err)
		}
	})

	t.Run("all three linked verify as the release", func(t *testing.T) {
		link(t, good)
		if Development() || Channel() != "release" {
			t.Fatalf("Development = %v, Channel = %q; want a release build", Development(), Channel())
		}
		if err := ReleaseKeyError(true, ReleaseKeyStatus()); err != nil {
			t.Fatalf("a fully linked release build was refused: %v", err)
		}
		l, err := Release()
		if err != nil {
			t.Fatalf("Release: %v", err)
		}
		if l.CorpusVersion == "" || l.Rules == nil {
			t.Fatalf("Release = %+v", l)
		}
	})

	// Every partial combination: not a development build, and nothing verifies.
	for mask := 1; mask < 7; mask++ {
		v := linkedValues{}
		var missing []string
		if mask&1 != 0 {
			v.pub = good.pub
		} else {
			missing = append(missing, "public key")
		}
		if mask&2 != 0 {
			v.listSig = good.listSig
		} else {
			missing = append(missing, "block list signature")
		}
		if mask&4 != 0 {
			v.catalogueSig = good.catalogueSig
		} else {
			missing = append(missing, "catalogue signature")
		}
		t.Run("partial missing "+strings.Join(missing, ", "), func(t *testing.T) {
			link(t, v)
			if Development() || Channel() != "unverified" {
				t.Fatalf("Development = %v, Channel = %q; want a refused, non-development build", Development(), Channel())
			}
			_, err := Release()
			if err == nil {
				t.Fatal("a partly linked build loaded the block list")
			}
			for _, m := range missing {
				if !strings.Contains(err.Error(), m) {
					t.Errorf("Release error %q does not name the missing %s", err, m)
				}
			}
			if VerifyEmbedded() == nil {
				t.Fatal("VerifyEmbedded passed a partly linked build")
			}
		})
	}

	t.Run("a signature from another key is refused", func(t *testing.T) {
		other := signedValues(t)
		link(t, linkedValues{good.pub, other.listSig, good.catalogueSig})
		if _, err := Release(); err == nil || !strings.Contains(err.Error(), FileName) {
			t.Fatalf("Release = %v, want a signature error naming %s", err, FileName)
		}
		if Channel() != "unverified" {
			t.Fatalf("Channel = %q, want unverified", Channel())
		}
	})

	t.Run("the development key linked as the release key is refused", func(t *testing.T) {
		link(t, linkedValues{strings.ToUpper(developmentPublicKey), string(developmentListSig), string(developmentCatalogueSig)})
		if _, err := Release(); err == nil || !strings.Contains(err.Error(), "development key") {
			t.Fatalf("Release = %v, want a refusal of the development key", err)
		}
	})

	t.Run("a malformed linked key is refused", func(t *testing.T) {
		link(t, linkedValues{"not-hex", good.listSig, good.catalogueSig})
		if _, err := Release(); err == nil || !strings.Contains(err.Error(), "malformed") {
			t.Fatalf("Release = %v, want a malformed-key error", err)
		}
	})
}
