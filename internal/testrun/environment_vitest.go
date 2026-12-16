package testrun

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

var dependencyNamePattern = regexp.MustCompile(`^(?:@[a-zA-Z0-9_.-]+/)?[a-zA-Z0-9_.-]+$`)

type nodePackage struct {
	Name                 string            `json:"name"`
	Version              string            `json:"version"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	PeerDependencies     map[string]string `json:"peerDependencies"`
	PeerDependenciesMeta map[string]struct {
		Optional bool `json:"optional"`
	} `json:"peerDependenciesMeta"`
	OS  []string `json:"os"`
	CPU []string `json:"cpu"`
}

func readRootJSON(root *inputRoot, name string, target any) ([]byte, error) {
	f, _, err := root.OpenRegular(filepath.FromSlash(name), MaxInputFileBytes)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxInputFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > MaxInputFileBytes {
		return nil, fmt.Errorf("dependency metadata exceeds its byte bound")
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return nil, err
	}
	return raw, nil
}

func dependencyPlatformAllowed(values []string, current string) bool {
	positive := false
	matched := false
	for _, value := range values {
		if value == "!"+current {
			return false
		}
		if !strings.HasPrefix(value, "!") {
			positive = true
			if value == current || value == "any" {
				matched = true
			}
		}
	}
	return !positive || matched
}

func captureVitestEnvironment(ctx context.Context, o Options, owned, workdir string, node, entry Executable) (string, string, []FileDigest, error) {
	modules := filepath.Dir(filepath.Dir(entry.Path))
	if filepath.Base(modules) != "node_modules" || filepath.Base(filepath.Dir(entry.Path)) != "vitest" {
		return "", "", nil, fmt.Errorf("Vitest capture requires a regular npm node_modules installation")
	}
	source := filepath.Dir(modules)
	root, err := openInputRoot(source)
	if err != nil {
		return "", "", nil, err
	}
	defer root.Close()
	var lock struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Version string `json:"version"`
			Link    bool   `json:"link"`
		} `json:"packages"`
	}
	lockRaw, err := readRootJSON(root, "package-lock.json", &lock)
	if err != nil || lock.LockfileVersion != 3 {
		return "", "", nil, fmt.Errorf("Vitest capture requires npm lockfile version 3")
	}
	var project nodePackage
	projectRaw, err := readBounded(filepath.Join(workdir, "package.json"), MaxInputFileBytes)
	if err != nil {
		return "", "", nil, err
	}
	if json.Unmarshal(projectRaw, &project) != nil {
		return "", "", nil, fmt.Errorf("invalid captured project package manifest")
	}
	type pending struct {
		from, name string
		optional   bool
	}
	queue := []pending{{from: ".", name: "vitest"}}
	for name := range project.Dependencies {
		queue = append(queue, pending{from: ".", name: name})
	}
	for name := range project.DevDependencies {
		queue = append(queue, pending{from: ".", name: name})
	}
	for name := range project.OptionalDependencies {
		queue = append(queue, pending{from: ".", name: name, optional: true})
	}
	seen := map[string]bool{}
	expected := map[string]string{"environment/package-lock.json": digest("", lockRaw).SHA256}
	c := newEnvironmentCapture(ctx, owned)
	if err := c.copy(root, "package-lock.json", filepath.Join("environment", "package-lock.json"), false); err != nil {
		return "", "", nil, err
	}
	for len(queue) > 0 {
		if err := ctx.Err(); err != nil {
			return "", "", nil, err
		}
		request := queue[0]
		queue = queue[1:]
		if !dependencyNamePattern.MatchString(request.name) || strings.Contains(request.name, "..") {
			return "", "", nil, fmt.Errorf("unsupported package dependency name")
		}
		var pkg nodePackage
		var raw []byte
		found := ""
		for at := request.from; ; at = filepath.Dir(at) {
			if filepath.Base(at) != "node_modules" {
				candidate := filepath.Join(at, "node_modules", filepath.FromSlash(request.name))
				raw, err = readRootJSON(root, filepath.Join(candidate, "package.json"), &pkg)
				if err == nil {
					found = candidate
					break
				}
				if !os.IsNotExist(err) {
					return "", "", nil, err
				}
			}
			if at == "." {
				break
			}
		}
		if found == "" {
			if request.optional {
				continue
			}
			return "", "", nil, fmt.Errorf("required dependency %q is unavailable", request.name)
		}
		if seen[found] {
			continue
		}
		arch := runtime.GOARCH
		if arch == "amd64" {
			arch = "x64"
		}
		platform := runtime.GOOS
		if platform == "windows" {
			platform = "win32"
		}
		if !dependencyPlatformAllowed(pkg.OS, platform) || !dependencyPlatformAllowed(pkg.CPU, arch) {
			if request.optional {
				continue
			}
			return "", "", nil, fmt.Errorf("required dependency does not match the host platform")
		}
		locked, ok := lock.Packages[filepath.ToSlash(found)]
		if !ok || locked.Link || locked.Version == "" || locked.Version != pkg.Version || pkg.Name != request.name {
			return "", "", nil, fmt.Errorf("installed dependency metadata does not match the npm lockfile")
		}
		seen[found] = true
		if len(seen) > 256 {
			return "", "", nil, fmt.Errorf("dependency closure exceeds 256 packages")
		}
		expected[filepath.ToSlash(filepath.Join(found, "package.json"))] = digest("", raw).SHA256
		if err := c.copy(root, found, found, false); err != nil {
			return "", "", nil, err
		}
		for name := range pkg.Dependencies {
			_, optional := pkg.OptionalDependencies[name]
			queue = append(queue, pending{from: found, name: name, optional: optional})
		}
		for name := range pkg.OptionalDependencies {
			queue = append(queue, pending{from: found, name: name, optional: true})
		}
		for name := range pkg.PeerDependencies {
			queue = append(queue, pending{from: found, name: name, optional: pkg.PeerDependenciesMeta[name].Optional})
		}
	}
	nodeRoot, err := openInputRoot(filepath.Dir(node.Path))
	if err != nil {
		return "", "", nil, err
	}
	err = c.copy(nodeRoot, filepath.Base(node.Path), filepath.Join("environment", "node"), false)
	nodeRoot.Close()
	if err != nil {
		return "", "", nil, err
	}
	expected["environment/node"] = node.SHA256
	expected["node_modules/vitest/vitest.mjs"] = entry.SHA256
	for _, record := range c.records {
		if want, ok := expected[record.Path]; ok && want != record.SHA256 {
			return "", "", nil, fmt.Errorf("dependency metadata or executable changed while being captured")
		}
	}
	return filepath.Join(owned, "environment", "node"), filepath.Join(owned, "node_modules", "vitest", "vitest.mjs"), c.sorted(), nil
}
