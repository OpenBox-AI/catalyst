package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// desktopParts lists what the desktop app adds to the engine for one Rust
// target: the scorer's C++ libraries, the interface's npm packages and the
// Rust crates of the app and, on macOS, of its approval helpers.
func desktopParts(triple string) ([]component, error) {
	parts := []component{{name: "Local scorer", files: []string{"desktop/native/jev-style/THIRD-PARTY.txt"}}}
	npm, err := npmParts("desktop")
	if err != nil {
		return nil, err
	}
	parts = append(parts, npm...)
	manifests := []string{"desktop/src-tauri/Cargo.toml"}
	if strings.HasSuffix(triple, "-apple-darwin") {
		manifests = append(manifests, "desktop/native/Cargo.toml")
	}
	for _, manifest := range manifests {
		cmd := exec.Command("cargo", "metadata", "--locked", "--format-version", "1",
			"--filter-platform", triple, "--manifest-path", manifest)
		cmd.Stderr = os.Stderr
		raw, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("list the crates of %s: %w", manifest, err)
		}
		crates, err := crateParts(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", manifest, err)
		}
		parts = append(parts, crates...)
	}
	return parts, nil
}

// npmParts reads the packages that are not only for development. Vite may
// drop unused ones from the app, so this can name more than it contains.
func npmParts(dir string) ([]component, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "package-lock.json"))
	if err != nil {
		return nil, err
	}
	var lock struct {
		Packages map[string]struct {
			Version, License           string
			Dev, DevOptional, Optional bool
		}
	}
	if err := json.Unmarshal(raw, &lock); err != nil {
		return nil, err
	}
	var parts []component
	for path, p := range lock.Packages {
		if path == "" || p.Dev || p.DevOptional {
			continue
		}
		at := filepath.Join(dir, filepath.FromSlash(path))
		if _, err := os.Stat(at); err != nil {
			if p.Optional {
				continue // made for another system
			}
			return nil, fmt.Errorf("%s is not installed; run npm ci in %s: %w", path, dir, err)
		}
		name := path[strings.LastIndex(path, "node_modules/")+len("node_modules/"):]
		parts = append(parts, component{name: "npm " + name + " " + p.Version, dir: at, declared: p.License,
			source: "https://www.npmjs.com/package/" + name})
	}
	slices.SortFunc(parts, byName)
	return parts, nil
}

// crateParts follows only the dependencies that are linked: not those of
// tests or build scripts. The root package is ours.
func crateParts(raw []byte) ([]component, error) {
	var meta struct {
		Packages []struct {
			ID, Name, Version, License, Repository string
			Manifest                               string `json:"manifest_path"`
		}
		Resolve struct {
			Root  string
			Nodes []struct {
				ID   string
				Deps []struct {
					Pkg   string
					Kinds []struct{ Kind *string } `json:"dep_kinds"`
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	deps := map[string][]string{}
	for _, n := range meta.Resolve.Nodes {
		for _, d := range n.Deps {
			for _, k := range d.Kinds {
				if k.Kind == nil {
					deps[n.ID] = append(deps[n.ID], d.Pkg)
					break
				}
			}
		}
	}
	linked := map[string]bool{}
	for queue := []string{meta.Resolve.Root}; len(queue) > 0; {
		id := queue[0]
		queue = queue[1:]
		if !linked[id] {
			linked[id] = true
			queue = append(queue, deps[id]...)
		}
	}
	var parts []component
	for _, p := range meta.Packages {
		if linked[p.ID] && p.ID != meta.Resolve.Root {
			parts = append(parts, component{name: "crate " + p.Name + " " + p.Version, dir: filepath.Dir(p.Manifest),
				declared: p.License, source: p.Repository})
		}
	}
	if len(parts) == 0 {
		return nil, errors.New("the build lists no crates")
	}
	slices.SortFunc(parts, byName)
	return parts, nil
}
