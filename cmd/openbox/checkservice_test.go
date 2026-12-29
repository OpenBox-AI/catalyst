//go:build !windows

package main

import (
	"context"
	"debug/macho"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/activation"
	"github.com/openbox-ai/openbox-shift-left/internal/confirm"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// checkServiceForTest serves one request on a real socket.
func checkServiceForTest(t *testing.T, uid int, update func(string, int) error) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "openbox-cs-") // A socket path has to be short.
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		serveCheckUpdate(conn, func(net.Conn) (int, error) { return uid, nil }, update)
	}()
	t.Cleanup(func() { listener.Close(); <-done; os.RemoveAll(dir) })
	return socket
}

func TestCheckUpdateRequest(t *testing.T) {
	const app = "/Applications/Catalyst.app"
	for name, tc := range map[string]struct {
		uid    int
		result error
		want   string
	}{
		"updated":         {501, nil, ""},
		"refused":         {501, errors.New("not a newer release"), "not a newer release"},
		"no user account": {0, nil, "no user account"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			socket := checkServiceForTest(t, tc.uid, func(got string, uid int) error {
				calls++
				if got != app || uid != tc.uid {
					t.Errorf("update(%q, %d)", got, uid)
				}
				return tc.result
			})
			err := requestCheckUpdateAt(socket, app, 5*time.Second, 5*time.Second)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
			if want := min(tc.uid, 1); calls != want {
				t.Errorf("%d updates, want %d", calls, want)
			}
		})
	}
}

