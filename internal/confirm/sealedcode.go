package confirm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// maxCodeResources bounds an app's resource seal.
const maxCodeResources = 8 << 20

var cdhashField = regexp.MustCompile(`(?m)^CDHash=([0-9a-f]{40})$`)

// CheckSealedCode requires the program at name, relative to app's Contents
// folder, to be the exact build the app was signed with. codesign checks
// nested code only against its signer, so it accepts another release's
// program there. The caller has already verified app's own signature, which
// covers the seal read here.
func CheckSealedCode(ctx context.Context, run Codesign, app, name string) error {
	f, err := os.Open(filepath.Join(app, "Contents", "_CodeSignature", "CodeResources"))
	if err != nil {
		return fmt.Errorf("reading the app's seal: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxCodeResources+1))
	if err != nil || len(raw) > maxCodeResources {
		return errors.New("the app's seal could not be read")
	}
	sealed, err := sealedCodeHash(raw, name)
	if err != nil {
		return err
	}
	path := filepath.Join(app, "Contents", filepath.FromSlash(name))
	_, info, err := run(ctx, "-d", "--verbose=4", path)
	if err != nil {
		return fmt.Errorf("reading the code signature of %s: %w%s", path, err, detail(info))
	}
	found := cdhashField.FindAllSubmatch(info, -1)
	if len(found) != 1 || string(found[0][1]) != sealed {
		return fmt.Errorf("%s is not the program this app was released with", name)
	}
	return nil
}

// plistNode is one element of an XML property list.
type plistNode struct {
	XMLName  xml.Name
	Text     string      `xml:",chardata"`
	Children []plistNode `xml:",any"`
}

// get is the value of key in a dict, which lists each key before its value.
func (n plistNode) get(key string) (plistNode, bool) {
	if n.XMLName.Local != "dict" {
		return plistNode{}, false
	}
	for i := 0; i+1 < len(n.Children); i += 2 {
		if n.Children[i].XMLName.Local == "key" && n.Children[i].Text == key {
			return n.Children[i+1], true
		}
	}
	return plistNode{}, false
}

// sealedCodeHash reads the code directory hash an app's seal records for the
// nested program name.
func sealedCodeHash(raw []byte, name string) (string, error) {
	var plist plistNode
	if err := xml.NewDecoder(bytes.NewReader(raw)).Decode(&plist); err != nil || len(plist.Children) != 1 {
		return "", errors.New("the app's seal is not a property list")
	}
	value := plist.Children[0]
	for _, key := range []string{"files2", name, "cdhash"} {
		var ok bool
		if value, ok = value.get(key); !ok {
			return "", fmt.Errorf("the app's seal does not cover %s", name)
		}
	}
	hash, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(value.Text), ""))
	if value.XMLName.Local != "data" || err != nil || len(hash) != 20 {
		return "", fmt.Errorf("the app's seal has no usable hash for %s", name)
	}
	return hex.EncodeToString(hash), nil
}
