package confirm

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sealTemplate = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>files</key>
	<dict>
		<key>MacOS/openbox</key>
		<dict><key>cdhash</key><data>AAAA</data></dict>
	</dict>
	<key>files2</key>
	<dict>
		<key>MacOS/other</key>
		<dict><key>cdhash</key><data>AAAA</data></dict>
		<key>MacOS/openbox</key>
		<dict>
			<key>cdhash</key>
			<data>
			HASH
			</data>
			<key>requirement</key>
			<string>anchor apple generic</string>
		</dict>
	</dict>
</dict>
</plist>
`

func TestCheckSealedCodeBindsTheProgramToItsApp(t *testing.T) {
	sealed := strings.Repeat("ab", 20)
	raw, err := hex.DecodeString(sealed)
	if err != nil {
		t.Fatal(err)
	}
	valid := strings.Replace(sealTemplate, "HASH", base64.StdEncoding.EncodeToString(raw), 1)
	signed := "Identifier=ai.openbox.cli\nCDHash=" + sealed + "\n"
	for name, tc := range map[string]struct {
		seal, info, want string
	}{
		"the released program":      {valid, signed, ""},
		"another release":           {valid, "CDHash=" + strings.Repeat("cd", 20) + "\n", "not the program"},
		"no code directory hash":    {valid, "Identifier=ai.openbox.cli\n", "not the program"},
		"two code directories":      {valid, signed + signed, "not the program"},
		"a program not in the seal": {strings.ReplaceAll(valid, "MacOS/openbox", "MacOS/x"), signed, "does not cover"},
		"a short hash":              {strings.Replace(sealTemplate, "HASH", "AAAA", 1), signed, "no usable hash"},
		"no property list":          {"cdhash", signed, "not a property list"},
	} {
		t.Run(name, func(t *testing.T) {
			app := filepath.Join(t.TempDir(), "Catalyst.app")
			dir := filepath.Join(app, "Contents", "_CodeSignature")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "CodeResources"), []byte(tc.seal), 0o644); err != nil {
				t.Fatal(err)
			}
			run := func(_ context.Context, args ...string) ([]byte, []byte, error) {
				if got := args[len(args)-1]; got != filepath.Join(app, "Contents", "MacOS", "openbox") {
					t.Errorf("read the signature of %s", got)
				}
				return nil, []byte(tc.info), nil
			}
			err := CheckSealedCode(t.Context(), run, app, "MacOS/openbox")
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
