package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// The Windows installer runs with administrator rights. The WebView2 setup it
// starts comes inside the installer and is unpacked in the installer's own
// folder, so no other program of the account can put one in its place.
func TestWindowsInstallerRunsOnlyItsOwnWebView2Setup(t *testing.T) {
	desktop := filepath.Join("..", "..", "desktop", "src-tauri")
	nsi, err := os.ReadFile(filepath.Join(desktop, "windows", "installer.nsi"))
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(desktop, "tauri.windows.conf.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tauri struct {
		Bundle struct {
			Windows struct {
				Webview struct {
					Type string `json:"type"`
				} `json:"webviewInstallMode"`
			} `json:"windows"`
		} `json:"bundle"`
	}
	if err := json.Unmarshal(conf, &tauri); err != nil {
		t.Fatal(err)
	}
	if mode := tauri.Bundle.Windows.Webview.Type; mode != "embedBootstrapper" {
		t.Errorf("webviewInstallMode = %q, so the setup would not come inside the installer", mode)
	}
	text := strings.ReplaceAll(string(nsi), "\r\n", "\n")
	_, section, found := strings.Cut(text, "\nSection WebView2\n")
	if !found {
		t.Fatal("installer.nsi has no WebView2 section")
	}
	section, _, _ = strings.Cut(section, "\nSectionEnd")
	if strings.Contains(section, "NSISdl") || strings.Contains(section, "$TEMP") {
		t.Error("the WebView2 section downloads its setup or uses the account's temporary folder")
	}
	if !strings.Contains(section, `ExecWait '"$6" `) {
		t.Error("the WebView2 setup's path is not quoted")
	}
	if at := strings.Index(section, "InitPluginsDir"); at < 0 || at > strings.Index(section, "$PLUGINSDIR") {
		t.Error("the installer's own folder is used before it is made")
	}
}

// The Windows desktop app installs per machine under Program Files. The
// administrator step owns Program Files\OpenBox, the engine every managed hook
// runs (AdminEnginePathFor). If the app installed there, its bundled CLI would
// be that engine: uninstalling the app would delete the engine the hooks run,
// and `openbox uninstall` would delete the app's CLI. This reads the folders
// the NSIS template installs to and checks them against the engine path.
func TestWindowsAppFolderIsNotTheEngineFolder(t *testing.T) {
	desktop := filepath.Join("..", "..", "desktop", "src-tauri")
	nsi, err := os.ReadFile(filepath.Join(desktop, "windows", "installer.nsi"))
	if err != nil {
		t.Fatal(err)
	}
	conf, err := os.ReadFile(filepath.Join(desktop, "tauri.conf.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tauri struct {
		ProductName string `json:"productName"`
	}
	if err := json.Unmarshal(conf, &tauri); err != nil || tauri.ProductName == "" {
		t.Fatalf("tauri.conf.json has no productName: %v", err)
	}
	define := func(name string) string {
		m := regexp.MustCompile(`(?m)^!define ` + name + ` "([^"]+)"$`).FindSubmatch(nsi)
		if m == nil {
			t.Fatalf("installer.nsi defines no %s", name)
		}
		return strings.ReplaceAll(string(m[1]), "${PRODUCTNAME}", tauri.ProductName)
	}
	appFolder, engineFolder := define("APPFOLDER"), define("ENGINEFOLDER")

	// This package's tests redirect managed paths under a temporary root
	// written with the host's separators; compare in Windows form.
	engine := strings.ReplaceAll(devconfig.AdminEnginePathFor("windows"), "/", `\`)
	engineDir := strings.TrimSuffix(engine, `\openbox.exe`)
	cut := strings.LastIndex(engineDir, `\`)
	if engineDir == engine || cut < 0 {
		t.Fatalf("unexpected engine path %q", engine)
	}
	programFiles := engineDir[:cut]
	if !strings.EqualFold(engineDir[cut+1:], engineFolder) {
		t.Errorf("installer.nsi guards %q, but the engine folder is %q", engineFolder, engineDir)
	}
	appDir := programFiles + `\` + appFolder
	if strings.EqualFold(appDir, engineDir) ||
		strings.HasPrefix(strings.ToLower(appDir+`\`), strings.ToLower(engineDir+`\`)) {
		t.Errorf("the app folder %q is the engine folder %q or inside it", appDir, engineDir)
	}
	if strings.EqualFold(appDir+`\openbox.exe`, engine) {
		t.Errorf("the app's bundled CLI would be the engine %q", engine)
	}

	// Every per-machine default (x64 and arm64 use $PROGRAMFILES64) is the app folder.
	defaults := regexp.MustCompile(`StrCpy \$INSTDIR "\$PROGRAMFILES(?:64)?\\([^"]+)"`).FindAllSubmatch(nsi, -1)
	if len(defaults) < 2 {
		t.Fatalf("found %d Program Files defaults in installer.nsi, want the x64 and arm64 ones", len(defaults))
	}
	for _, m := range defaults {
		if string(m[1]) != "${APPFOLDER}" {
			t.Errorf("a Program Files default installs to %q, not ${APPFOLDER}", m[1])
		}
	}
}