func TestCheckServiceRefusesUnreadableRequests(t *testing.T) {
	for name, request := range map[string]string{
		"not JSON":  "update\n",
		"too large": `{"app":"/` + strings.Repeat("a", maxCheckUpdateMessage) + `"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			socket := checkServiceForTest(t, 501, func(string, int) error {
				t.Error("an unreadable request reached the update")
				return nil
			})
			conn, err := net.Dial("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if _, err := io.WriteString(conn, request); err != nil {
				t.Fatal(err)
			}
			reply := make([]byte, 256)
			n, _ := conn.Read(reply)
			if !strings.Contains(string(reply[:n]), "could not be read") {
				t.Fatalf("reply %q", reply[:n])
			}
		})
	}
}

func TestCheckUpdateWithoutAService(t *testing.T) {
	err := requestCheckUpdateAt(filepath.Join(t.TempDir(), "none"), "/Applications/Catalyst.app", time.Second, time.Second)
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckUpdateNamesOnlyAnApp(t *testing.T) {
	for _, app := range []string{"", "Catalyst.app", "/Applications/../tmp/Catalyst.app", "/usr/bin/openbox"} {
		if err := updateChecksFromApp(app, 501); err == nil || !strings.Contains(err.Error(), "does not name an app") {
			t.Errorf("%q: %v", app, err)
		}
	}
}

func TestEnclosingApp(t *testing.T) {
	if app, ok := enclosingApp("/Applications/Catalyst.app/Contents/MacOS/openbox"); !ok || app != "/Applications/Catalyst.app" {
		t.Errorf("app %q, %v", app, ok)
	}
	for _, engine := range []string{"/usr/local/bin/openbox", "/x/Contents/MacOS/openbox", "/x.app/Contents/Resources/openbox"} {
		if _, ok := enclosingApp(engine); ok {
			t.Errorf("%s is inside an app", engine)
		}
	}
}

// Every refusal below is decided on the copy, before anything runs as root.
func TestStageSignedUpdate(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the version check runs as an ordinary account")
	}
	hash := strings.Repeat("ab", 20)
	rawHash, err := hex.DecodeString(hash)
	if err != nil {
		t.Fatal(err)
	}
	seal := `<plist><dict><key>files2</key><dict><key>MacOS/openbox</key><dict><key>cdhash</key><data>` +
		base64.StdEncoding.EncodeToString(rawHash) + `</data></dict></dict></dict></plist>`
	engine := func(version, channel string) string {
		return fmt.Sprintf("#!/bin/sh\necho '{\"schema_version\":1,\"version\":%q,\"build_channel\":%q}'\n", version, channel)
	}
	for name, tc := range map[string]struct {
		version, channel string
		appSigned        bool
		engineSigned     bool
		cdhash           string
		link             bool
		want             string
	}{
		"newer release":           {"1.2.1", "release", true, true, hash, false, ""},
		"same version":            {"1.2.0", "release", true, true, hash, false, "not a newer release"},
		"older version":           {"1.1.9", "release", true, true, hash, false, "not a newer release"},
		"candidate of installed":  {"1.2.0-rc.1", "release", true, true, hash, false, "not a newer release"},
		"development build":       {"1.3.0", "development", true, true, hash, false, "not a newer release"},
		"app not signed":          {"1.2.1", "release", false, true, hash, false, "not a complete OpenBox release"},
		"engine not signed":       {"1.2.1", "release", true, false, hash, false, "engine refused"},
		"engine of another build": {"1.2.1", "release", true, true, strings.Repeat("cd", 20), false, "not the program"},
		"link inside the app":     {"1.2.1", "release", true, true, hash, true, "not a complete OpenBox release"},
	} {
		t.Run(name, func(t *testing.T) {
			isolateHome(t)
			isolateManaged(t)
			installed := writeAdminEngineForTest(t)
			writeExecutable(t, installed, engine("1.2.0", "release"))
			app := filepath.Join(t.TempDir(), "Any.app")
			source := filepath.Join(app, "Contents", "MacOS", "openbox")
			writeExecutable(t, source, engine(tc.version, tc.channel))
			sealPath := filepath.Join(app, "Contents", "_CodeSignature", "CodeResources")
			writeExecutable(t, sealPath, seal)
			if tc.link {
				if err := os.Symlink("/etc/passwd", filepath.Join(app, "Contents", "link")); err != nil {
					t.Fatal(err)
				}
			}
			prevTeam, prevRun, prevVerify, prevMachine := confirm.TeamID, engineCodesign, verifyEngineCopy, checkEngineMachine
			t.Cleanup(func() {
				confirm.TeamID, engineCodesign, verifyEngineCopy, checkEngineMachine = prevTeam, prevRun, prevVerify, prevMachine
			})
			checkEngineMachine = func(string) error { return nil }
			confirm.TeamID = "ABCDE12345"
			work, probe := privateDir(t), privateDir(t)
			engineCodesign = func(_ context.Context, args ...string) ([]byte, []byte, error) {
				if path := args[len(args)-1]; !strings.HasPrefix(path, work) {
					t.Errorf("checked %s, which the developer can change", path)
				}
				if args[0] == "--verify" {
					if !strings.Contains(strings.Join(args, " "), `subject.OU] = "ABCDE12345"`) {
						t.Errorf("no team in %v", args)
					}
					if !tc.appSigned {
						return nil, nil, errors.New("not signed")
					}
					return nil, nil, nil
				}
				return nil, []byte("CDHash=" + tc.cdhash + "\n"), nil
			}
			verifyEngineCopy = func(path string) error {
				if path != installed && !tc.engineSigned {
					return errors.New("engine refused")
				}
				return nil
			}
			got, err := stageSignedUpdate(app, work, probe, activation.AdminPlan{UID: os.Getuid()})
			if fi, statErr := os.Stat(work); statErr != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("the app copy is open to other accounts: %v, %v", fi.Mode(), statErr)
			}
			if entries, readErr := os.ReadDir(filepath.Dir(installed)); readErr != nil || len(entries) != 1 {
				t.Errorf("the check left files beside the installed engine: %v, %v", entries, readErr)
			}
			if tc.want == "" {
				if err != nil || got != filepath.Join(work, "Catalyst.app", "Contents", "MacOS", "openbox") {
					t.Fatalf("got %q, %v", got, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// A folder of the app swapped for a link while root copies it can put any
// file in the copy. Nobody else may read the copy, and the refusal may not
// say what was in it.
func TestStageSignedUpdateKeepsWhatRootReadsPrivate(t *testing.T) {
	app := filepath.Join(t.TempDir(), "Any.app")
	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "key"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(app, "d", "key"), "dummy")
	if err := os.Remove(filepath.Join(app, "d", "key")); err != nil {
		t.Fatal(err)
	}
	// A hard link stands in for the swap, which needs a race.
	if err := os.Link(filepath.Join(secrets, "key"), filepath.Join(app, "d", "key")); err != nil {
		t.Fatal(err)
	}
	prevTeam, prevRun := confirm.TeamID, engineCodesign
	t.Cleanup(func() { confirm.TeamID, engineCodesign = prevTeam, prevRun })
	confirm.TeamID = "ABCDE12345"
	work, probe := privateDir(t), privateDir(t)
	checked := false
	engineCodesign = func(context.Context, ...string) ([]byte, []byte, error) {
		checked = true
		if _, err := os.Stat(filepath.Join(work, "Catalyst.app", "d", "key")); err != nil {
			t.Error(err)
		}
		for _, dir := range []string{work, probe} {
			if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
				t.Errorf("%s is open to other accounts", dir)
			}
		}
		return nil, []byte("file added: d/key"), errors.New("exit status 1")
	}
	_, err := stageSignedUpdate(app, work, probe, activation.AdminPlan{UID: os.Getuid()})
	if !checked || !errors.Is(err, errCheckUpdateApp) || strings.Contains(err.Error(), "key") {
		t.Fatalf("checked %v, got %v", checked, err)
	}
	if entries, err := os.ReadDir(probe); err != nil || len(entries) != 0 {
		t.Errorf("an unchecked app reached the open folder: %v, %v", entries, err)
	}
}

// codesign seals neither the names here nor the executable bits.
func TestEngineCopyLeavesOutUnsealedFiles(t *testing.T) {
	app, clean := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "a")
	for _, root := range []string{app, clean} {
		writeExecutable(t, filepath.Join(root, "Resources", "model", "file"), "x")
	}
	unsealed := []string{"Resources/model/.DS_Store", "Resources/locversion.plist", "Resources/.DS_Store/file"}
	for _, name := range unsealed {
		writeExecutable(t, filepath.Join(app, name), "x")
	}
	copied, budget := filepath.Join(t.TempDir(), "copy"), int64(1<<20)
	if _, err := copyEngineTree(app, copied, false, nilEngineCheck, &budget); err != nil {
		t.Fatal(err)
	}
	for _, name := range unsealed {
		if exists(filepath.Join(copied, name)) {
			t.Errorf("%s was copied", name)
		}
	}
	// Finder's file must not make a finished update look unfinished.
	if same, err := sameEngineTree(app, clean); err != nil || !same {
		t.Errorf("same %v, %v", same, err)
	}
}

func TestEngineCopyLimitsFolders(t *testing.T) {
	source, budget := t.TempDir(), int64(3*engineFolderCost)
	for _, name := range []string{"a", "b", "c"} {
		if err := os.Mkdir(filepath.Join(source, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := copyEngineTree(source, filepath.Join(t.TempDir(), "copy"), false, nilEngineCheck, &budget); err == nil {
		t.Error("folders do not count against the budget")
	}
}

func TestCheckStagedModes(t *testing.T) {
	programs := []string{
		"Contents/Resources/" + confirm.Binary,
		"Contents/Resources/" + approvalAppBundle + "/Contents/MacOS/openbox-approval",
		"Contents/Resources/" + lms.JevBundleDir + "/openbox-jev",
	}
	build := func() string {
		app := t.TempDir()
		for _, name := range programs {
			writeExecutable(t, filepath.Join(app, name), "x")
		}
		model := filepath.Join(app, "Contents/Resources", lms.JevBundleDir, "model.gguf")
		if err := os.WriteFile(model, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return app
	}
	if err := checkStagedModes(build()); err != nil {
		t.Fatal(err)
	}
	for _, name := range programs {
		app := build()
		if err := os.Chmod(filepath.Join(app, name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := checkStagedModes(app); err == nil {
			t.Errorf("%s cannot run and was accepted", name)
		}
	}
	app := build()
	if err := os.Mkdir(filepath.Join(app, "Contents/Resources", approvalAppBundle, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := checkStagedModes(app); err == nil {
		t.Error("an empty folder was accepted")
	}
}

func TestConfirmationHelperIsInstalledExecutable(t *testing.T) {
	source := filepath.Join(t.TempDir(), confirm.Binary)
	if err := os.WriteFile(source, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	budget := int64(1 << 20)
	staged, _, _, err := stageEngineItem(engineItem{source, filepath.Join(t.TempDir(), confirm.Binary)}, false,
		activation.AdminPlan{}, nilEngineCheck, &budget, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(staged); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
}

func TestRemoveStaleCheckWork(t *testing.T) {
	root := t.TempDir()
	stale, other := filepath.Join(root, checkWorkPrefix+"1"), filepath.Join(root, "other")
	link := filepath.Join(root, checkWorkPrefix+"2")
	writeExecutable(t, filepath.Join(stale, "file"), "x")
	writeExecutable(t, filepath.Join(other, "file"), "x")
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	removeStaleCheckWork(root)
	if exists(stale) || !exists(filepath.Join(other, "file")) {
		t.Error("the wrong folders remain")
	}
}

func TestCheckEngineMachine(t *testing.T) {
	cpus := map[string]uint32{"arm64": uint32(macho.CpuArm64), "amd64": uint32(macho.CpuAmd64)}
	own, ok := cpus[runtime.GOARCH]
	if !ok {
		t.Skip("macOS does not run on this processor")
	}
	delete(cpus, runtime.GOARCH)
	var foreign uint32
	for _, cpu := range cpus {
		foreign = cpu
	}
	thin := func(cpu uint32) []byte {
		header := make([]byte, 32)
		for i, v := range []uint32{macho.Magic64, cpu, 0, uint32(macho.TypeExec)} {
			binary.LittleEndian.PutUint32(header[4*i:], v)
		}
		return header
	}
	universal := make([]byte, 28)
	for i, v := range []uint32{macho.MagicFat, 1, own, 0, 28, 32, 0} {
		binary.BigEndian.PutUint32(universal[4*i:], v)
	}
	for name, tc := range map[string]struct {
		program []byte
		want    string
	}{
		"this processor":    {thin(own), ""},
		"another processor": {thin(foreign), "another kind of Mac"},
		"universal":         {append(universal, thin(own)...), "one processor"},
		"script":            {[]byte("#!/bin/sh\n"), "one processor"},
	} {
		path := filepath.Join(t.TempDir(), "openbox")
		writeExecutable(t, path, string(tc.program))
		err := checkEngineMachine(path)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestCheckServiceStaysOffOutsideASignedRelease(t *testing.T) {
	if checkServiceAvailable() {
		t.Error("a build without a signing team offers the service")
	}
	if code := runCheckService(); code != exitError {
		t.Errorf("service: exit %d", code)
	}
	if code := runCheckServiceApply("501"); code != exitError {
		t.Errorf("apply: exit %d", code)
	}
}
