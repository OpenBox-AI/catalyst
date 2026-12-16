package testrun

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCapturedGoExecutesOwnedToolchainAndDetectsMutation(t *testing.T) {
	for _, mutate := range []bool{false, true} {
		t.Run(fmt.Sprint(mutate), func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "goroot")
			body := fmt.Sprintf(`package runfixture;import("testing";"os";"runtime";"path/filepath";"math");func TestCaptured(t *testing.T){root:=runtime.GOROOT();if err:=os.WriteFile(%q,[]byte(root),0600);err!=nil{t.Fatal(err)};if math.Sqrt(4)!=2{t.Fatal("stdlib")};if %t{if err:=os.WriteFile(filepath.Join(root,"VERSION"),[]byte("mutated"),0600);err!=nil{t.Fatal(err)}}}`, marker, mutate)
			o := goOptions(t, body)
			o.Capture = true
			o.CaptureProfile = "go-stdlib-v1"
			o.GoRoot = runtime.GOROOT()
			got, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Tests.State != "passed" || got.Workspace.Profile != "go-stdlib-v1" || len(got.Workspace.Environment) < 100 || got.Workspace.EnvironmentChanged != mutate {
				t.Fatalf("test=%s profile=%s manifest=%d changed=%v stderr=%s", got.Tests.State, got.Workspace.Profile, len(got.Workspace.Environment), got.Workspace.EnvironmentChanged, got.Output.Stderr)
			}
			want := "captured_inputs"
			if mutate {
				want = "incomplete"
			}
			if got.Workspace.Assurance != want {
				t.Fatalf("assurance=%s", got.Workspace.Assurance)
			}
			raw, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) == o.GoRoot {
				t.Fatal("executed the external source toolchain")
			}
			if _, err := os.Stat(string(raw)); !os.IsNotExist(err) {
				t.Fatalf("owned toolchain not cleaned: %v", err)
			}
		})
	}
}

func TestCapturedVitestUsesCopiedDependenciesAndProjectConfiguration(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "node")
	treeMarker := filepath.Join(t.TempDir(), "tree")
	o := vitestOptions(t, fmt.Sprintf(`import {test,expect,afterAll} from 'vitest';import {writeFileSync,readdirSync} from 'node:fs';afterAll(()=>writeFileSync(%q,JSON.stringify(readdirSync('.',{recursive:true}).slice(0,32))));test('configured value',()=>{expect(globalThis.fixtureValue).toBe(42);writeFileSync(%q,process.execPath)})`, treeMarker, marker))
	writeInput(t, o.Dir, "vitest.config.mjs", `export default {test:{globals:false,setupFiles:['./setup.mjs'],environment:'node'}}`)
	writeInput(t, o.Dir, "setup.mjs", `globalThis.fixtureValue=42`)
	o.Inputs = append(o.Inputs, "vitest.config.mjs", "setup.mjs")
	o.Capture = true
	o.CaptureProfile = "vitest-node-v1"
	o.VitestConfig = "vitest.config.mjs"
	got, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if got.Tests.State != "passed" || got.Workspace.Assurance != "captured_inputs" || got.Workspace.EnvironmentChanged || len(got.Workspace.Environment) < 50 {
		t.Fatalf("state=%s assurance=%s environment=%d environment_changed=%v workspace_changed=%v reasons=%q stdout=%s stderr=%s", got.Tests.State, got.Workspace.Assurance, len(got.Workspace.Environment), got.Workspace.EnvironmentChanged, got.Workspace.Changed, got.Workspace.Reasons, got.Output.Stdout, got.Output.Stderr)
	}
	filesRaw, err := os.ReadFile(treeMarker)
	var files []string
	if err != nil || len(filesRaw) > 4096 || json.Unmarshal(filesRaw, &files) != nil {
		t.Fatal("fixture file inventory unavailable")
	}
	for _, name := range files {
		if strings.HasPrefix(name, "node_modules") {
			t.Fatal("incidental runner cache leaked into captured project")
		}
	}
	if !strings.Contains(strings.Join(got.Limitations, " "), "observed installed") {
		t.Fatal("dependency trust boundary missing")
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) == o.NodeBinary {
		t.Fatal("executed external Node binary")
	}
	if _, err := os.Stat(string(raw)); !os.IsNotExist(err) {
		t.Fatalf("owned Node not cleaned: %v", err)
	}
}

