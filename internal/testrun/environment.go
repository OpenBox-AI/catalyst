package testrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

type environmentCapture struct {
	ctx     context.Context
	owned   string
	records []FileDigest
	seen    map[string]bool
	total   int64
	entries int
	inspect bool
}

func newEnvironmentCapture(ctx context.Context, owned string) *environmentCapture {
	return &environmentCapture{ctx: ctx, owned: owned, seen: map[string]bool{}}
}

func (c *environmentCapture) copy(root *inputRoot, source, target string, toolchain bool) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	c.entries++
	if c.entries > MaxEnvironmentFiles*4 {
		return fmt.Errorf("environment traversal exceeded its entry bound")
	}
	base := filepath.Base(source)
	if toolchain && (base == "testdata" || strings.HasSuffix(base, "_test.go")) {
		return nil
	}
	// These public certificate fixtures are used only by x509/platform_test.go.
	// They are not compiler/runtime inputs, and no other PEM path is permitted.
	if toolchain && (filepath.ToSlash(source) == "src/crypto/x509/platform_root_key.pem" || filepath.ToSlash(source) == "src/crypto/x509/platform_root_cert.pem") {
		return nil
	}
	if !c.inspect && (base == ".git" || strings.HasPrefix(base, ".env") || base == ".npmrc" || base == ".netrc" || base == "id_rsa" || base == "id_ed25519" || strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key")) {
		return fmt.Errorf("dependency tree contains an ineligible sensitive path")
	}
	if dir, err := root.OpenDirectory(source); err == nil {
		defer dir.Close()
		for {
			entries, readErr := dir.ReadDir(64)
			if readErr != nil && readErr != io.EOF {
				return readErr
			}
			for _, entry := range entries {
				// Nested installations are captured only after dependency resolution.
				if !toolchain && !c.inspect && entry.Name() == "node_modules" {
					continue
				}
				if err := c.copy(root, filepath.Join(source, entry.Name()), filepath.Join(target, entry.Name()), toolchain); err != nil {
					return err
				}
			}
			if readErr == io.EOF {
				return nil
			}
		}
	}
	key := filepath.ToSlash(target)
	if c.seen[key] {
		return nil
	}
	if len(c.records) >= MaxEnvironmentFiles {
		return fmt.Errorf("environment exceeded its file bound")
	}
	f, info, err := root.OpenRegular(source, MaxEnvironmentFileBytes)
	if err != nil {
		return err
	}
	defer f.Close()
	hash := sha256.New()
	var destination *os.File
	var writer io.Writer = hash
	if !c.inspect {
		path := filepath.Join(c.owned, target)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		permission := os.FileMode(0600)
		if info.Mode().Perm()&0100 != 0 {
			permission = 0700
		}
		destination, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, permission)
		if err != nil {
			return err
		}
		writer = io.MultiWriter(destination, hash)
	}
	limit := min(int64(MaxEnvironmentFileBytes), int64(MaxEnvironmentBytes)-c.total)
	n, err := io.Copy(writer, io.LimitReader(contextReader{c.ctx, f}, limit+1))
	if destination != nil {
		closeErr := destination.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return err
	}
	if n > limit {
		return fmt.Errorf("environment exceeded its byte bound")
	}
	c.total += n
	c.seen[key] = true
	c.records = append(c.records, FileDigest{Path: key, SHA256: hex.EncodeToString(hash.Sum(nil)), Bytes: n})
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func (c *environmentCapture) sorted() []FileDigest {
	slices.SortFunc(c.records, func(a, b FileDigest) int { return strings.Compare(a.Path, b.Path) })
	return c.records
}

func captureGoEnvironment(ctx context.Context, o Options, owned string, identity Executable) (string, []FileDigest, error) {
	if !filepath.IsAbs(o.GoRoot) {
		return "", nil, fmt.Errorf("Go capture requires an explicit absolute Go root")
	}
	source, err := filepath.EvalSymlinks(o.GoRoot)
	if err != nil {
		return "", nil, err
	}
	root, err := openInputRoot(source)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	c := newEnvironmentCapture(ctx, owned)
	for _, name := range []string{"bin/go", "pkg/tool/" + runtime.GOOS + "_" + runtime.GOARCH, "pkg/include", "src", "lib", "VERSION", "go.env"} {
		if err := c.copy(root, filepath.FromSlash(name), filepath.Join("environment", "go", filepath.FromSlash(name)), true); err != nil {
			return "", nil, err
		}
	}
	for _, record := range c.records {
		if record.Path == "environment/go/bin/go" && record.SHA256 != identity.SHA256 {
			return "", nil, fmt.Errorf("Go root binary does not match the pinned executable")
		}
	}
	return filepath.Join(owned, "environment", "go", "bin", "go"), c.sorted(), nil
}

func inspectEnvironment(ctx context.Context, owned string, profile string) ([]FileDigest, error) {
	root, err := openInputRoot(owned)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	c := newEnvironmentCapture(ctx, owned)
	c.inspect = true
	if err := c.copy(root, "environment", "environment", false); err != nil {
		return nil, err
	}
	if profile == "vitest-node-v1" {
		if err := c.copy(root, "node_modules", "node_modules", false); err != nil {
			return nil, err
		}
	}
	return c.sorted(), nil
}

func checkCapturedEnvironment(ctx context.Context, owned string, workspace *Workspace) {
	after, err := inspectEnvironment(ctx, owned, workspace.Profile)
	if err != nil {
		workspace.Assurance = "incomplete"
		workspace.Reasons = append(workspace.Reasons, "the after-run captured environment manifest is unavailable")
		return
	}
	workspace.EnvironmentChanged = !slices.Equal(workspace.Environment, after)
	if workspace.EnvironmentChanged {
		workspace.Assurance = "incomplete"
		workspace.Reasons = append(workspace.Reasons, "captured toolchain or dependency files changed during execution")
	}
}
