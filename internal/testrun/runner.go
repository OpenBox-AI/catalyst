package testrun

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var selectorPattern = regexp.MustCompile(`^\.(?:/[A-Za-z0-9_.-]+)*(?:/\.\.\.)?$`)
var forbiddenGoDirective = regexp.MustCompile(`(?m)^\s*(replace|toolchain)\b`)

// Run executes only the supported argument templates. A rejected input or setup
// error returns an error; a process failure/cancellation returns classified
// evidence. Output remains raw memory and must be capture-gated before storage.
func Run(parent context.Context, o Options) (result Result, err error) {
	result = Result{SchemaVersion: 1, StartedAt: time.Now().UTC(), Process: Process{State: "setup_failed"}, Tests: Tests{State: "unknown"}, Argv: []string{}, Executables: []Executable{}, Limitations: []string{}, Workspace: Workspace{Before: []FileDigest{}, After: []FileDigest{}, Reasons: []string{}}}
	defer func() { result.EndedAt = time.Now().UTC() }()
	var token [16]byte
	if _, err = rand.Read(token[:]); err != nil {
		return result, err
	}
	result.ID = hex.EncodeToString(token[:])
	if o.Timeout == 0 {
		o.Timeout = 2 * time.Minute
	}
	if o.Timeout < 0 || o.Timeout > 10*time.Minute {
		return result, fmt.Errorf("timeout must be positive and at most ten minutes")
	}
	ctx, cancel := context.WithTimeout(parent, o.Timeout)
	defer cancel()
	defer func() {
		if ctx.Err() != nil {
			result.Process.State = "cancelled"
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				result.Process.State = "timed_out"
			}
			result.Tests.State = "unknown"
			err = nil
		}
	}()
	for _, key := range []string{"GOFLAGS", "NODE_OPTIONS"} {
		if os.Getenv(key) != "" {
			return result, fmt.Errorf("ambient %s is unsupported; run with the controlled environment", key)
		}
	}
	if len(o.Args) < 2 || len(o.Args) > 34 {
		return result, fmt.Errorf("use go test or vitest run with bounded selectors")
	}
	result.Runner = o.Args[0]
	if result.Runner != "go" && result.Runner != "vitest" || result.Runner == "go" && o.Args[1] != "test" || result.Runner == "vitest" && o.Args[1] != "run" {
		return result, fmt.Errorf("unsupported test runner or wrapper")
	}
	if o.CaptureProfile != "" && (!o.Capture || o.CaptureProfile != "go-stdlib-v1" && o.CaptureProfile != "vitest-node-v1" || result.Runner == "go" && o.CaptureProfile != "go-stdlib-v1" || result.Runner == "vitest" && o.CaptureProfile != "vitest-node-v1") {
		return result, fmt.Errorf("unsupported captured environment profile")
	}
	if o.VitestConfig != "" && o.CaptureProfile != "vitest-node-v1" {
		return result, fmt.Errorf("explicit project configuration requires the Vitest captured profile")
	}
	root, err := filepath.Abs(o.Dir)
	if err != nil {
		return result, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return result, err
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return result, fmt.Errorf("checkout is not a directory")
	}
	result.Cwd = root
	selectors, err := validatedArgs(root, result.Runner, o.Args[2:])
	if err != nil {
		return result, err
	}
	inputs, err := selectedInputs(o.Inputs)
	if err != nil {
		return result, err
	}
	if o.Capture && len(inputs) == 0 {
		return result, fmt.Errorf("capture requires explicit selected input files")
	}
	if o.CaptureProfile == "vitest-node-v1" {
		if o.VitestConfig != "" {
			config, configErr := relativeInput(o.VitestConfig)
			if configErr != nil || !strings.HasSuffix(config, ".mjs") || !slices.Contains(inputs, config) {
				return result, fmt.Errorf("select the explicit .mjs Vitest configuration in captured inputs")
			}
			o.VitestConfig = config
		} else {
			for _, name := range []string{"vitest.config.js", "vitest.config.ts", "vitest.config.mjs", "vitest.config.mts", "vitest.config.cjs", "vite.config.js", "vite.config.ts", "vite.config.mjs", "vite.config.mts", "vite.config.cjs"} {
				if _, statErr := os.Lstat(filepath.Join(root, name)); statErr == nil {
					return result, fmt.Errorf("capture must explicitly select the project's supported Vitest configuration")
				}
			}
		}
	}
	owned, err := os.MkdirTemp("", "openbox-testrun-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(owned)
	owned, err = filepath.EvalSymlinks(owned)
	if err != nil {
		return result, err
	}
	for _, dir := range []string{"home", "tmp", "cache", "modules", "gopath"} {
		if err = os.Mkdir(filepath.Join(owned, dir), 0700); err != nil {
			return result, err
		}
	}
	workdir := root
	result.Workspace.Mode = "live"
	result.Workspace.Profile = o.CaptureProfile
	result.Workspace.Assurance = "observed_before_after"
	result.Limitations = append(result.Limitations, "before/after manifests cannot rule out edit-and-revert during execution", "project tests execute code; this is provenance, not an OS sandbox or same-user tamper resistance")
	copyTo := ""
	if o.Capture {
		result.Workspace.Mode = "captured"
		result.Workspace.Assurance = "captured_inputs"
		copyTo = filepath.Join(owned, "workspace")
		if err = os.Mkdir(copyTo, 0700); err != nil {
			return result, err
		}
		workdir = copyTo
		result.Workspace.Reasons = append(result.Workspace.Reasons, "copied files are not an atomic snapshot of the source checkout")
	} else if len(inputs) == 0 {
		result.Workspace.Assurance = "incomplete"
		result.Workspace.Reasons = append(result.Workspace.Reasons, "no explicit input manifest was selected")
	}
	result.Workspace.Before, err = manifest(ctx, root, inputs, copyTo)
	if err != nil {
		return result, err
	}
	var program string
	var args []string
	var reportPath string
	environment := controlledEnvironment(owned)
	if result.Runner == "go" {
		var identity Executable
		identity, err = executableIdentity(o.GoBinary, "go")
		if err != nil {
			return result, err
		}
		program = identity.Path
		environment = append(environment, "PATH="+filepath.Dir(program)+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
		identity.Version, err = probe(ctx, program, []string{"version"}, environment)
		if err != nil || !strings.HasPrefix(identity.Version, "go version go") {
			return result, fmt.Errorf("the pinned Go executable did not report a supported version")
		}
		result.Executables = append(result.Executables, identity)
		module, _, readErr := readInput(ctx, workdir, "go.mod")
		if readErr != nil {
			return result, fmt.Errorf("run from a module root with an explicit go.mod: %w", readErr)
		}
		if forbiddenGoDirective.Match(module) {
			return result, fmt.Errorf("Go replace/toolchain directives need dependency capture and are unsupported by this runner")
		}
		if o.CaptureProfile == "go-stdlib-v1" {
			if regexp.MustCompile(`(?m)^\s*require\b`).Match(module) {
				return result, fmt.Errorf("the Go stdlib captured profile does not support external module requirements")
			}
			captureCtx, captureCancel := context.WithTimeout(ctx, time.Minute)
			program, result.Workspace.Environment, err = captureGoEnvironment(captureCtx, o, owned, identity)
			captureCancel()
			if err != nil {
				return result, err
			}
			environment = setEnvironment(environment, "GOROOT", filepath.Join(owned, "environment", "go"))
			environment = setEnvironment(environment, "PATH", filepath.Dir(program)+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
			result.Limitations = append(result.Limitations, "captured Go profile includes local module inputs and copied Go build/runtime files; standard-library test fixtures are excluded", "operating-system kernel, system libraries, and arbitrary test subprocess dependencies are outside the declared captured environment")
		}
		args = append([]string{"test", "-json", "-count=1"}, selectors...)
		result.EnvironmentProfile = "go-local-v1"
		if o.CaptureProfile == "" {
			result.Limitations = append(result.Limitations, "Go binary digest/version identify an external toolchain; standard-library files are not independently captured")
		}
		result.Limitations = append(result.Limitations, "module downloads are disabled and the owned module cache starts empty")
	} else {
		var node, entry Executable
		node, err = executableIdentity(o.NodeBinary, "node")
		if err != nil {
			return result, err
		}
		program = node.Path
		environment = append(environment, "PATH="+filepath.Dir(program)+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
		node.Version, err = probe(ctx, program, []string{"--version"}, environment)
		if err != nil || !strings.HasPrefix(node.Version, "v24.") {
			return result, fmt.Errorf("this runner requires an explicitly pinned Node 24 executable")
		}
		entry, err = fileIdentity(o.VitestEntry, "vitest")
		if err != nil {
			return result, err
		}
		if filepath.Base(entry.Path) != "vitest.mjs" {
			return result, fmt.Errorf("Vitest requires its pinned vitest.mjs entry")
		}
		raw, readErr := readBounded(filepath.Join(filepath.Dir(entry.Path), "package.json"), 64<<10)
		if readErr != nil {
			return result, readErr
		}
		var pkg struct{ Name, Version string }
		if json.Unmarshal(raw, &pkg) != nil || pkg.Name != "vitest" || pkg.Version != "5.1.0" {
			return result, fmt.Errorf("only the pinned Vitest 5.1.0 reporter is supported")
		}
		entry.Version = pkg.Version
		result.Executables = append(result.Executables, node, entry)
		entryPath := entry.Path
		if o.CaptureProfile == "vitest-node-v1" {
			captureCtx, captureCancel := context.WithTimeout(ctx, time.Minute)
			program, entryPath, result.Workspace.Environment, err = captureVitestEnvironment(captureCtx, o, owned, workdir, node, entry)
			captureCancel()
			if err != nil {
				return result, err
			}
			environment = setEnvironment(environment, "PATH", filepath.Dir(program)+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
			result.Limitations = append(result.Limitations, "dependencies are an exact snapshot of observed installed bytes; package metadata is compared with the lockfile, not verified against package tarball integrity", "operating-system kernel, system libraries, and arbitrary test subprocess dependencies are outside the declared captured environment")
		}
		viteCache, _ := json.Marshal(filepath.Join(owned, "cache", "vite"))
		vitestCache, _ := json.Marshal(filepath.Join(owned, "cache", "vitest"))
		config := []byte(fmt.Sprintf(`export default { cacheDir: %s, test: { fsModuleCachePath: %s, globals: true, environment: 'node', include: ['**/*.{test,spec}.{js,ts,mjs,cjs,mts,cts,jsx,tsx}'], pool: 'forks', fileParallelism: false, maxWorkers: 1, testTimeout: 600000, hookTimeout: 600000, cache: false, passWithNoTests: false } };`, viteCache, vitestCache))
		if o.VitestConfig != "" {
			config = ownedProjectConfig(owned, workdir, o.VitestConfig, inputs)
		}
		configPath := filepath.Join(owned, "vitest.config.mjs")
		if err = os.WriteFile(configPath, config, 0600); err != nil {
			return result, err
		}
		hash := digest("<owned-vitest-config>", config)
		result.Executables = append(result.Executables, Executable{Role: "config", Path: hash.Path, SHA256: hash.SHA256, Version: "owned-v1"})
		reportPath = filepath.Join(owned, "report.json")
		args = []string{entryPath, "run", "--root", workdir, "--config", configPath, "--configLoader", "native", "--reporter=json", "--outputFile", reportPath}
		args = append(args, selectors...)
		result.EnvironmentProfile = "node24-vitest5-v1"
		result.Limitations = append(result.Limitations, "Vite and Vitest caches are temporary execution artifacts at <owned-run>/cache/vite and <owned-run>/cache/vitest, outside captured source and dependency manifests")
		if o.CaptureProfile == "" {
			result.Limitations = append(result.Limitations, "Vitest dependency installation is an external reference, not an isolated verified dependency tree")
		}
		if o.Capture && o.CaptureProfile == "" {
			result.Workspace.Assurance = "incomplete"
			result.Workspace.Reasons = append(result.Workspace.Reasons, "external Vitest dependency installation is not captured")
		}
	}
	result.Argv = append([]string{program}, args...)
	for i, arg := range result.Argv {
		result.Argv[i] = strings.ReplaceAll(arg, owned, "<owned-run>")
	}
	stdout := boundedBuffer{limit: MaxOutputBytes}
	stderr := boundedBuffer{limit: MaxOutputBytes}
	report := boundedBuffer{limit: MaxReportBytes}
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = workdir
	cmd.Env = environment
	cmd.Stdin = nil
	cmd.Stderr = &stderr
	if result.Runner == "go" {
		cmd.Stdout = io.MultiWriter(&stdout, &report)
	} else {
		cmd.Stdout = &stdout
	}
	cmd.WaitDelay = 200 * time.Millisecond
	if err = prepareProcess(cmd); err != nil {
		return result, err
	}
	runErr := cmd.Run()
	finishProcess(cmd)
	result.Output = Output{Stdout: stdout.String(), Stderr: stderr.String(), Truncated: stdout.truncated || stderr.truncated}
	if cmd.ProcessState == nil {
		return result, fmt.Errorf("start supervised test process: %w", runErr)
	}
	code := cmd.ProcessState.ExitCode()
	result.Process = Process{State: "exited", ExitCode: &code, Signal: processSignal(cmd)}
	if ctx.Err() == nil && result.Process.Signal == "" && !result.Output.Truncated {
		if result.Runner == "go" && !report.truncated {
			result.Tests = parseGoReport(report.Bytes(), code)
		}
		if result.Runner == "vitest" {
			if raw, readErr := readBounded(reportPath, MaxReportBytes); readErr == nil {
				result.Tests = parseVitestReport(raw, code, workdir)
			}
		}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			result.Tests.State = "unknown"
		}
	}
	afterInputs := inputs
	afterCtx, afterCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer afterCancel()
	if o.Capture {
		afterInputs, err = capturedNames(afterCtx, workdir)
	}
	if err == nil {
		result.Workspace.After, err = manifest(afterCtx, workdir, afterInputs, "")
	}
	if err != nil {
		result.Workspace.Assurance = "incomplete"
		result.Workspace.Reasons = append(result.Workspace.Reasons, "the after-run manifest is unavailable")
		err = nil
	} else {
		result.Workspace.Changed = !slices.Equal(result.Workspace.Before, result.Workspace.After)
		if result.Workspace.Changed {
			result.Workspace.Assurance = "incomplete"
			result.Workspace.Reasons = append(result.Workspace.Reasons, "selected workspace inputs changed during execution")
		}
	}
	if o.CaptureProfile != "" {
		inspectCtx, inspectCancel := context.WithTimeout(context.Background(), 10*time.Second)
		checkCapturedEnvironment(inspectCtx, owned, &result.Workspace)
		inspectCancel()
	}
	return result, nil
}

func setEnvironment(env []string, key, value string) []string {
	prefix := key + "="
	for i, item := range env {
		if strings.HasPrefix(item, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func ownedProjectConfig(owned, workdir, name string, inputs []string) []byte {
	configPath, _ := json.Marshal(filepath.Join(workdir, filepath.FromSlash(name)))
	rootPath, _ := json.Marshal(workdir)
	selected, _ := json.Marshal(inputs)
	viteCache, _ := json.Marshal(filepath.Join(owned, "cache", "vite"))
	vitestCache, _ := json.Marshal(filepath.Join(owned, "cache", "vitest"))
	return []byte(fmt.Sprintf(`import projectConfig from %s;
import path from 'node:path';
const root=%s;
const selected=new Set(%s);
const config=await (typeof projectConfig==='function'?projectConfig({command:'serve',mode:'test',isSsrBuild:false,isPreview:false}):projectConfig);
if(!config || typeof config!=='object' || Array.isArray(config)) throw new Error('Unsupported project configuration');
const test=config.test||{};
if(test.projects || test.workspace || test.browser?.enabled || test.environment && test.environment!=='node') throw new Error('Unsupported captured Vitest configuration scope');
for(const key of ['setupFiles','globalSetup']) for(const file of [test[key]||[]].flat()) {
 const relative=path.relative(root,path.resolve(root,file)).split(path.sep).join('/');
 if(!selected.has(relative)) throw new Error('Configuration references an uncaptured setup file');
}
export default {...config,root,cacheDir:%s,test:{...test,fsModuleCachePath:%s,watch:false,pool:'forks',fileParallelism:false,maxWorkers:1,testTimeout:600000,hookTimeout:600000,cache:false,passWithNoTests:false}};
`, configPath, rootPath, selected, viteCache, vitestCache))
}

func validatedArgs(root, runner string, args []string) ([]string, error) {
	if runner == "vitest" && len(args) == 0 {
		return nil, fmt.Errorf("Vitest requires explicit relative test-file filters")
	}
	var out []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if len(arg) > 512 || strings.ContainsAny(arg, "\x00\r\n") {
			return nil, fmt.Errorf("test argument is not bounded")
		}
		if runner == "go" && arg == "-run" {
			if i+1 == len(args) || len(args[i+1]) > 256 {
				return nil, fmt.Errorf("-run needs a bounded expression")
			}
			i++
			if _, err := regexp.Compile(args[i]); err != nil {
				return nil, fmt.Errorf("invalid -run expression")
			}
			out = append(out, "-run", args[i])
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return nil, fmt.Errorf("unsupported runner override %q", arg)
		}
		if runner == "go" {
			if !selectorPattern.MatchString(arg) || strings.Contains(strings.TrimSuffix(arg, "/..."), "..") {
				return nil, fmt.Errorf("Go selectors must stay checkout-relative")
			}
			base := strings.TrimSuffix(arg, "/...")
			target, err := filepath.EvalSymlinks(filepath.Join(root, base))
			if err != nil {
				return nil, err
			}
			rel, err := filepath.Rel(root, target)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
				return nil, fmt.Errorf("Go selector escapes the checkout")
			}
		} else {
			clean, err := relativeInput(arg)
			if err != nil {
				return nil, err
			}
			if strings.ContainsAny(clean, "*?[];|") {
				return nil, fmt.Errorf("Vitest accepts explicit relative test-file filters")
			}
			path := filepath.Join(root, filepath.FromSlash(clean))
			resolved, err := filepath.EvalSymlinks(path)
			if err != nil || resolved != path {
				return nil, fmt.Errorf("Vitest selectors must be existing checkout files without symlinks")
			}
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() {
				return nil, fmt.Errorf("Vitest selectors must be regular test files")
			}
			arg = clean
		}
		out = append(out, arg)
	}
	if runner == "go" && len(out) == 0 {
		out = []string{"./..."}
	}
	return out, nil
}

func controlledEnvironment(owned string) []string {
	return []string{"HOME=" + filepath.Join(owned, "home"), "TMPDIR=" + filepath.Join(owned, "tmp"), "TMP=" + filepath.Join(owned, "tmp"), "TEMP=" + filepath.Join(owned, "tmp"), "GOCACHE=" + filepath.Join(owned, "cache"), "GOMODCACHE=" + filepath.Join(owned, "modules"), "GOPATH=" + filepath.Join(owned, "gopath"), "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "CGO_ENABLED=0", "GOPROXY=off", "GOSUMDB=off", "GOFLAGS=", "LANG=C", "LC_ALL=C", "TZ=UTC", "CI=1", "NO_COLOR=1"}
}

func fileIdentity(path, role string) (Executable, error) {
	if !filepath.IsAbs(path) {
		return Executable{}, fmt.Errorf("%s needs an explicit absolute path", role)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return Executable{}, err
	}
	f, _, err := openRegular(resolved, 256<<20)
	if err != nil {
		return Executable{}, err
	}
	defer f.Close()
	hash := sha256.New()
	if n, err := io.Copy(hash, io.LimitReader(f, 256<<20+1)); err != nil || n > 256<<20 {
		if err == nil {
			err = fmt.Errorf("%s identity grew beyond its byte bound", role)
		}
		return Executable{}, err
	}
	return Executable{Role: role, Path: resolved, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

func executableIdentity(path, role string) (Executable, error) {
	identity, err := fileIdentity(path, role)
	if err != nil {
		return identity, err
	}
	f, err := os.Open(identity.Path)
	if err != nil {
		return identity, err
	}
	defer f.Close()
	var header [2]byte
	if _, err = io.ReadFull(f, header[:]); err != nil {
		return identity, err
	}
	if string(header[:]) == "#!" {
		return identity, fmt.Errorf("%s shell wrappers are unsupported", role)
	}
	return identity, nil
}

func probe(parent context.Context, program string, args, env []string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Env = env
	cmd.WaitDelay = 200 * time.Millisecond
	out := boundedBuffer{limit: 4096}
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if err := prepareProcess(cmd); err != nil {
		return "", err
	}
	err := cmd.Run()
	finishProcess(cmd)
	if err != nil || out.truncated {
		return "", fmt.Errorf("version probe failed")
	}
	return strings.TrimSpace(out.String()), nil
}

func readBounded(path string, limit int) ([]byte, error) {
	f, _, err := openRegular(path, int64(limit))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit {
		return nil, fmt.Errorf("structured report exceeded its byte bound")
	}
	return raw, nil
}

type boundedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	space := b.limit - b.buf.Len()
	if len(p) > space {
		b.truncated = true
		p = p[:space]
	}
	_, _ = b.buf.Write(p)
	return n, nil
}
func (b *boundedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *boundedBuffer) String() string { return b.buf.String() }
