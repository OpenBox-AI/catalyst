package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const (
	transferRepositoryEntry    = "repositories.json"
	transferRepositoryEntryMax = 16 << 20
	transferRepositoryCountMax = 64
	transferRepositoryVersion  = 1
)

type transferRepositoryInventory struct {
	Version      int                  `json:"version"`
	Repositories []transferRepository `json:"repositories"`
}

type transferRepository struct {
	SourcePath string                   `json:"sourcePath"`
	Remote     string                   `json:"remote,omitempty"`
	Head       string                   `json:"head,omitempty"`
	Files      []transferRepositoryFile `json:"files"`
}

type transferRepositoryFile struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Data   []byte `json:"data"`
}

var transferRepositoryFileLimits = map[string]int64{
	rulefile.FileName:     rulefile.MaxFileBytes,
	rulefile.LockFileName: 2 << 20,
}

func readTransferRepositories(stage string) ([]transferRepository, error) {
	raw, err := devconfig.ReadRegularNoFollow(filepath.Join(stage, transferRepositoryEntry), transferRepositoryEntryMax)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var inventory transferRepositoryInventory
	if err := decodeTransferJSON(raw, &inventory); err != nil {
		return nil, errors.New("invalid backup repository inventory")
	}
	if inventory.Version != transferRepositoryVersion {
		return nil, errors.New("unsupported backup repository inventory version")
	}
	if err := validateTransferRepositoryInventory(inventory.Repositories); err != nil {
		return nil, err
	}
	return inventory.Repositories, nil
}

func validateTransferRepositoryInventory(repos []transferRepository) error {
	if len(repos) > transferRepositoryCountMax {
		return errors.New("too many backup repositories")
	}
	seen := map[string]bool{}
	for _, repo := range repos {
		if !validTransferRepositorySource(repo.SourcePath) || seen[repo.SourcePath] ||
			(repo.Remote == "" && repo.Head == "") ||
			(repo.Remote != "" && (len(repo.Remote) > 512 || orgconstraints.CanonicalRepo(repo.Remote) != repo.Remote)) ||
			(repo.Head != "" && !validTransferRepositoryHead(repo.Head)) {
			return errors.New("invalid backup repository identity")
		}
		seen[repo.SourcePath] = true
		files := map[string]bool{}
		for _, file := range repo.Files {
			limit := transferRepositoryFileLimits[file.Name]
			if limit == 0 || files[file.Name] || int64(len(file.Data)) > limit ||
				file.SHA256 != transferRepositoryDigest(file.Data) {
				return errors.New("invalid backup repository definition")
			}
			files[file.Name] = true
			var err error
			switch file.Name {
			case rulefile.FileName:
				_, err = rulefile.Parse(file.Data)
			case rulefile.LockFileName:
				_, err = rulelock.Parse(file.Data)
			}
			if err != nil {
				return fmt.Errorf("invalid backup repository definition %s", file.Name)
			}
		}
	}
	return nil
}

func validTransferRepositorySource(value string) bool {
	// Source paths may come from a different operating system. Import doesn't
	// open them.
	if len(value) > 4096 || !utf8.ValidString(value) || strings.IndexFunc(value, unicode.IsControl) >= 0 {
		return false
	}
	normalized := strings.ReplaceAll(value, "\\", "/")
	return strings.HasPrefix(normalized, "/") ||
		(len(normalized) >= 3 && strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", rune(normalized[0])) && normalized[1:3] == ":/")
}

func validTransferRepositoryHead(head string) bool {
	if len(head) != 40 && len(head) != 64 {
		return false
	}
	_, err := hex.DecodeString(head)
	return err == nil && head == strings.ToLower(head)
}

func transferRepositoryDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
