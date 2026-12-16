package datatransfer

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
)

const (
	backupZIPMember          = "backup.age"
	backupZIPLocalHeaderSize = 30
	backupZIPDirectorySize   = 46
	backupZIPEndSize         = 22
	backupZIP64EndSize       = 56
	backupZIP64LocatorSize   = 20
	maxEncryptedArchiveBytes = maxArchiveBytes + maxArchiveManifest + maxArchiveEntries*maxArchiveTarHeader + (1 << 30)
)

// WriteZIP writes a standard ZIP with a single stored member containing the
// age-encrypted archive. No inventory or file metadata is visible in the ZIP.
func WriteZIP(ctx context.Context, dst io.Writer, passphrase string, manifest Manifest, files map[string]string) error {
	writer := zip.NewWriter(archiveContextWriter{ctx, dst})
	header := &zip.FileHeader{Name: backupZIPMember, Method: zip.Store}
	header.SetMode(0o600)
	member, err := writer.CreateHeader(header)
	if err != nil {
		return err
	}
	if err := WriteArchive(ctx, member, passphrase, manifest, files); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	return ctx.Err()
}

// ReadZIP verifies the outer ZIP structure before unpacking its single age
// member into an authenticated private stage. The caller must close the stage.
func ReadZIP(ctx context.Context, src io.ReaderAt, size int64, passphrase, stagingParent string, allow func(Entry) bool) (*StagedArchive, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	directoryOffset, footer, err := backupZIPDirectoryOffset(src, size)
	if err != nil {
		return nil, err
	}
	// Reuse the validated footer so concurrent changes to the source file
	// cannot invalidate the directory's allocation bound between reads.
	validated := backupZIPReader{source: src, footer: bytes.NewReader(footer), footerOffset: size - int64(len(footer))}
	reader, err := zip.NewReader(validated, size)
	if err != nil || len(reader.File) != 1 || reader.Comment != "" {
		return nil, invalidBackupZIP()
	}
	file := reader.File[0]
	if file.Name != backupZIPMember || file.Method != zip.Store || file.Flags != 8 ||
		!file.Mode().IsRegular() || file.Comment != "" ||
		file.UncompressedSize64 != file.CompressedSize64 || file.CompressedSize64 > maxEncryptedArchiveBytes {
		return nil, invalidBackupZIP()
	}
	cipherSize := int64(file.CompressedSize64)
	descriptorSize := int64(16)
	if cipherSize >= math.MaxUint32 {
		descriptorSize = 24
		if len(file.Extra) != 20 || binary.LittleEndian.Uint32(file.Extra[:4]) != 16<<16|1 {
			return nil, invalidBackupZIP()
		}
	} else if len(file.Extra) != 0 {
		return nil, invalidBackupZIP()
	}
	const dataOffset = backupZIPLocalHeaderSize + len(backupZIPMember)
	offset, err := file.DataOffset()
	if err != nil || offset != int64(dataOffset) || offset+cipherSize+descriptorSize != directoryOffset {
		return nil, invalidBackupZIP()
	}
	var localHeader [dataOffset]byte
	if _, err := src.ReadAt(localHeader[:], 0); err != nil ||
		binary.LittleEndian.Uint16(localHeader[6:8]) != file.Flags ||
		binary.LittleEndian.Uint16(localHeader[8:10]) != zip.Store ||
		binary.LittleEndian.Uint32(localHeader[26:30]) != uint32(len(backupZIPMember)) ||
		string(localHeader[backupZIPLocalHeaderSize:]) != backupZIPMember {
		return nil, invalidBackupZIP()
	}
	if !validBackupZIPDescriptor(src, offset+cipherSize, cipherSize, descriptorSize, file.CRC32) {
		return nil, invalidBackupZIP()
	}
	member, err := file.Open()
	if err != nil {
		return nil, invalidBackupZIP()
	}
	defer member.Close()
	return ReadArchive(ctx, member, passphrase, stagingParent, allow)
}

