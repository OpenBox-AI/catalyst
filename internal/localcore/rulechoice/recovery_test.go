package rulechoice

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

func TestRecoveryExportCoversOverflowAndMissingRecords(t *testing.T) {
	pin := approvalsig.EncodePublicKey(approvalsigtest.PublicKey)
	path := filepath.Join(t.TempDir(), FileName)
	k := key("/repo/rules.yaml", "repo:scout")
	other := witnessKey(homeID(path), key("/repo/other.yaml", "repo:other"))
	prev := Witnesses{other: {Pin: pin, Generation: strings.Repeat("a", 64), Anchor: strings.Repeat("b", 64)}}
	g := weakening.Generations{Epoch: strings.Repeat("c", 32), Gens: map[string]uint64{k: 3}, Nonces: map[string]string{k: "nonce"}}
	scope := overflowScope(path, 2)
	doc := weakening.Doc{scope: g, "/another/settings.json": g}
	out, err := prev.Export(pin, doc)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := out.Entries[other]; !ok || out.Entries[other] != (Witness{}) {
		t.Fatal("missing generation was not retained as a tombstone")
	}
	witness := out.Entries[witnessKey(homeID(path), k)]
	if witness.Pin != pin || witness.Generation != generationDigest(g.Epoch, 3, "nonce") || len(out.Scopes) != 1 || len(out.Scopes[scope]) != 1 || len(out.Entries) != 2 {
		t.Fatal(out)
	}
	doc[path] = g
	if _, err := prev.Export(pin, doc); err == nil {
		t.Fatal("accepted ambiguous generation in multiple scopes")
	}
}
