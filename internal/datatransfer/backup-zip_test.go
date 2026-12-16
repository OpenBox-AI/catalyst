package datatransfer

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupZIPRoundTrip(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "sqlite")
	contents := []byte("session backup demonstration data")
	if err := os.WriteFile(input, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	const name = "history/checkpoint.sqlite"
	ctx := context.Background()
	var dst bytes.Buffer
	if err := WriteZIP(ctx, &dst, archiveTestPassphrase, Manifest{}, map[string]string{name: input}); err != nil {
		t.Fatal(err)
	}
	entries, err := zip.NewReader(bytes.NewReader(dst.Bytes()), int64(dst.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries.File) != 1 || entries.File[0].Name != "backup.age" || entries.File[0].Method != zip.Store {
		t.Fatalf("unexpected public ZIP inventory: %+v", entries.File)
	}
	if bytes.Contains(dst.Bytes(), contents) || bytes.Contains(dst.Bytes(), []byte(name)) {
		t.Fatal("plaintext payload or inventory escaped encrypted member")
	}
	stage, err := ReadZIP(ctx, bytes.NewReader(dst.Bytes()), int64(dst.Len()), archiveTestPassphrase, dir, func(e Entry) bool { return e.Path == name })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stage.Close() })
	got, err := os.ReadFile(filepath.Join(stage.Dir, filepath.FromSlash(name)))
	if err != nil || !bytes.Equal(got, contents) {
		t.Fatalf("restored %q: %v", got, err)
	}

	member, err := entries.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	ciphertext, err := io.ReadAll(member)
	closeErr := member.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("read ciphertext: %v, %v", err, closeErr)
	}
	badCRC := bytes.Clone(dst.Bytes())
	dataOffset, err := entries.File[0].DataOffset()
	if err != nil {
		t.Fatal(err)
	}
	badCRC[dataOffset+int64(len(ciphertext))+4] ^= 1
	for label, data := range map[string][]byte{
		"extra member":        makeZIPFixture(t, ciphertext, true, zip.Store),
		"deflate member":      makeZIPFixture(t, ciphertext, false, zip.Deflate),
		"trailing outer data": append(bytes.Clone(dst.Bytes()), 0),
		"bad checksum":        badCRC,
		"prefix":              append([]byte("extra"), dst.Bytes()...),
	} {
		t.Run(label, func(t *testing.T) {
			parent := t.TempDir()
			stage, err := ReadZIP(ctx, bytes.NewReader(data), int64(len(data)), archiveTestPassphrase, parent, func(Entry) bool { return true })
			if stage != nil || !errors.Is(err, ErrInvalidArchive) {
				t.Fatalf("expected invalid ZIP, got %v, %v", stage, err)
			}
			children, err := os.ReadDir(parent)
			if err != nil || len(children) != 0 {
				t.Fatalf("failed import left staged data: %v, %v", children, err)
			}
		})
	}
}

func makeZIPFixture(t *testing.T, agePayload []byte, extraMember bool, method uint16) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	member, err := writer.CreateHeader(&zip.FileHeader{Name: "backup.age", Method: method})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write(agePayload); err != nil {
		t.Fatal(err)
	}
	if extraMember {
		if _, err := writer.Create("unexpected"); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}
