package datatransfer

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

const archiveTestPassphrase = "test fixture for an encrypted archive"

func TestArchiveRoundTrip(t *testing.T) {
	parent := t.TempDir()
	input := filepath.Join(parent, "checkpoint")
	data := bytes.Repeat([]byte("retained session history\n"), 10000)
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	name := "history/" + strings.Repeat("a", 130) + "/checkpoint.sqlite"
	var archive bytes.Buffer
	metadata := json.RawMessage(`{"epoch":3}`)
	ctx := context.Background()
	if err := WriteArchive(ctx, &archive, archiveTestPassphrase, Manifest{Metadata: metadata}, map[string]string{name: input}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(archive.Bytes(), data[:100]) || bytes.Contains(archive.Bytes(), metadata) {
		t.Fatal("private contents appear in ciphertext")
	}
	staged, err := ReadArchive(ctx, bytes.NewReader(archive.Bytes()), archiveTestPassphrase, parent, func(entry Entry) bool {
		return entry.Path == name
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = staged.Close() })
	if staged.Manifest.Version != 1 || len(staged.Manifest.Entries) != 1 || !bytes.Equal(staged.Manifest.Metadata, metadata) {
		t.Fatalf("unexpected manifest: %+v", staged.Manifest)
	}
	stagedPath := filepath.Join(staged.Dir, filepath.FromSlash(name))
	got, err := os.ReadFile(stagedPath)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("restored %d bytes, error %v", len(got), err)
	}
	assertPrivateArchivePath(t, staged.Dir, 0o700)
	assertPrivateArchivePath(t, filepath.Dir(stagedPath), 0o700)
	assertPrivateArchivePath(t, stagedPath, 0o600)
	dir := staged.Dir
	if err := staged.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stage remains after close: %v", err)
	}

	corrupt := bytes.Clone(archive.Bytes())
	corrupt[len(corrupt)-1] ^= 1
	for _, tc := range []struct {
		name string
		pass string
		data []byte
	}{
		{"wrong passphrase", "wrong fixture phrase", archive.Bytes()},
		{"damaged final chunk", archiveTestPassphrase, corrupt},
		{"truncated final chunk", archiveTestPassphrase, archive.Bytes()[:archive.Len()-1]},
		{"trailing ciphertext", archiveTestPassphrase, append(bytes.Clone(archive.Bytes()), 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertArchiveFailure(t, tc.pass, tc.data, func(Entry) bool { return true })
		})
	}
}

func TestArchiveRejectsInvalidEntriesAndUnauthenticatedRemainder(t *testing.T) {
	const name = "state/session.json"
	data := []byte("fixture contents")
	hash := sha256.Sum256(data)
	entry := Entry{Path: name, Size: int64(len(data)), SHA256: hex.EncodeToString(hash[:])}
	valid := Manifest{Version: 1, Entries: []Entry{entry}}
	for _, tc := range []struct {
		name     string
		manifest Manifest
		write    func(*tar.Writer) error
		allow    bool
		extra    []byte
	}{
		{"disallowed", valid, nil, false, nil},
		{"missing file", valid, nil, true, nil},
		{"missing inventory", Manifest{Version: 1}, nil, true, nil},
		{"unsupported version", Manifest{Version: 2}, nil, true, nil},
		{"oversized file", Manifest{Version: 1, Entries: []Entry{{Path: name, Size: maxArchiveEntryBytes + 1, SHA256: entry.SHA256}}}, nil, true, nil},
		{"traversal", Manifest{Version: 1, Entries: []Entry{{Path: "state/../outside", SHA256: entry.SHA256}}}, nil, true, nil},
		{"Windows device", Manifest{Version: 1, Entries: []Entry{{Path: "state/NUL.txt", SHA256: entry.SHA256}}}, nil, true, nil},
		{"duplicate file", Manifest{Version: 1, Entries: []Entry{entry, entry}}, nil, true, nil},
		{"case alias", Manifest{Version: 1, Entries: []Entry{entry, {Path: "STATE/other.json", SHA256: entry.SHA256}}}, nil, true, nil},
		{"wrong digest", valid, func(tw *tar.Writer) error {
			return writeFixtureTarEntry(tw, name, bytes.Repeat([]byte("x"), len(data)))
		}, true, nil},
		{"link", valid, func(tw *tar.Writer) error {
			return tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: "../../outside"})
		}, true, nil},
		{"extra entry", valid, func(tw *tar.Writer) error {
			if err := writeFixtureTarEntry(tw, name, data); err != nil {
				return err
			}
			return writeFixtureTarEntry(tw, "extra", data)
		}, true, nil},
		{"plaintext after footer", valid, func(tw *tar.Writer) error {
			return writeFixtureTarEntry(tw, name, data)
		}, true, []byte("unexpected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			encoded, err := json.Marshal(tc.manifest)
			if err != nil {
				t.Fatal(err)
			}
			var plain bytes.Buffer
			tw := tar.NewWriter(&plain)
			if err := writeFixtureTarEntry(tw, archiveManifestName, encoded); err != nil {
				t.Fatal(err)
			}
			if tc.write != nil {
				if err := tc.write(tw); err != nil {
					t.Fatal(err)
				}
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			plain.Write(tc.extra)
			assertArchiveFailure(t, archiveTestPassphrase, encryptArchiveFixture(t, plain.Bytes()), func(Entry) bool { return tc.allow })
		})
	}
}

