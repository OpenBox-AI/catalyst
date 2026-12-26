package activation

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const sslPolicy = `<key>kSecTrustSettingsPolicy</key><data>KoZIhvdjZAED</data><key>kSecTrustSettingsPolicyName</key><string>sslServer</string>`
const sslSettings = `<key>trustSettings</key><array><dict>` + sslPolicy + `</dict></array>`

func TestAdminTrustSettingsRejectUnknownVersions(t *testing.T) {
	for _, version := range []string{"", `<key>trustVersion</key><integer>2</integer>`, `<key>trustVersion</key><string>1</string>`} {
		raw := []byte(`<plist><dict>` + version + `<key>trustList</key><dict><key>fingerprint</key><dict/></dict></dict></plist>`)
		if ok, err := trustSettingsMatch(raw, "fingerprint", true); ok || err == nil {
			t.Fatalf("unsupported version accepted: %q: ok=%v err=%v", version, ok, err)
		}
	}
}

func TestAdminTrustSettingsRequireSSLRootInAdminDomain(t *testing.T) {
	const fingerprint = "ABCDEF0123456789ABCDEF0123456789ABCDEF01"
	for _, tc := range []struct {
		name, settings string
		want           bool
	}{
		{"ssl", sslSettings, true},
		{"explicit ssl", `<key>trustSettings</key><array><dict>` + sslPolicy + `<key>kSecTrustSettingsResult</key><integer>1</integer></dict></array>`, true},
		{"exception", `<key>trustSettings</key><array><dict>` + sslPolicy + `<key>kSecTrustSettingsAllowedError</key><integer>1</integer></dict></array>`, false},
		{"mixed ssl and broad", `<key>trustSettings</key><array><dict>` + sslPolicy + `</dict><dict/></array>`, false},
		{"wrong policy", strings.Replace(sslSettings, "sslServer", "sslClient", 1), false},
		{"wrong oid", strings.Replace(sslSettings, "KoZIhvdjZAED", "KoZIhvdjZAEE", 1), false},
		{"omitted", "", false},
		{"empty array", `<key>trustSettings</key><array/>`, false},
		{"empty constraint", `<key>trustSettings</key><array><dict/></array>`, false},
		{"explicit root", `<key>trustSettings</key><array><dict><key>kSecTrustSettingsResult</key><integer>1</integer></dict></array>`, false},
		{"deny", `<key>trustSettings</key><array><dict><key>kSecTrustSettingsResult</key><integer>3</integer></dict></array>`, false},
		{"constrained", `<key>trustSettings</key><array><dict><key>kSecTrustSettingsPolicyString</key><string>example.com</string></dict></array>`, false},
		{"mixed", `<key>trustSettings</key><array><dict/><dict/></array>`, false},
		{"malformed", `<key>trustSettings</key><string>trust</string>`, false},
		{"duplicate", `<key>trustSettings</key><array/><key>trustSettings</key><array/>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict><key>` + fingerprint + `</key><dict>` + tc.settings + `</dict></dict></dict></plist>`)
			if got, _ := trustSettingsMatch(raw, fingerprint, false); got {
				t.Fatal("accepted override in another domain")
			}
			got, err := trustSettingsMatch(raw, fingerprint, true)
			if got != tc.want || (tc.want && err != nil) {
				t.Fatalf("got %v (%v), want %v", got, err, tc.want)
			}
			if got, _ := trustSettingsMatch(raw, "0000000000000000000000000000000000000000", true); got {
				t.Fatal("trusted a different certificate")
			}
		})
	}
}

func TestEmptyTrustDomainIsNotAnAuthorizationFailure(t *testing.T) {
	for _, domain := range []string{"", "-s", "-d"} {
		for _, message := range []string{"security: No Trust Settings were found.", "security: authorization denied"} {
			run := func(context.Context, string, ...string) ([]byte, error) {
				return []byte(message), errors.New("exit status 1")
			}
			ok, err := trustDomainMatches(t.Context(), run, "unused", domain)
			want := domain != "-d" && strings.Contains(message, "No Trust Settings")
			if ok != want || (err == nil) != want {
				t.Fatalf("%q %q: %v %v", domain, message, ok, err)
			}
		}
	}
}
