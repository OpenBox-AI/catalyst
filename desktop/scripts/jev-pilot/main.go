// Command jev-pilot observes a development scorer build in an isolated store.
// Run from the repository root through sidecar.sh. Never adopt a bundle.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/storage"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "jev-pilot:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	root := os.Getenv("OPENBOX_JEV_PILOT_ROOT")
	if len(args) != 1 || !filepath.IsAbs(root) || os.Getenv("OPENBOX_RELEASE_BUILD") == "1" {
		return errors.New("requires an absolute pilot root and a self-built development bundle")
	}
	target := "darwin"
	var arch string
	switch args[0] {
	case "aarch64-apple-darwin":
		arch = "arm64"
	case "x86_64-apple-darwin":
		arch = "amd64"
	case "aarch64-pc-windows-msvc":
		target, arch = "windows", "arm64"
	case "x86_64-pc-windows-msvc":
		target, arch = "windows", "amd64"
	default:
		return errors.New("unsupported development target")
	}
	gpu := os.Getenv("OPENBOX_JEV_GPU")
	if gpu != "0" && gpu != "1" {
		return errors.New("sidecar must resolve the GPU selection")
	}
	if expected := os.Getenv("OPENBOX_JEV_INPUT_PINS"); expected != "" {
		return reuse(root, args[0], target, arch, gpu, expected)
	}
	if os.Getenv("OPENBOX_JEV_BUNDLE_DIR") != "" {
		return errors.New("cannot adopt an existing bundle")
	}
	w, err := start(root)
	if err != nil {
		return err
	}
	build := exec.Command("bash", "desktop/scripts/build-jev-scorer.sh", args[0], w.Dir)
	// Force pipes so Run also waits for inherited descriptors to close.
	build.Stdout = struct{ io.Writer }{os.Stderr}
	build.Stderr = build.Stdout
	if err := build.Run(); err != nil {
		return errors.Join(err, w.Cancel())
	}
	return stage(w, target, arch, "desktop/src-tauri/resources/jev-bundle", gpu == "1")
}

func start(root string) (*storage.Writer, error) {
	if !storage.Supported {
		return nil, storage.ErrUnsupported
	}
	// Never read the developer's OPENBOX_HOME or inherit a shared scratch base.
	dir, err := os.MkdirTemp(root, "jev-pilot-")
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(os.Stderr, "jev-pilot: retained development state in", dir)
	s := storage.Open(filepath.Join(dir, "home"))
	s.ScratchBase = filepath.Join(dir, "scratch")
	const provider, session = "jev-development", "packaging"
	if _, _, err := s.Begin(provider, session, "", ""); err != nil {
		return nil, err
	}
	return s.StartOperation(provider, session)
}

func stage(w *storage.Writer, target, arch, dest string, gpu bool) error {
	cmd := exec.Command("bash", "desktop/scripts/stage-jev-resources.sh", target, arch, dest)
	cmd.Env = append(os.Environ(), "OPENBOX_JEV_BUNDLE_DIR="+w.Dir)
	cmd.Stderr = struct{ io.Writer }{os.Stderr}
	hashes, err := cmd.Output()
	if err != nil {
		return errors.Join(err, w.Cancel())
	}
	names := []string{"openbox-jev"}
	if gpu {
		names = append(names, "openbox-jev-gpu")
	}
	if target == "windows" {
		for i := range names {
			names[i] += ".exe"
		}
	}
	if len(strings.Fields(string(hashes))) != len(names) {
		return errors.Join(errors.New("incomplete scorer handoff"), w.Cancel())
	}
	if _, err := os.Stdout.Write(hashes); err != nil {
		return errors.Join(err, w.Cancel())
	}
	return w.Close(names)
}

// Reuse is opt-in for a private development pilot. Verify the staged copy
// against independent pins before allowing the sidecar to link those bytes.
func reuse(root, triple, target, arch, gpu, expected string) error {
	names := []string{"openbox-jev"}
	if gpu == "1" {
		names = append(names, "openbox-jev-gpu")
	}
	digests := strings.Split(expected, ",")
	if len(digests) != len(names) {
		return errors.New("expected one trusted SHA-256 per scorer, CPU first")
	}
	pins := map[string]string{}
	for i, name := range names {
		if target == "windows" {
			name += ".exe"
		}
		pins[name] = digests[i]
	}
	source := os.Getenv("OPENBOX_JEV_BUNDLE_DIR")
	if source != "" {
		var err error
		source, err = filepath.EvalSymlinks(source)
		if err != nil {
			return err
		}
	}
	store := storage.Open(filepath.Join(root, "home"))
	return store.WithVerifiedInput("jev-scorers/v1/"+triple+"/gpu="+gpu, pins, source, func(dir string) error {
		cmd := exec.Command("bash", "desktop/scripts/stage-jev-resources.sh", target, arch, "desktop/src-tauri/resources/jev-bundle")
		cmd.Env = append(os.Environ(), "OPENBOX_JEV_BUNDLE_DIR="+dir)
		cmd.Stderr = os.Stderr
		hashes, err := cmd.Output()
		if err != nil {
			return err
		}
		if strings.Join(strings.Fields(string(hashes)), ",") != expected {
			return errors.New("staged Jev digest mismatch")
		}
		_, err = os.Stdout.Write(hashes)
		return err
	})
}