func TestArchiveWriteRejectsSymlinksAndCancellation(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("test fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := WriteArchive(context.Background(), io.Discard, archiveTestPassphrase, Manifest{}, map[string]string{"state/session.json": link}); err == nil {
		t.Fatal("accepted symbolic link")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := WriteArchive(ctx, io.Discard, archiveTestPassphrase, Manifest{}, map[string]string{"state/session.json": target}); !errors.Is(err, context.Canceled) {
		t.Fatalf("write cancellation: %v", err)
	}
	if _, err := ReadArchive(ctx, bytes.NewReader(nil), archiveTestPassphrase, dir, func(Entry) bool { return true }); !errors.Is(err, context.Canceled) {
		t.Fatalf("read cancellation: %v", err)
	}
}

func TestArchiveMidStreamFailures(t *testing.T) {
	parent := t.TempDir()
	input := filepath.Join(parent, "source")
	data := bytes.Repeat([]byte("authenticated payload spanning many frames"), 10_000)
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"history/checkpoint.sqlite": input}
	writeErr := errors.New("fixture sink failed")
	failing := &archiveFailWriter{remaining: 70_000, err: writeErr}
	err := WriteArchive(context.Background(), failing, archiveTestPassphrase, Manifest{}, files)
	if !errors.Is(err, writeErr) || failing.remaining != 0 {
		t.Fatalf("mid-stream write error: %v after %d remaining bytes", err, failing.remaining)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var plain bytes.Buffer
	tw := tar.NewWriter(&plain)
	digest := sha256.Sum256(data)
	manifest, err := json.Marshal(Manifest{Version: 1, Entries: []Entry{{
		Path: "history/checkpoint.sqlite", Size: int64(len(data)), SHA256: hex.EncodeToString(digest[:]),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeFixtureTarEntry(tw, archiveManifestName, manifest); err != nil {
		t.Fatal(err)
	}
	if err := writeFixtureTarEntry(tw, "history/checkpoint.sqlite", data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	reader := &archiveCancelReader{Reader: bytes.NewReader(encryptArchiveFixture(t, plain.Bytes())), cancel: cancel}
	stagingParent := t.TempDir()
	stage, err := ReadArchive(ctx, reader, archiveTestPassphrase, stagingParent, func(Entry) bool {
		reader.cancelOnRead = true
		return true
	})
	if stage != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-stream read cancellation: %v, %v", stage, err)
	}
	children, err := os.ReadDir(stagingParent)
	if err != nil || len(children) != 0 {
		t.Fatalf("canceled import left staged data: %v, %v", children, err)
	}
}

type archiveCancelReader struct {
	io.Reader
	cancelOnRead bool
	cancel       context.CancelFunc
}

func (r *archiveCancelReader) Read(b []byte) (int, error) {
	if r.cancelOnRead {
		r.cancel()
	}
	return r.Reader.Read(b)
}

type archiveFailWriter struct {
	remaining int
	err       error
}

func (w *archiveFailWriter) Write(b []byte) (int, error) {
	n := min(len(b), w.remaining)
	w.remaining -= n
	if n < len(b) {
		return n, w.err
	}
	return n, nil
}

func assertArchiveFailure(t *testing.T, passphrase string, data []byte, allow func(Entry) bool) {
	t.Helper()
	parent := t.TempDir()
	staged, err := ReadArchive(context.Background(), bytes.NewReader(data), passphrase, parent, allow)
	if err == nil || staged != nil {
		t.Fatalf("expected rejected archive, got %v, %v", staged, err)
	}
	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatalf("failed import left stage contents: %v, %v", entries, err)
	}
}

func assertPrivateArchivePath(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	stat, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != mode {
		t.Fatalf("%s mode %o, want %o", filepath.Base(path), stat.Mode().Perm(), mode)
	}
}

func writeFixtureTarEntry(tw *tar.Writer, name string, data []byte) error {
	if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(data)), Format: tar.FormatPAX}); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

func encryptArchiveFixture(t *testing.T, data []byte) []byte {
	t.Helper()
	recipient, err := age.NewScryptRecipient(archiveTestPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	recipient.SetWorkFactor(1)
	var dst bytes.Buffer
	writer, err := age.Encrypt(&dst, recipient)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return dst.Bytes()
}
