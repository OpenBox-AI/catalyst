package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/datatransfer"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

const transferDatabase = "store/openbox.db"

type transferMetadata struct {
	Appearance    string                    `json:"appearance,omitempty"`
	ID            string                    `json:"id"`
	CreatedAt     time.Time                 `json:"createdAt"`
	SourceVersion string                    `json:"sourceVersion"`
	RetentionDays int                       `json:"retentionDays"`
	Sessions      int                       `json:"sessions"`
	FinOps        bool                      `json:"finops"`
	Authority     *finops.TransferAuthority `json:"finopsAuthority,omitempty"`
}

type transferCapture struct {
	meta  transferMetadata
	files map[string]string
}

func transferAllowEntry(entry datatransfer.Entry) bool {
	switch entry.Path {
	case transferDatabase:
		return entry.Size >= 100
	case transferRepositoryEntry:
		return entry.Size <= transferRepositoryEntryMax
	case "rules.yaml", "rules.lock.yaml", "transfer-setup.json", "inference.json", "notify-settings.json":
		return entry.Size <= 1<<20
	}
	id, ok := strings.CutPrefix(entry.Path, "preserved-evidence/")
	if !ok || !strings.HasSuffix(id, ".json") || strings.Contains(id, "/") {
		return false
	}
	return entry.Size <= 16<<20
}

func newTransferCapture(now time.Time) (*transferCapture, error) {
	days, _, err := devconfig.LoadRetentionDays()
	if err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	c := &transferCapture{
		meta:  transferMetadata{ID: hex.EncodeToString(id[:]), CreatedAt: now, SourceVersion: version, RetentionDays: days},
		files: map[string]string{},
	}
	return c, nil
}

func copyTransferStore(ctx context.Context, home, stage string) error {
	db := readindex.Path(home)
	exists, err := transferExists(db)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	output := readindex.Path(stage)
	if err := os.Mkdir(filepath.Dir(output), 0o700); err != nil {
		return err
	}
	return readindex.BackupStore(ctx, home, output)
}

func (c *transferCapture) readSnapshotSource(ctx context.Context, home, stage, desktop string) error {
	if err := copyTransferStore(ctx, home, stage); err != nil {
		return err
	}
	return c.copyPortableFiles(ctx, home, stage, desktop)
}

func (c *transferCapture) copyPortableFiles(ctx context.Context, home, stage, desktop string) error {
	if err := c.copySetup(home, stage, desktop); err != nil {
		return err
	}
	err := copyTransferDocuments(ctx, filepath.Join(home, "preserved-evidence"), filepath.Join(stage, "preserved-evidence"),
		func(name string) bool {
			return transferAllowEntry(datatransfer.Entry{Path: "preserved-evidence/" + name})
		})
	if err != nil {
		return err
	}
	return filepath.WalkDir(filepath.Join(stage, "preserved-evidence"), func(path string, entry os.DirEntry, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil || entry.IsDir() {
			return err
		}
		c.files["preserved-evidence/"+entry.Name()] = path
		return nil
	})
}

func copyTransferDocuments(ctx context.Context, from, to string, include func(string) bool) error {
	info, err := os.Lstat(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !info.IsDir() {
		return errors.New("transfer inventory directory is unavailable")
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if include(entry.Name()) {
			if err := transferCopyFile(filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

type portableTransferSetup struct {
	Mode             string                            `json:"mode,omitempty"`
	Organization     string                            `json:"organization,omitempty"`
	ContentCapture   *bool                             `json:"contentCapture,omitempty"`
	FinOps           *bool                             `json:"finops,omitempty"`
	LocalConstraints *portableTransferLocalConstraints `json:"localConstraints,omitempty"`
	Providers        []portableTransferProviderSetup   `json:"providers,omitempty"`
}

func (c *transferCapture) copySetup(home, stage, desktop string) error {
	config, err := loadTransferDevSetup(filepath.Join(home, "dev.json"))
	if err != nil {
		return err
	}
	providers, err := captureSetupChoices(home)
	if err != nil {
		return err
	}
	setup := portableTransferSetup{
		Mode: config.Mode, Organization: config.Organization, Providers: providers,
	}
	data, err := json.Marshal(setup)
	if err != nil {
		return err
	}
	setupFile := filepath.Join(stage, "transfer-setup.json")
	if err := os.WriteFile(setupFile, data, 0o600); err != nil {
		return err
	}
	c.files["transfer-setup.json"] = setupFile
	for _, name := range []string{"rules.yaml", "rules.lock.yaml", "inference.json", "notify-settings.json"} {
		root := home
		if name == "notify-settings.json" {
			if desktop == "" {
				continue
			}
			root = desktop
		}
		source := filepath.Join(root, name)
		exists, err := transferExists(source)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		output := filepath.Join(stage, name)
		if err := transferCopyFile(source, output); err != nil {
			return err
		}
		c.files[name] = output
	}
	return nil
}

func (c *transferCapture) finalize(ctx context.Context, stage string) error {
	if _, err := validatePortableTransferSetup(stage); err != nil {
		return err
	}
	if err := validateTransferEvidence(stage); err != nil {
		return err
	}
	db, err := readindex.Open(stage)
	if err != nil {
		return err
	}
	c.meta.Sessions, err = db.ArchiveSessions(ctx, c.meta.ID)
	if err == nil {
		err = db.SealCommittedTransferHistory(ctx)
	}
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	ledger, err := finops.Open(stage)
	if err != nil {
		return err
	}
	if err := errors.Join(ledger.TransferCommittedCheckpoint(ctx), ledger.Close()); err != nil {
		return err
	}
	c.meta.Authority, err = finops.ReadTransferAuthority(ctx, stage)
	if err != nil {
		return err
	}
	c.meta.FinOps = c.meta.Authority != nil
	output := filepath.Join(stage, "archive.db")
	if err := readindex.BackupStore(ctx, stage, output); err != nil {
		return err
	}
	c.files[transferDatabase] = output
	return nil
}
