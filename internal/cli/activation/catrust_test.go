package activation

import "testing"

func TestAdminTrustSettingsRejectUnknownVersions(t *testing.T) {
	for _, version := range []string{"", `<key>trustVersion</key><integer>2</integer>`, `<key>trustVersion</key><string>1</string>`} {
		raw := []byte(`<plist><dict>` + version + `<key>trustList</key><dict><key>fingerprint</key><dict/></dict></dict></plist>`)
		if ok, err := adminTrustSettingsContainRoot(raw, "fingerprint"); ok || err == nil {
			t.Fatalf("unsupported version accepted: %q: ok=%v err=%v", version, ok, err)
		}
	}
}

func TestAdminTrustSettingsRequireUnrestrictedRootInAdminDomain(t *testing.T) {
	const fingerprint = "ABCDEF0123456789ABCDEF0123456789ABCDEF01"
	for _, tc := range []struct {
		name, settings string
		want           bool
	}{
		{"omitted", "", true},
		{"empty array", `<key>trustSettings</key><array/>`, true},
		{"empty constraint", `<key>trustSettings</key><array><dict/></array>`, true},
		{"explicit root", `<key>trustSettings</key><array><dict><key>kSecTrustSettingsResult</key><integer>1</integer></dict></array>`, true},
		{"deny", `<key>trustSettings</key><array><dict><key>kSecTrustSettingsResult</key><integer>3</integer></dict></array>`, false},
		{"constrained", `<key>trustSettings</key><array><dict><key>kSecTrustSettingsPolicyString</key><string>example.com</string></dict></array>`, false},
		{"mixed", `<key>trustSettings</key><array><dict/><dict/></array>`, false},
		{"malformed", `<key>trustSettings</key><string>trust</string>`, false},
		{"duplicate", `<key>trustSettings</key><array/><key>trustSettings</key><array/>`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`<plist><dict><key>trustVersion</key><integer>1</integer><key>trustList</key><dict><key>` + fingerprint + `</key><dict>` + tc.settings + `</dict></dict></dict></plist>`)
			got, err := adminTrustSettingsContainRoot(raw, fingerprint)
			if got != tc.want || (tc.want && err != nil) {
				t.Fatalf("got %v (%v), want %v", got, err, tc.want)
			}
			if got, _ := adminTrustSettingsContainRoot(raw, "0000000000000000000000000000000000000000"); got {
				t.Fatal("trusted a different certificate")
			}
		})
	}
}
