package datatransfer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

type archivePath struct {
	name string
	file bool
}

func validateArchiveEntries(entries []Entry, checkDigest bool) error {
	if len(entries) > maxArchiveEntries {
		return fmt.Errorf("%w: too many files", ErrInvalidArchive)
	}
	var total int64
	paths := make(map[string]archivePath, len(entries))
	fold := cases.Fold()
	for _, entry := range entries {
		if !validArchivePath(entry.Path) {
			return fmt.Errorf("%w: manifest contains a non-portable path", ErrInvalidArchive)
		}
		if entry.Size < 0 || entry.Size > maxArchiveEntryBytes || entry.Size > maxArchiveBytes-total {
			return fmt.Errorf("%w: backup file or archive exceeds the size limit", ErrInvalidArchive)
		}
		total += entry.Size
		if checkDigest && !validArchiveDigest(entry.SHA256) {
			return fmt.Errorf("%w: malformed file digest", ErrInvalidArchive)
		}
		for name, file := entry.Path, true; name != "."; name, file = path.Dir(name), false {
			key := norm.NFC.String(fold.String(name))
			if prior, exists := paths[key]; exists && (file || prior.file || prior.name != name) {
				return fmt.Errorf("%w: duplicate or conflicting file paths", ErrInvalidArchive)
			}
			paths[key] = archivePath{name, file}
		}
	}
	return nil
}

func validArchivePath(name string) bool {
	if len(name) > 1024 || !utf8.ValidString(name) {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 32 || strings.EqualFold(parts[0], archiveManifestName) {
		return false
	}
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || len(part) > 255 ||
			strings.HasSuffix(part, " ") || strings.HasSuffix(part, ".") ||
			strings.ContainsAny(part, `\:<>"|?*`) || strings.ContainsFunc(part, unicode.IsControl) ||
			isWindowsArchiveDevice(part) {
			return false
		}
	}
	return filepath.IsLocal(filepath.FromSlash(name))
}

func isWindowsArchiveDevice(component string) bool {
	stem, _, _ := strings.Cut(component, ".")
	stem = strings.ToUpper(strings.TrimRight(stem, " "))
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
		suffix := stem[3:]
		return utf8.RuneCountInString(suffix) == 1 && strings.Contains("123456789¹²³", suffix)
	}
	return false
}

func validArchiveDigest(sum string) bool {
	var decoded [sha256.Size]byte
	if len(sum) != hex.EncodedLen(len(decoded)) || strings.ToLower(sum) != sum {
		return false
	}
	_, err := hex.Decode(decoded[:], []byte(sum))
	return err == nil
}
