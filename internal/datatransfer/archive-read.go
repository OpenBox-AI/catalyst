package datatransfer

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"filippo.io/age"
)

// StagedArchive owns a private directory of fully verified plaintext files.
type StagedArchive struct {
	Manifest Manifest
	Dir      string

	ownedDir string
}

// Close removes the private staging directory. Callers must close the archive
// on every successful read, including after a later restore failure.
func (archive *StagedArchive) Close() error {
	return os.RemoveAll(archive.ownedDir)
}

// ReadArchive authenticates and validates the archive and extracts it into a
// new owner-only staging directory. allow is required and must reject entries
// outside the caller's product-level inventory. The caller owns the returned
// stage and receives it only after the whole encrypted stream is verified.
func ReadArchive(ctx context.Context, src io.Reader, passphrase, stagingParent string, allow func(Entry) bool) (_ *StagedArchive, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if allow == nil {
		return nil, errors.New("backup entry allowlist is required")
	}
	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, ErrArchivePassphrase
	}
	identity.SetMaxWorkFactor(archiveWorkFactor)
	// Bound reads during age header parsing and nonce retrieval. The payload
	// reader retains its buffered input and uses the same source afterward.
	source := &io.LimitedReader{R: archiveContextReader{ctx, src}, N: maxArchiveAgeHeader}
	plain, err := age.Decrypt(source, identity)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, ErrArchivePassphrase
	}
	// Leave room for tar framing and age's authenticated ciphertext overhead.
	source.N = maxEncryptedArchiveBytes
	reader := archiveContextReader{ctx, plain}
	manifest, err := readArchiveManifest(reader)
	if err != nil {
		return nil, archiveReadError(ctx, err)
	}
	for _, entry := range manifest.Entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !allow(entry) {
			return nil, fmt.Errorf("%w: manifest includes an entry outside the backup inventory", ErrInvalidArchive)
		}
	}

	dir, err := TempPrivateDir(stagingParent, ".openbox-restore-")
	if err != nil {
		return nil, fmt.Errorf("create private backup stage: %w", err)
	}
	stage := &StagedArchive{Manifest: manifest, Dir: dir, ownedDir: dir}
	defer func() {
		if err != nil {
			err = errors.Join(err, stage.Close())
		}
	}()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	for _, entry := range manifest.Entries {
		if err := stageArchiveEntry(reader, root, entry); err != nil {
			return nil, archiveReadError(ctx, err)
		}
	}
	if err := requireArchiveZeros(reader, 2*tarBlockSize); err != nil {
		return nil, archiveReadError(ctx, err)
	}
	// Read through age's EOF to verify the final authenticated frame and
	// reject any extra ciphertext or plaintext after the tar terminator.
	if err := requireArchiveEOF(reader); err != nil || source.N == 0 {
		return nil, archiveReadError(ctx, fmt.Errorf("%w: archive stream did not finish cleanly", ErrInvalidArchive))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return stage, nil
}

func readArchiveManifest(src io.Reader) (Manifest, error) {
	header, err := readArchiveHeader(src)
	if err != nil {
		return Manifest{}, err
	}
	if header.Name != archiveManifestName || header.Size < 1 || header.Size > maxArchiveManifest {
		return Manifest{}, fmt.Errorf("%w: missing or oversized manifest", ErrInvalidArchive)
	}
	encoded := make([]byte, header.Size)
	if _, err := io.ReadFull(src, encoded); err != nil {
		return Manifest{}, fmt.Errorf("%w: unreadable manifest", ErrInvalidArchive)
	}
	if err := requireArchiveZeros(src, archivePadding(header.Size)); err != nil {
		return Manifest{}, err
	}
	var envelope struct {
		Version  int                    `json:"version"`
		Entries  archiveManifestEntries `json:"entries"`
		Metadata json.RawMessage        `json:"metadata,omitempty"`
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&envelope); err != nil {
		return Manifest{}, fmt.Errorf("%w: malformed manifest", ErrInvalidArchive)
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return Manifest{}, fmt.Errorf("%w: extra manifest data", ErrInvalidArchive)
	}
	if envelope.Version != ArchiveVersion {
		return Manifest{}, ErrIncompatibleArchive
	}
	if envelope.Entries == nil {
		return Manifest{}, fmt.Errorf("%w: missing file inventory", ErrInvalidArchive)
	}
	manifest := Manifest{Version: envelope.Version, Entries: envelope.Entries, Metadata: envelope.Metadata}
	if err := validateArchiveEntries(manifest.Entries, true); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// Decode entries incrementally so a malformed manifest with millions of
// tiny records stops at the supported count before allocating for all of them.
type archiveManifestEntries []Entry

func (entries *archiveManifestEntries) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	token, err := decoder.Token()
	if err != nil || token != json.Delim('[') {
		return errors.New("file inventory must be an array")
	}
	*entries = make([]Entry, 0)
	for decoder.More() {
		if len(*entries) == maxArchiveEntries {
			return errors.New("too many files")
		}
		var entry Entry
		if err := decoder.Decode(&entry); err != nil {
			return err
		}
		*entries = append(*entries, entry)
	}
	_, err = decoder.Token()
	return err
}

func readArchiveHeader(src io.Reader) (*tar.Header, error) {
	// tar.Reader may consume PAX records while reading a physical header.
	// Limit each header before it can walk an arbitrarily large preamble.
	bounded := io.LimitReader(src, maxArchiveTarHeader)
	header, err := tar.NewReader(bounded).Next()
	if err != nil || header.Typeflag != tar.TypeReg || header.Linkname != "" ||
		(header.Format != tar.FormatUSTAR && header.Format != tar.FormatPAX) {
		return nil, fmt.Errorf("%w: expected a regular tar member", ErrInvalidArchive)
	}
	for key := range header.PAXRecords {
		if key != "path" && key != "size" {
			return nil, fmt.Errorf("%w: unexpected tar member metadata", ErrInvalidArchive)
		}
	}
	return header, nil
}

func stageArchiveEntry(src io.Reader, root *os.Root, entry Entry) error {
	header, err := readArchiveHeader(src)
	if err != nil {
		return err
	}
	if header.Name != entry.Path || header.Size != entry.Size {
		return fmt.Errorf("%w: tar member differs from the manifest", ErrInvalidArchive)
	}
	name := filepath.FromSlash(entry.Path)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return fmt.Errorf("prepare staged backup member: %w", err)
	}
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create staged backup member: %w", err)
	}
	hash, copyErr := copyArchiveContent(file, src, entry.Size)
	closeErr := file.Close()
	if closeErr != nil {
		return fmt.Errorf("close staged backup member: %w", closeErr)
	}
	if copyErr != nil {
		var pathError *os.PathError
		if errors.As(copyErr, &pathError) {
			return fmt.Errorf("write staged backup member: %w", pathError.Err)
		}
		return fmt.Errorf("%w: could not read complete tar member", ErrInvalidArchive)
	}
	if hash != entry.SHA256 {
		return fmt.Errorf("%w: tar member digest differs from the manifest", ErrInvalidArchive)
	}
	return requireArchiveZeros(src, archivePadding(entry.Size))
}

func archivePadding(size int64) int {
	return int((tarBlockSize - size%tarBlockSize) % tarBlockSize)
}

func requireArchiveZeros(src io.Reader, size int) error {
	var block, zero [2 * tarBlockSize]byte
	if _, err := io.ReadFull(src, block[:size]); err != nil || block != zero {
		return fmt.Errorf("%w: missing or invalid tar padding", ErrInvalidArchive)
	}
	return nil
}

func archiveReadError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
