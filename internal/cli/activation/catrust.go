package activation

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
)

// Admin trust is a separate domain from user trust. Successful certificate
// evaluation alone can therefore not confirm a system-wide trust change.
func adminTrustVerifiedDarwin(ctx context.Context, run Runner, sha1 string) (bool, error) {
	f, err := os.CreateTemp("", "openbox-admin-trust-*.plist")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return false, err
	}
	if _, err := run(ctx, "security", "trust-settings-export", "-d", f.Name()); err != nil {
		return false, err
	}
	f, err = os.Open(f.Name())
	if err != nil {
		return false, err
	}
	defer f.Close()
	const limit = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return false, err
	}
	if len(raw) > limit {
		return false, fmt.Errorf("activation: admin trust settings exceed %d bytes", limit)
	}
	return adminTrustSettingsContainRoot(raw, sha1)
}

type trustPlistValue struct {
	XMLName  xml.Name
	Text     string            `xml:",chardata"`
	Children []trustPlistValue `xml:",any"`
}

func (v trustPlistValue) dictionary() (map[string]trustPlistValue, error) {
	if v.XMLName.Local != "dict" || len(v.Children)%2 != 0 {
		return nil, fmt.Errorf("activation: invalid trust settings dictionary")
	}
	out := make(map[string]trustPlistValue)
	for i := 0; i < len(v.Children); i += 2 {
		key := v.Children[i]
		if key.XMLName.Local != "key" || key.Text == "" || len(key.Children) != 0 {
			return nil, fmt.Errorf("activation: invalid trust settings key")
		}
		if _, exists := out[key.Text]; exists {
			return nil, fmt.Errorf("activation: duplicate trust settings key")
		}
		out[key.Text] = v.Children[i+1]
	}
	return out, nil
}

func adminTrustSettingsContainRoot(raw []byte, sha1 string) (bool, error) {
	var plist trustPlistValue
	if err := xml.Unmarshal(raw, &plist); err != nil {
		return false, fmt.Errorf("activation: decoding admin trust settings: %w", err)
	}
	if plist.XMLName.Local != "plist" || len(plist.Children) != 1 {
		return false, fmt.Errorf("activation: invalid admin trust settings plist")
	}
	root, err := plist.Children[0].dictionary()
	if err != nil {
		return false, err
	}
	version := root["trustVersion"]
	if version.XMLName.Local != "integer" || len(version.Children) != 0 || strings.TrimSpace(version.Text) != "1" {
		return false, fmt.Errorf("activation: unsupported admin trust settings version")
	}
	list, err := root["trustList"].dictionary()
	if err != nil {
		return false, err
	}
	cert, exists := list[sha1]
	if !exists {
		return false, nil
	}
	entry, err := cert.dictionary()
	if err != nil {
		return false, err
	}
	settings, exists := entry["trustSettings"]
	// Apple's TrustSettingsSchema represents unrestricted TrustRoot by
	// omitting trustSettings, or by an empty array. No matching cert is distinct.
	if !exists {
		return true, nil
	}
	if settings.XMLName.Local != "array" {
		return false, fmt.Errorf("activation: invalid admin trust settings array")
	}
	if len(settings.Children) == 0 {
		return true, nil
	}
	if len(settings.Children) != 1 {
		return false, nil
	}
	constraint, err := settings.Children[0].dictionary()
	if err != nil {
		return false, err
	}
	if len(constraint) == 0 {
		return true, nil
	}
	result, exists := constraint["kSecTrustSettingsResult"]
	return len(constraint) == 1 && exists && result.XMLName.Local == "integer" &&
		len(result.Children) == 0 && strings.TrimSpace(result.Text) == "1", nil
}
