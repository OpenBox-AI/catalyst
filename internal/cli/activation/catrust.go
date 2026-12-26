package activation

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
)

// Require exactly one SSL server root setting in the administrator domain.
// Even a successful TLS evaluation can mask a broader user override.
func sslTrustVerifiedDarwin(ctx context.Context, run Runner, sha1 string) (bool, error) {
	present, err := catTrustPresentDarwin(ctx, run, sha1)
	if err != nil || !present {
		return false, err
	}
	for _, domain := range []string{"-d", "", "-s"} {
		ok, err := trustDomainMatches(ctx, run, sha1, domain)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func trustDomainMatches(ctx context.Context, run Runner, sha1, domain string) (bool, error) {
	f, err := os.CreateTemp("", "openbox-admin-trust-*.plist")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if err := f.Close(); err != nil {
		return false, err
	}
	args := []string{"trust-settings-export"}
	if domain != "" {
		args = append(args, domain)
	}
	if out, err := run(ctx, "security", append(args, f.Name())...); err != nil {
		// A new login may have no explicit trust preferences. Only the native
		// empty-domain response establishes absence. Denials remain errors.
		if domain != "-d" && strings.HasSuffix(strings.TrimSpace(string(out)), ": No Trust Settings were found.") {
			return true, nil
		}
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
		return false, fmt.Errorf("activation: trust settings exceed %d bytes", limit)
	}
	return trustSettingsMatch(raw, sha1, domain == "-d")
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

func trustSettingsList(raw []byte) (map[string]trustPlistValue, error) {
	var plist trustPlistValue
	if err := xml.Unmarshal(raw, &plist); err != nil {
		return nil, fmt.Errorf("activation: decoding trust settings: %w", err)
	}
	if plist.XMLName.Local != "plist" || len(plist.Children) != 1 {
		return nil, fmt.Errorf("activation: invalid trust settings plist")
	}
	root, err := plist.Children[0].dictionary()
	if err != nil {
		return nil, err
	}
	version := root["trustVersion"]
	if version.XMLName.Local != "integer" || len(version.Children) != 0 || strings.TrimSpace(version.Text) != "1" {
		return nil, fmt.Errorf("activation: unsupported trust settings version")
	}
	list, err := root["trustList"].dictionary()
	if err != nil {
		return nil, err
	}
	return list, nil
}

// AdminTrustInventory indexes trust settings by their macOS SHA-1 lookup
// keys. Issuer names identify potential orphan entries, never removal authority.
func AdminTrustInventory(raw []byte) (map[string][]byte, error) {
	list, err := trustSettingsList(raw)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(list))
	for key, value := range list {
		key = strings.ToUpper(key)
		_, duplicate := out[key]
		if _, err := hex.DecodeString(key); err != nil || len(key) != 40 || duplicate {
			return nil, fmt.Errorf("activation: invalid trust fingerprint")
		}
		entry, err := value.dictionary()
		if err != nil {
			return nil, err
		}
		var issuer []byte
		if field, ok := entry["issuerName"]; ok {
			if field.XMLName.Local != "data" || len(field.Children) != 0 {
				return nil, fmt.Errorf("activation: invalid trust issuer")
			}
			issuer, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(field.Text), ""))
			if err != nil {
				return nil, err
			}
		}
		out[key] = issuer
	}
	return out, nil
}

func trustSettingsMatch(raw []byte, sha1 string, admin bool) (bool, error) {
	list, err := trustSettingsList(raw)
	if err != nil {
		return false, err
	}
	cert, exists := list[sha1]
	if !admin {
		return !exists, nil
	}
	if !exists {
		return false, nil
	}
	entry, err := cert.dictionary()
	if err != nil {
		return false, err
	}
	settings := entry["trustSettings"]
	if settings.XMLName.Local != "array" || len(settings.Children) != 1 {
		return false, nil
	}
	constraint, err := settings.Children[0].dictionary()
	if err != nil {
		return false, err
	}
	// macOS security add-trusted-cert -p ssl exports the binary Apple SSL
	// policy OID (1.2.840.113635.100.1.3) and the server policy name. The
	// default TrustRoot result is normally omitted. Allow no error exceptions.
	if result, ok := constraint["kSecTrustSettingsResult"]; ok {
		if result.XMLName.Local != "integer" || len(result.Children) != 0 || strings.TrimSpace(result.Text) != "1" {
			return false, nil
		}
		delete(constraint, "kSecTrustSettingsResult")
	}
	policy, name := constraint["kSecTrustSettingsPolicy"], constraint["kSecTrustSettingsPolicyName"]
	return len(constraint) == 2 && policy.XMLName.Local == "data" && len(policy.Children) == 0 && strings.TrimSpace(policy.Text) == "KoZIhvdjZAED" &&
		name.XMLName.Local == "string" && len(name.Children) == 0 && name.Text == "sslServer", nil
}