// Bound the central directory before handing the user-selected file to
// archive/zip, which otherwise trusts the end record when sizing its entries.
func backupZIPDirectoryOffset(src io.ReaderAt, size int64) (int64, []byte, error) {
	if size < backupZIPEndSize || size > maxEncryptedArchiveBytes+4096 {
		return 0, nil, invalidBackupZIP()
	}
	var end [backupZIPEndSize]byte
	endOffset := size - int64(len(end))
	if _, err := src.ReadAt(end[:], endOffset); err != nil || binary.LittleEndian.Uint32(end[:4]) != 0x06054b50 ||
		binary.LittleEndian.Uint32(end[4:8]) != 0 || binary.LittleEndian.Uint32(end[8:12]) != 1<<16|1 ||
		binary.LittleEndian.Uint16(end[20:22]) != 0 {
		return 0, nil, invalidBackupZIP()
	}
	footerBytes := end[:]
	directorySize := uint64(binary.LittleEndian.Uint32(end[12:16]))
	directoryOffset := uint64(binary.LittleEndian.Uint32(end[16:20]))
	if directoryOffset == math.MaxUint32 {
		var footer [backupZIP64EndSize + backupZIP64LocatorSize]byte
		endOffset -= int64(len(footer))
		if endOffset < 0 {
			return 0, nil, invalidBackupZIP()
		}
		if _, err := src.ReadAt(footer[:], endOffset); err != nil ||
			binary.LittleEndian.Uint32(footer[:4]) != 0x06064b50 ||
			binary.LittleEndian.Uint64(footer[4:12]) != backupZIP64EndSize-12 ||
			binary.LittleEndian.Uint64(footer[16:24]) != 0 ||
			binary.LittleEndian.Uint64(footer[24:32]) != 1 ||
			binary.LittleEndian.Uint64(footer[32:40]) != 1 ||
			binary.LittleEndian.Uint64(footer[40:48]) != directorySize ||
			binary.LittleEndian.Uint64(footer[56:64]) != 0x07064b50 ||
			binary.LittleEndian.Uint64(footer[64:72]) != uint64(endOffset) ||
			binary.LittleEndian.Uint32(footer[72:76]) != 1 {
			return 0, nil, invalidBackupZIP()
		}
		directoryOffset = binary.LittleEndian.Uint64(footer[48:56])
		footerBytes = append(footer[:], end[:]...)
	}
	const minimumDirectorySize = backupZIPDirectorySize + len(backupZIPMember)
	if directorySize < uint64(minimumDirectorySize) || directorySize > uint64(minimumDirectorySize+20) ||
		directoryOffset > uint64(endOffset) || directorySize != uint64(endOffset)-directoryOffset {
		return 0, nil, invalidBackupZIP()
	}
	return int64(directoryOffset), footerBytes, nil
}

type backupZIPReader struct {
	source       io.ReaderAt
	footer       *bytes.Reader
	footerOffset int64
}

func (r backupZIPReader) ReadAt(p []byte, offset int64) (int, error) {
	beforeFooter := min(int64(len(p)), max(0, r.footerOffset-offset))
	var n int
	if beforeFooter > 0 {
		var err error
		n, err = r.source.ReadAt(p[:beforeFooter], offset)
		if err != nil || n == len(p) {
			return n, err
		}
	}
	count, err := r.footer.ReadAt(p[n:], offset+int64(n)-r.footerOffset)
	return n + count, err
}

func validBackupZIPDescriptor(src io.ReaderAt, offset, size, descriptorSize int64, crc uint32) bool {
	var descriptor [24]byte
	if _, err := src.ReadAt(descriptor[:descriptorSize], offset); err != nil ||
		binary.LittleEndian.Uint32(descriptor[:4]) != 0x08074b50 ||
		binary.LittleEndian.Uint32(descriptor[4:8]) != crc {
		return false
	}
	if descriptorSize == 24 {
		return binary.LittleEndian.Uint64(descriptor[8:16]) == uint64(size) &&
			binary.LittleEndian.Uint64(descriptor[16:24]) == uint64(size)
	}
	return binary.LittleEndian.Uint32(descriptor[8:12]) == uint32(size) &&
		binary.LittleEndian.Uint32(descriptor[12:16]) == uint32(size)
}

func invalidBackupZIP() error {
	return fmt.Errorf("%w: expected an OpenBox ZIP with one encrypted backup member", ErrInvalidArchive)
}
