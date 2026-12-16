// Package datatransfer encodes and verifies encrypted OpenBox backups.
package datatransfer

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"

	"filippo.io/age"
)

const (
	ArchiveVersion = 1

	archiveManifestName  = "manifest.json"
	archiveWorkFactor    = 18
	maxArchiveAgeHeader  = 4 << 10
	maxArchiveTarHeader  = 8 << 10
	maxArchiveManifest   = 16 << 20
	maxArchiveEntries    = 100_000
	maxArchiveEntryBytes = 128 << 30
	maxArchiveBytes      = 256 << 30
	tarBlockSize         = 512
)

var (
	ErrInvalidArchive      = errors.New("invalid backup archive")
	ErrIncompatibleArchive = errors.New("unsupported backup archive version")
	ErrArchivePassphrase   = errors.New("could not unlock backup archive")
)

// Manifest describes the authenticated files and structured data owned by the
// backup caller. Version and Entries are written by WriteArchive.
type Manifest struct {
	Version  int             `json:"version"`
	Entries  []Entry         `json:"entries"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

// Entry describes one regular file at a relative, slash-delimited archive path.
type Entry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// WriteArchive writes a versioned tar stream encrypted with age and a single
// scrypt passphrase recipient. files maps archive paths to private staged
// regular files. The caller publishes dst only after WriteArchive succeeds.
func WriteArchive(ctx context.Context, dst io.Writer, passphrase string, manifest Manifest, files map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if manifest.Version != 0 && manifest.Version != ArchiveVersion {
		return ErrIncompatibleArchive
	}
	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return ErrArchivePassphrase
	}
	recipient.SetWorkFactor(archiveWorkFactor)

	manifest.Version = ArchiveVersion
	manifest.Entries, err = inventoryArchiveFiles(ctx, files)
	if err != nil {
		return err
	}
	if len(manifest.Metadata) > maxArchiveManifest {
		return fmt.Errorf("%w: archive metadata exceeds the manifest size limit", ErrInvalidArchive)
	}
	encoded, err := json.Marshal(manifest)
	if err != nil || len(encoded) > maxArchiveManifest {
		return fmt.Errorf("%w: could not encode the bounded manifest", ErrInvalidArchive)
	}

	ciphertext, err := age.Encrypt(archiveContextWriter{ctx, dst}, recipient)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(ciphertext)
	if err := tw.WriteHeader(archiveFileHeader(archiveManifestName, int64(len(encoded)))); err != nil {
		return err
	}
	if _, err := tw.Write(encoded); err != nil {
		return err
	}
	for _, entry := range manifest.Entries {
		if err := tw.WriteHeader(archiveFileHeader(entry.Path, entry.Size)); err != nil {
			return fmt.Errorf("archive %q: %w", entry.Path, err)
		}
		sum, err := copyArchiveSource(ctx, tw, files[entry.Path], entry.Size)
		if err != nil {
			return fmt.Errorf("archive %q: %w", entry.Path, err)
		}
		if sum != entry.SHA256 {
			return fmt.Errorf("archive %q: source changed during packaging", entry.Path)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := ciphertext.Close(); err != nil {
		return err
	}
	return ctx.Err()
}

func inventoryArchiveFiles(ctx context.Context, files map[string]string) ([]Entry, error) {
	if len(files) > maxArchiveEntries {
		return nil, fmt.Errorf("%w: too many files", ErrInvalidArchive)
	}
	paths := make([]string, 0, len(files))
	for name := range files {
		paths = append(paths, name)
	}
	slices.Sort(paths)
	entries := make([]Entry, 0, len(paths))
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := os.Lstat(files[name])
		if err != nil {
			return nil, fmt.Errorf("inventory %q: %w", name, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("inventory %q: source is not a regular file", name)
		}
		entries = append(entries, Entry{Path: name, Size: info.Size()})
	}
	if err := validateArchiveEntries(entries, false); err != nil {
		return nil, err
	}
	for i := range entries {
		entry := &entries[i]
		sum, err := copyArchiveSource(ctx, io.Discard, files[entry.Path], entry.Size)
		if err != nil {
			return nil, fmt.Errorf("inventory %q: %w", entry.Path, err)
		}
		entry.SHA256 = sum
	}
	return entries, nil
}

func archiveFileHeader(name string, size int64) *tar.Header {
	return &tar.Header{Name: name, Typeflag: tar.TypeReg, Size: size, Mode: 0o600, Format: tar.FormatPAX}
}

func copyArchiveSource(ctx context.Context, dst io.Writer, path string, size int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return "", errors.New("source changed during packaging")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, opened) || opened.Size() != size {
		return "", errors.New("source changed during packaging")
	}
	r := archiveContextReader{ctx, file}
	sum, err := copyArchiveContent(dst, r, size)
	if err != nil {
		return "", err
	}
	if err := requireArchiveEOF(r); err != nil {
		return "", fmt.Errorf("source changed or became unreadable during packaging: %w", err)
	}
	return sum, ctx.Err()
}

func copyArchiveContent(dst io.Writer, src io.Reader, size int64) (string, error) {
	hash := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(dst, hash), src, size); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func requireArchiveEOF(src io.Reader) error {
	var extra [1]byte
	_, err := io.ReadFull(src, extra[:])
	switch err {
	case io.EOF:
		return nil
	case nil:
		return errors.New("stream did not end")
	default:
		return err
	}
}

type archiveContextReader struct {
	ctx context.Context
	src io.Reader
}

func (r archiveContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

type archiveContextWriter struct {
	ctx context.Context
	dst io.Writer
}

func (w archiveContextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.dst.Write(p)
}