func TestCapturedVitestStillDetectsSourceAndDependencyMutations(t *testing.T) {
	for _, target := range []string{"source", "dependency"} {
		t.Run(target, func(t *testing.T) {
			path := `new URL('./value.test.js',import.meta.url)`
			if target == "dependency" {
				path = `new URL(import.meta.resolve('vitest/package.json'))`
			}
			o := vitestOptions(t, fmt.Sprintf(`import {test,expect} from 'vitest';import {appendFileSync} from 'node:fs';test('mutation',()=>{expect(1).toBe(1);appendFileSync(%s,'\n')})`, path))
			o.Capture = true
			o.CaptureProfile = "vitest-node-v1"
			got, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if got.Tests.State != "passed" || got.Workspace.Assurance != "incomplete" || got.Workspace.EnvironmentChanged != (target == "dependency") || got.Workspace.Changed != (target == "source") {
				t.Fatalf("state=%s assurance=%s source_changed=%v dependencies_changed=%v reasons=%q stderr=%s", got.Tests.State, got.Workspace.Assurance, got.Workspace.Changed, got.Workspace.EnvironmentChanged, got.Workspace.Reasons, got.Output.Stderr)
			}
		})
	}
}

func TestEnvironmentCaptureRejectsSecretsInEveryProfile(t *testing.T) {
	for _, toolchain := range []bool{false, true} {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writeInput(t, dir, ".env", "fixture only")
		root, err := openInputRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		capture := newEnvironmentCapture(context.Background(), t.TempDir())
		err = capture.copy(root, ".env", "environment/.env", toolchain)
		root.Close()
		if err == nil {
			t.Fatalf("captured secret filename toolchain=%v", toolchain)
		}
	}
}

func TestGoCaptureExcludesOnlyKnownNonruntimeCertificateFixtures(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"platform_root_key.pem", "platform_root_cert.pem"} {
		writeInput(t, dir, "src/crypto/x509/"+name, "public test fixture placeholder")
	}
	writeInput(t, dir, "src/crypto/x509/runtime.go", "package x509")
	root, err := openInputRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	copy := newEnvironmentCapture(context.Background(), t.TempDir())
	if err := copy.copy(root, "src", "environment/go/src", true); err != nil {
		t.Fatal(err)
	}
	if len(copy.records) != 1 || copy.records[0].Path != "environment/go/src/crypto/x509/runtime.go" {
		t.Fatal("nonruntime fixtures copied or runtime source missing")
	}
	writeInput(t, dir, "src/crypto/x509/unexpected.pem", "unexpected sensitive path")
	copy = newEnvironmentCapture(context.Background(), t.TempDir())
	if err := copy.copy(root, "src", "environment/go/src", true); err == nil {
		t.Fatal("unexpected certificate path accepted")
	}
}

func TestUnavailableEnvironmentManifestDoesNotClaimKnownMutation(t *testing.T) {
	owned, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeInput(t, owned, "environment/tool", "original")
	before, err := inspectEnvironment(context.Background(), owned, "go-stdlib-v1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(owned, "environment", "tool")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(owned, "environment", "tool")); err != nil {
		t.Fatal(err)
	}
	workspace := Workspace{Assurance: "captured_inputs", Profile: "go-stdlib-v1", Environment: before}
	checkCapturedEnvironment(context.Background(), owned, &workspace)
	if workspace.Assurance != "incomplete" || workspace.EnvironmentChanged || !strings.Contains(strings.Join(workspace.Reasons, " "), "unavailable") {
		t.Fatalf("unavailable evidence classified as known mutation: %+v", workspace)
	}
}

func TestCaptureProfilesRejectUnsupportedScope(t *testing.T) {
	o := goOptions(t, `package runfixture`)
	for _, profile := range []string{"unknown", "go-stdlib-v1", "vitest-node-v1"} {
		o.CaptureProfile = profile
		if _, err := Run(context.Background(), o); err == nil {
			t.Fatalf("accepted profile without capture %q", profile)
		}
	}
	o.Capture = true
	o.CaptureProfile = "go-stdlib-v1"
	if _, err := Run(context.Background(), o); err == nil {
		t.Fatal("accepted missing explicit Go root")
	}
	o.GoRoot = runtime.GOROOT()
	writeInput(t, o.Dir, "go.mod", "module runfixture\ngo 1.23\nrequire example.invalid/external v1.0.0\n")
	if _, err := Run(context.Background(), o); err == nil {
		t.Fatal("accepted external dependency in stdlib profile")
	}
}
