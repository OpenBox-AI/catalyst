package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

const legacyTransferCheckout = "/original/team/project"

func writeLegacyTransferInventory(t *testing.T, home string) {
	t.Helper()
	rules := []byte("version: 1\nrules: []\n")
	inventory := transferRepositoryInventory{
		Version: transferRepositoryVersion,
		Repositories: []transferRepository{{
			SourcePath: legacyTransferCheckout, Remote: "git.example.org/team/project",
			Files: []transferRepositoryFile{{Name: rulefile.FileName, SHA256: transferRepositoryDigest(rules), Data: rules}},
		}},
	}
	b, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, transferRepositoryEntry), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTransferRepositoryRefusesInvalidDigest(t *testing.T) {
	stage := t.TempDir()
	writeLegacyTransferInventory(t, stage)
	repos, err := readTransferRepositories(stage)
	if err != nil || len(repos) != 1 {
		t.Fatalf("read old archive inventory: %v, %v", repos, err)
	}
	repos[0].Files[0].SHA256 = transferRepositoryDigest([]byte("other"))
	if err := validateTransferRepositoryInventory(repos); err == nil {
		t.Fatal("accepted inconsistent copied file")
	}
}
