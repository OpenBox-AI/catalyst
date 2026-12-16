package providerruntime

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:embed manifests/*.json
var manifests embed.FS

const Directory = "provider-runtimes"

type Manifest struct {
	Schema    int               `json:"schema_version"`
	Target    string            `json:"target"`
	Providers map[string]Record `json:"providers"`
}

type Source struct {
	URL          string   `json:"url"`
	SHA256       string   `json:"sha256"`
	Size         int64    `json:"size"`
	Format       string   `json:"format"`
	AllowedHosts []string `json:"allowed_hosts"`
	MacOSTeam    string   `json:"macos_team"`
	// WindowsPublisher is the Authenticode signer's common name that an
	// install of the developer's must carry on Windows (see VerifyExecutable).
	WindowsPublisher string `json:"windows_publisher"`
}

type Record struct {
	Entrypoint string            `json:"entrypoint"`
	Version    string            `json:"version"`
	Files      map[string]string `json:"files"`
	Source     Source            `json:"source"`
}

func Target(goos, goarch string) string {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[goarch]
	os := map[string]string{"darwin": "apple-darwin", "windows": "pc-windows-msvc"}[goos]
	if arch == "" || os == "" {
		return ""
	}
	return arch + "-" + os
}

func Load(target, pin string) (Manifest, error) {
	data, err := manifests.ReadFile("manifests/" + target + ".json")
	digest := sha256.Sum256(data)
	if err != nil || hex.EncodeToString(digest[:]) != pin {
		return Manifest{}, errors.New("OpenBox couldn't verify its list of agent downloads")
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil || m.Schema != 2 || m.Target != target || len(m.Providers) != 3 {
		return Manifest{}, errors.New("OpenBox has an invalid list of agent downloads")
	}
	for _, name := range []string{"claude", "codex", "muse"} {
		rec, ok := m.Providers[name]
		if !ok || !validRecord(target, name, rec) {
			return Manifest{}, fmt.Errorf("OpenBox has an invalid download for %s", name)
		}
	}
	return m, nil
}

func Binary(provider string) string {
	if provider == "claude-code" {
		return "claude"
	}
	return provider
}

func validRecord(target, name string, rec Record) bool {
	entry := name + "/" + name
	format := "binary"
	if name == "codex" {
		entry = "codex/bin/codex"
		format = "tar.gz"
	}
	if windowsTarget(target) {
		entry += ".exe"
		if !validPublisher(rec.Source.WindowsPublisher) {
			return false
		}
	} else if rec.Source.MacOSTeam == "" && name != "muse" || rec.Source.WindowsPublisher != "" {
		return false
	}
	if !safeComponent(rec.Version) || rec.Entrypoint != entry || !validDigest(rec.Files[entry]) ||
		rec.Source.Format != format || rec.Source.Size <= 0 || rec.Source.Size > 1<<40 ||
		!validDigest(rec.Source.SHA256) || len(rec.Source.AllowedHosts) == 0 {
		return false
	}
	for name, hash := range rec.Files {
		if !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || !validDigest(hash) {
			return false
		}
	}
	return true
}

// validPublisher is a certificate common name: printable and short.
func validPublisher(s string) bool {
	if s == "" || len(s) > 128 || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func safeComponent(s string) bool {
	return s != "" && s != "." && filepath.IsLocal(s) && !strings.ContainsAny(s, "/\\:")
}

func validDigest(s string) bool {
	_, err := hex.DecodeString(s)
	return len(s) == sha256.Size*2 && err == nil && s == strings.ToLower(s)
}

// directory resolves the parent of home once (macOS temp directories commonly
// have a system-provided alias), then checks each managed component separately.
func directory(home string, create bool, parts ...string) (string, error) {
	if !filepath.IsAbs(home) {
		return "", errors.New("OpenBox home must be an absolute path")
	}
	home = filepath.Clean(home)
	parent, err := filepath.EvalSymlinks(filepath.Dir(home))
	if err != nil {
		return "", err
	}
	dir := parent
	for _, part := range append([]string{filepath.Base(home), Directory}, parts...) {
		if !safeComponent(part) {
			return "", errors.New("invalid agent installation folder")
		}
		dir = filepath.Join(dir, part)
		if create {
			if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
		}
		if err := checkDirectory(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func checkDirectory(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 || reparsePoint(fi) {
		return errors.New("agent installation folder is not an ordinary directory")
	}
	return nil
}

// Verify verifies the payload inventory before a managed binary can run.
func Verify(dir string, rec Record, verifyFiles bool) (string, error) {
	failure := errors.New("OpenBox couldn't verify the installed agent. Repair it in OpenBox Desktop")
	if err := checkDirectory(dir); err != nil {
		return "", failure
	}
	entrypoint := filepath.Join(dir, filepath.FromSlash(rec.Entrypoint))
	current := dir
	for _, component := range strings.Split(filepath.ToSlash(filepath.Dir(rec.Entrypoint)), "/") {
		current = filepath.Join(current, component)
		if err := checkDirectory(current); err != nil {
			return "", failure
		}
	}
	info, err := os.Lstat(entrypoint)
	if err != nil || !info.Mode().IsRegular() || reparsePoint(info) || !isExecutable(info) {
		return "", failure
	}
	if !verifyFiles {
		return entrypoint, nil
	}
	files := 0
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil || reparsePoint(info) {
			return failure
		}
		if d.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return failure
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		want := rec.Files[filepath.ToSlash(rel)]
		if want == "" {
			return failure
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		h := sha256.New()
		if _, err := io.Copy(h, file); err != nil || hex.EncodeToString(h.Sum(nil)) != want {
			return failure
		}
		files++
		return nil
	})
	if err != nil || files != len(rec.Files) {
		return "", failure
	}
	return entrypoint, nil
}

func Resolve(home, target, name string, rec Record, verifyFiles bool) (string, error) {
	dir, err := directory(home, false, target, name, rec.Version)
	if err != nil {
		return "", err
	}
	return Verify(dir, rec, verifyFiles)
}
