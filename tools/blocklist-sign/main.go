package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/blocklist"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
)

// Paths under the repository root.
var (
	releaseDir = filepath.Join("internal", "safety", "blocklist", "release")
	sourceFile = filepath.Join("internal", "safety", "blocklist", "blocklist.go")
)

// pinnedCorpus is the vendored ATR corpus tag (third_party/atr/TAG), read
// through the engine package: only the engine and the atr-* tools import the
// corpus itself (internal/depguard).
var pinnedCorpus = strings.TrimPrefix(atr.CorpusVersion(), "atr-")

var devKeyLine = regexp.MustCompile(`(?m)^const developmentPublicKey = "[0-9a-f]{64}"$`)

func main() {
	root := flag.String("root", ".", "repository root")
	flag.Parse()
	if flag.NArg() != 1 || flag.Arg(0) != "dev" {
		fmt.Fprintln(os.Stderr, "usage: go run ./tools/blocklist-sign [-root dir] dev")
		os.Exit(2)
	}
	if err := dev(*root, time.Now, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// checkRules refuses a list the hook would not run: one for a corpus other
// than the pinned one, or with a rule the synchronous engine refuses.
func checkRules(l blocklist.List) error {
	if l.CorpusVersion != pinnedCorpus {
		return fmt.Errorf("%s: corpus_version %s is stale, the pinned corpus is %s; run go run ./tools/blocklist-sign dev",
			blocklist.FileName, l.CorpusVersion, pinnedCorpus)
	}
	if _, err := atr.NewSync(l.Rules); err != nil {
		return fmt.Errorf("%s: %w", blocklist.FileName, err)
	}
	return nil
}

// signAssets signs the list bytes and the embedded catalogue and checks both
// signatures the way a binary will.
func signAssets(priv ed25519.PrivateKey, raw []byte) (listSig, catSig string, err error) {
	pub := priv.Public().(ed25519.PublicKey)
	cat := builtin.CatalogueJSON()
	listSig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, raw))
	catSig = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, cat))
	if _, err := blocklist.Load(raw, []byte(listSig), pub); err != nil {
		return "", "", fmt.Errorf("the signed list does not verify: %w", err)
	}
	if err := blocklist.VerifyCatalogue(cat, []byte(catSig), pub); err != nil {
		return "", "", fmt.Errorf("the signed catalogue does not verify: %w", err)
	}
	return listSig, catSig, nil
}

// dev refreshes the committed list to the pinned corpus, keeping its rules,
// and signs it and the catalogue with a key that is discarded afterwards.
func dev(root string, now func() time.Time, stdout io.Writer) error {
	dir := filepath.Join(root, releaseDir)
	listPath := filepath.Join(dir, blocklist.FileName)
	old, err := os.ReadFile(listPath)
	if err != nil {
		return fmt.Errorf("read the block list: %w", err)
	}
	var doc struct {
		Rules []string `json:"rules"`
	}
	if err := json.Unmarshal(old, &doc); err != nil {
		return fmt.Errorf("%s: %w", blocklist.FileName, err)
	}
	l := blocklist.List{CorpusVersion: pinnedCorpus, Rules: doc.Rules, SignedAt: now().UTC().Truncate(time.Second)}
	raw, err := blocklist.Encode(l)
	if err != nil {
		return err
	}
	if l, err = blocklist.Decode(raw); err != nil {
		return err
	}
	if err := checkRules(l); err != nil {
		return err
	}
	srcPath := filepath.Join(root, sourceFile)
	src, err := os.ReadFile(srcPath)
	if err != nil {
		return fmt.Errorf("read %s: %w", sourceFile, err)
	}
	if n := len(devKeyLine.FindAllIndex(src, -1)); n != 1 {
		return fmt.Errorf("%s: found %d developmentPublicKey lines, want 1", sourceFile, n)
	}
	priv, err := approvalsig.NewKey()
	if err != nil {
		return err
	}
	pub := priv.Public().(ed25519.PublicKey)
	listSig, catSig, err := signAssets(priv, raw)
	clear(priv)
	if err != nil {
		return err
	}
	pubHex := hex.EncodeToString(pub)
	src = devKeyLine.ReplaceAll(src, []byte(`const developmentPublicKey = "`+pubHex+`"`))
	for _, w := range []struct {
		path string
		data []byte
	}{
		{listPath, raw},
		{filepath.Join(dir, blocklist.FileName+".sig"), []byte(listSig + "\n")},
		{filepath.Join(dir, blocklist.CatalogueFileName+".sig"), []byte(catSig + "\n")},
		{srcPath, src},
	} {
		if err := writeKeepingMode(w.path, w.data); err != nil {
			return err
		}
	}
	if !bytes.Equal(old, raw) {
		fmt.Fprintf(stdout, "refreshed %s to corpus %s with %d rule(s)\n", blocklist.FileName, pinnedCorpus, len(l.Rules))
	}
	fmt.Fprintf(stdout, "development public key: %s\n", pubHex)
	return nil
}

// writeKeepingMode replaces path's contents through a temporary file and a
// rename, keeping its mode, so a failed run leaves the file whole.
func writeKeepingMode(path string, data []byte) error {
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
