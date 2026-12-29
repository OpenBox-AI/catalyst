// Command release-notices writes the licence files that ship beside the CLI
// or, with -desktop, inside the desktop app: the client licence, the notice
// about the proprietary rules, and the licence texts of everything linked in.
// It reads the parts from the build, so the list cannot fall behind go.mod.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Every system and architecture the engine is released for.
var targets = []string{
	"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64",
}

// noticeFile matches a module's own licence, notice and patent files.
var noticeFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense|notice|patents)([._-].*)?$`)

// sourceFile excludes program files with such a name, such as license.go.
var sourceFile = regexp.MustCompile(`(?i)\.(go|rs|js|ts|json|html|py)$`)

func main() {
	log.SetFlags(0)
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: release-notices [-desktop RUST-TARGET] OUTPUT-DIRECTORY (from the repository root)")
	}
	triple := flag.String("desktop", "", "also cover the desktop app built for this Rust target")
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := write(flag.Arg(0), *triple); err != nil {
		log.Fatal("release-notices: ", err)
	}
}

func write(dir, triple string) error {
	parts, err := linked()
	if err != nil {
		return err
	}
	if triple != "" {
		app, err := desktopParts(triple)
		if err != nil {
			return err
		}
		parts = append(parts, app...)
	}
	var out bytes.Buffer
	if err := notices(&out, parts); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for from, to := range map[string]string{"LICENSE": "LICENSE", "LICENSES/RULES-NOTICE.md": "RULES-NOTICE.md"} {
		raw, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		// The files sit side by side in the archive, not in the repository's folders.
		text := strings.NewReplacer("(../third_party/atr/LICENSE)", "(THIRD-PARTY-NOTICES.txt)",
			"(../third_party/panguard/LICENSE)", "(THIRD-PARTY-NOTICES.txt)", "(../LICENSE)", "(LICENSE)").Replace(string(raw))
		if err := os.WriteFile(filepath.Join(dir, to), []byte(text), 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "THIRD-PARTY-NOTICES.txt"), out.Bytes(), 0o644)
}

// component is one third-party part. Its texts are the named files or, without
// any, the licence files in its folder.
type component struct {
	name, dir string
	files     []string
	// What the package says about itself. Used when it ships no licence text.
	declared, source string
}

func byName(a, b component) int { return strings.Compare(a.name, b.name) }

// linked lists the modules in the engine on any released system.
func linked() ([]component, error) {
	seen := map[string]string{}
	for _, target := range targets {
		system, arch, _ := strings.Cut(target, "/")
		cmd := exec.Command("go", "list", "-deps", "-f",
			"{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}\t{{.Dir}}{{end}}{{end}}", "./cmd/openbox")
		cmd.Env = append(os.Environ(), "GOOS="+system, "GOARCH="+arch, "CGO_ENABLED=0")
		cmd.Stderr = os.Stderr
		raw, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("list modules for %s: %w", target, err)
		}
		for line := range strings.Lines(string(raw)) {
			if name, dir, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t"); ok {
				seen[name] = dir
			}
		}
	}
	if len(seen) == 0 {
		return nil, errors.New("the build lists no modules")
	}
	list := make([]component, 0, len(seen))
	for name, dir := range seen {
		list = append(list, component{name: name, dir: dir})
	}
	slices.SortFunc(list, byName)
	return list, nil
}

// notices writes each distinct text once, under the names of everything it covers.
func notices(w io.Writer, parts []component) error {
	covers := map[string][]string{}
	var order, bare []string
	add := func(name, path string) error {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		text := strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
		if text == "" {
			return fmt.Errorf("%s is empty", path)
		}
		if covers[text] == nil {
			order = append(order, text)
		}
		if !slices.Contains(covers[text], name) {
			covers[text] = append(covers[text], name)
		}
		return nil
	}
	parts = append([]component{
		{name: "Agent Threat Rules", files: []string{"third_party/atr/LICENSE"}},
		{name: "PanGuard", files: []string{"third_party/panguard/LICENSE"}},
		{name: "Exact checks and the Catalyst proof engine", files: []string{"LICENSES/THIRD-PARTY-GO.md"}},
	}, parts...)
	for _, c := range parts {
		for _, path := range c.files {
			if err := add(c.name, path); err != nil {
				return err
			}
		}
		if len(c.files) > 0 {
			continue
		}
		entries, err := os.ReadDir(c.dir)
		if err != nil {
			return fmt.Errorf("%s: %w", c.name, err)
		}
		found := false
		for _, e := range entries {
			if !e.Type().IsRegular() || !noticeFile.MatchString(e.Name()) || sourceFile.MatchString(e.Name()) {
				continue
			}
			if err := add(c.name+" ("+e.Name()+")", filepath.Join(c.dir, e.Name())); err != nil {
				return err
			}
			// A notice or patent grant alone is not a licence.
			lower := strings.ToLower(e.Name())
			found = found || !strings.HasPrefix(lower, "notice") && !strings.HasPrefix(lower, "patents")
		}
		if found {
			continue
		}
		if c.declared == "" {
			return fmt.Errorf("%s has no licence file and declares no licence; add it by hand before releasing", c.name)
		}
		bare = append(bare, strings.TrimSpace(c.name+": "+c.declared+" "+c.source))
	}
	rule := strings.Repeat("=", 80)
	fmt.Fprintf(w, "Third-party notices for OpenBox Catalyst\n\n"+
		"Catalyst includes the components below. Each text applies to the names above it.\n"+
		"Source code for each Go module is at its import path, in the version shown.\n"+
		"Source code for each crate is at https://crates.io, in the version shown.\n")
	for _, text := range order {
		fmt.Fprintf(w, "\n%s\n%s\n%s\n\n%s\n", rule, strings.Join(covers[text], "\n"), rule, text)
	}
	if len(bare) > 0 {
		slices.Sort(bare)
		fmt.Fprintf(w, "\n%s\nThese packages ship no licence text. Each line shows the licence the package declares.\n%s\n\n%s\n",
			rule, rule, strings.Join(slices.Compact(bare), "\n"))
	}
	return nil
}
