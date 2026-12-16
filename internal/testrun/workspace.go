package testrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func relativeInput(name string) (string, error) {
	if name == "" || len(name) > 1024 || filepath.IsAbs(name) || strings.ContainsAny(name, "\\\x00\r\n") {
		return "", fmt.Errorf("input must be a bounded relative file")
	}
	clean := filepath.ToSlash(filepath.Clean(name))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("input escapes the checkout")
	}
	for _, part := range strings.Split(clean, "/") {
		if part == ".git" || part == "node_modules" || strings.HasPrefix(part, ".env") || part == ".npmrc" || part == ".netrc" || part == "id_rsa" || part == "id_ed25519" || strings.HasSuffix(part, ".pem") || strings.HasSuffix(part, ".key") {
			return "", fmt.Errorf("input %q is not eligible for workspace capture", clean)
		}
	}
	return clean, nil
}

func selectedInputs(inputs []string) ([]string, error) {
	if len(inputs) > MaxInputs {
		return nil, fmt.Errorf("too many explicit inputs (maximum %d)", MaxInputs)
	}
	names := make([]string, 0, len(inputs))
	for _, name := range inputs {
		clean, err := relativeInput(name)
		if err != nil {
			return nil, err
		}
		names = append(names, clean)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

func readInput(ctx context.Context, root, name string) ([]byte, os.FileMode, error) {
	pinned, err := openInputRoot(root)
	if err != nil {
		return nil, 0, err
	}
	defer pinned.Close()
	return readPinnedInput(ctx, pinned, name)
}

func readPinnedInput(ctx context.Context, root *inputRoot, name string) ([]byte, os.FileMode, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	name, err := relativeInput(name)
	if err != nil {
		return nil, 0, err
	}
	f, info, err := root.OpenRegular(filepath.FromSlash(name), MaxInputFileBytes)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxInputFileBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(raw) > MaxInputFileBytes {
		return nil, 0, fmt.Errorf("input %q exceeded its byte bound", name)
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	return raw, info.Mode(), nil
}

func openRegular(path string, limit int64) (*os.File, os.FileInfo, error) {
	root, err := openInputRoot(filepath.Dir(path))
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	return root.OpenRegular(filepath.Base(path), limit)
}

func digest(path string, raw []byte) FileDigest {
	sum := sha256.Sum256(raw)
	return FileDigest{Path: path, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(raw))}
}

func manifest(ctx context.Context, root string, names []string, copyTo string) ([]FileDigest, error) {
	pinned, err := openInputRoot(root)
	if err != nil {
		return nil, err
	}
	defer pinned.Close()
	out := make([]FileDigest, 0, len(names))
	total := 0
	for _, name := range names {
		raw, mode, err := readPinnedInput(ctx, pinned, name)
		if err != nil {
			return nil, err
		}
		total += len(raw)
		if total > MaxInputBytes {
			return nil, fmt.Errorf("selected inputs exceed %d bytes", MaxInputBytes)
		}
		out = append(out, digest(name, raw))
		if copyTo != "" {
			path := filepath.Join(copyTo, filepath.FromSlash(name))
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return nil, err
			}
			permission := os.FileMode(0600)
			if mode.Perm()&0100 != 0 {
				permission = 0700
			}
			if err := os.WriteFile(path, raw, permission); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func capturedNames(ctx context.Context, root string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pinned, err := openInputRoot(root)
	if err != nil {
		return nil, err
	}
	defer pinned.Close()
	var names []string
	remaining := MaxInputs * 4
	var walk func(string) error
	walk = func(dir string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		f, err := pinned.OpenDirectory(dir)
		if err != nil {
			return err
		}
		entries, err := f.ReadDir(remaining + 1)
		_ = f.Close()
		if err != nil && err != io.EOF {
			return err
		}
		remaining -= len(entries)
		if remaining < 0 {
			return fmt.Errorf("captured workspace grew beyond its traversal bound")
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			path := filepath.Join(dir, entry.Name())
			clean, err := relativeInput(filepath.ToSlash(path))
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if err := walk(path); err != nil {
					return err
				}
				continue
			}
			names = append(names, clean)
			if len(names) > MaxInputs {
				return fmt.Errorf("captured workspace grew beyond its file bound")
			}
		}
		return nil
	}
	err = walk(".")
	slices.Sort(names)
	return names, err
}
